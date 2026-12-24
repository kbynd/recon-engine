# Beta Operations Runbook — Recon Engine

Operational guide for running, onboarding tenants, rolling out CUE configs, and troubleshooting the **Multi-Tenant Core Ledger Engine** in Beta / Staging.

---

## 1. Booting the Beta Stack

### Option A — Docker Compose (Recommended for Staging/Linux with `io_uring`)
```bash
export RECON_ADMIN_KEY="$(openssl rand -hex 24)"
docker compose -f deploy/docker-compose.beta.yml up --build -d
```
Services exposed:
- **Recon Engine API + `/admin` UI:** `http://localhost:8080` (`/admin`, `/healthz`, `/metrics`, `/v1/metrics`)
- **Travel Domain Adapter:** `http://localhost:8090`
- **Prometheus:** `http://localhost:9090` (alert rules from `grafana/alerts.yaml`)
- **Grafana:** `http://localhost:3001` (`admin`/`admin`, dashboard in `grafana/dashboard.json`)

### Option B — Local Binaries (macOS / Linux)
```bash
cd src
go run -ldflags="-extldflags=-Wl,-ld_classic" ./cmd/recon-engine \
  --tenant=travel-in:../configs/travel \
  --tenant=travel-eu:../configs/travel \
  --tb-data=/var/lib/recon/tb \
  --db="postgres://recon:pass@127.0.0.1:5432/recon?sslmode=disable" \
  --db-max-conns=64 \
  --nats="nats://127.0.0.1:4222" \
  --admin-key="$RECON_ADMIN_KEY" \
  --tb-batch=true --tb-batch-max=8188 --tb-batch-window=2ms \
  --log-format=json --listen=0.0.0.0:8080
```

Run the automated 11-gate smoke test immediately after boot:
```bash
chmod +x scripts/beta_smoke.sh
BASE_URL=http://127.0.0.1:8080 ADMIN_KEY="$RECON_ADMIN_KEY" ./scripts/beta_smoke.sh
```

---

## 2. Tenant Onboarding & API Key Rotation

### Onboard a New Tenant Live (Zero Restart, Persisted in Postgres)
```bash
# Combine CUE directory and register live:
curl -X POST http://127.0.0.1:8080/v1/admin/tenants/acme-travel \
  -H "Authorization: Bearer $RECON_ADMIN_KEY" \
  -H "Content-Type: application/json" \
  -d "{\"cue_source\": $(jq -Rs . < combined.cue)}"
```
On subsequent restarts, `recon-engine` automatically restores every tenant with an `ACTIVE` row in Postgres `config_versions` via `Registry.BootstrapFromStore`.

### Issue, List & Rotate Per-Tenant API Keys
```bash
# Issue a new key (plaintext returned once only):
curl -X POST http://127.0.0.1:8080/v1/admin/tenants/travel-in/keys \
  -H "Authorization: Bearer $RECON_ADMIN_KEY" \
  -d '{"label":"booking-service-2026-q1"}'

# List keys (only prefixes + metadata, never hashes/secrets):
curl http://127.0.0.1:8080/v1/admin/tenants/travel-in/keys \
  -H "Authorization: Bearer $RECON_ADMIN_KEY"

# Revoke old key after rolling clients (takes effect immediately):
curl -X DELETE http://127.0.0.1:8080/v1/admin/tenants/travel-in/keys/42 \
  -H "Authorization: Bearer $RECON_ADMIN_KEY"
```

---

## 3. Safe Config Rollout & Rollback (Option B)

1. **Validate & Diff** (`POST /v1/tenants/{t}/admin/configs/validate`): confirms CUE syntax, CEL types, and `SAFE` vs `BREAKING` diff.
2. **Simulate** (`POST /v1/tenants/{t}/admin/configs/simulate`): executes all bundled `scenarios.cue` + blocking proofs in an ephemeral in-memory TigerBeetle simulator.
3. **Activate** (`POST /v1/tenants/{t}/admin/configs/activate`): saves `ACTIVE` version in Postgres and atomically calls `Executor.SwapEngine`. Any `BREAKING` mutation (mutating existing ledger codes, market currencies, account keys/flags, or transfer legs) is rejected with `409 Conflict`.
4. **Rollback:** Fetch a previous version's `cue_source` from `GET /v1/tenants/{t}/admin/configs/versions` and re-activate it (or load via `/admin` UI → **Versions & Tenants**).
5. **Audit Trail:** Inspect every onboarding, activation, key rotation, and exception resolution at `GET /v1/admin/audit`.

---

## 4. Dual-Store Crash Recovery & Invariants

- **Crash Window A (crash before TigerBeetle):** Row stays `PENDING` in Postgres; retry succeeds cleanly, or `PendingSweeper` marks abandoned rows `FAILED` after 30s.
- **Crash Window B (crash after TigerBeetle commit, before Postgres `CommitEvent`):**
  - If the caller retries with the same `event_id`: pinned `event_timestamp` reproduces identical deterministic BLAKE3 IDs → TigerBeetle returns `TransferExists` (no double-charge) → Postgres commits `COMMITTED` + 1× `tb_cdc_outbox` + 1× `scheduled_actions`.
  - If the caller never retries: `PendingSweeper` (`--sweep-poll=15s`) detects committed transfers via `LookupTransfers` and heals Postgres forward automatically.
- **Invariant I6:** Committed rows in `ledger_events` are immutable (enforced by Postgres trigger `prevent_committed_ledger_event_mutation`). Corrections must always emit a new forward event (e.g., `InventoryCorrection` / T7).

---

## 5. Backup & Restore Ordering

Because TigerBeetle holds canonical balances and Postgres holds the audit log, outbox, schedules, and configs:
1. **Backup:** Snapshot Postgres (`pg_dump` / WAL archive) and TigerBeetle datafiles (`0_0.tigerbeetle` on a stopped replica or filesystem snapshot).
2. **Restore:** Restore TigerBeetle first, start TigerBeetle, restore Postgres, then start `recon-engine`. On boot, `PendingSweeper` reconciles any in-flight `PENDING` rows against TigerBeetle automatically, and `POST /v1/tenants/{t}/reconcile` verifies all blocking proofs (`P2`/`P4`/`P5`).
