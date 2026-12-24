# Production Rollout Architecture & DR Blueprint

This blueprint defines the end-to-end production architecture, multi-tenant rollout lifecycle, opening-balance cutover gate, disaster recovery (DR) model, and rollback procedures for the **`recon-engine`** platform.

---

## 1. Production HA Architecture

```mermaid
flowchart LR
    Clients["Domain Adapters / B2B Gateways\n(oapi-codegen / openapi-typescript SDKs)"]
    Ingress["TLS Ingress / API Gateway\n(mTLS or Bearer rcn_... keys)"]
    subgraph Engine["recon-engine HA Deployment (3..10 Pods, PDB minAvailable=2)"]
        E1["recon-engine-0\nMicroBatcher + Scheduler + Sweeper"]
        E2["recon-engine-1\nMicroBatcher + Scheduler + Sweeper"]
        E3["recon-engine-2\nMicroBatcher + Scheduler + Sweeper"]
    end
    subgraph TB["TigerBeetle HA StatefulSet (3 or 6 Replicas, VSR Quorum)"]
        TB0["tigerbeetle-0 (AZ-a)\nFast NVMe O_DIRECT"]
        TB1["tigerbeetle-1 (AZ-b)\nFast NVMe O_DIRECT"]
        TB2["tigerbeetle-2 (AZ-c)\nFast NVMe O_DIRECT"]
    end
    PG["PostgreSQL HA (Primary + Sync Standby)\nledger_events, tb_account_map, outbox,\nschedules, config_versions, audit_log"]
    NATS["NATS JetStream Cluster (3 Nodes)\nInbound recon.events + Outbound recon.cdc"]
    OBS["Prometheus + Grafana + Alertmanager\n/metrics + grafana/alerts.yaml"]

    Clients --> Ingress --> Engine
    Engine -->|"Group-Commit Batches\n(<=4096 / 1ms)"| TB
    Engine -->|"FOR UPDATE SKIP LOCKED\n& Tenant-Scoped SQL"| PG
    Engine <-->|"CDC Relay & Consumers"| NATS
    OBS -.->|"15s Scrape"| Engine
```

### Multi-Tenant Deployment Tiers

| Tier | Topology | Isolation Guarantees | When to Use |
|---|---|---|---|
| **Standard (Shared Cluster)** | Shared 3- or 6-node TigerBeetle + Shared HA Postgres + Shared `recon-engine` pool | Cryptographic BLAKE3 `tenant_id` ID namespacing in TB; `tenant_id` row scoping in Postgres; per-tenant SHA-256 API keys | 95% of tenants; instant zero-restart onboarding via `recon-ctl onboard` |
| **Enterprise / Regulated (Dedicated)** | Dedicated `recon-engine` + Dedicated 3-node TigerBeetle + Dedicated Postgres per region (`IN`, `EU`, `US`) | Physical compute, disk, and data-residency isolation using the **exact same CUE pack & CI/CD pipeline** | Strict regulatory/sovereign data residency or extreme single-tenant TPS |

---

## 2. Day-0 Platform Readiness Checklist

Deploy base infrastructure from [`deploy/k8s/`](../deploy/k8s/):

1. **Secrets & Fail-Closed Auth:** Replace the template `Secret` in [`namespace-and-config.yaml`](../deploy/k8s/namespace-and-config.yaml) with Vault / ExternalSecrets (`DATABASE_URL` with `sslmode=require`, 32-byte random `RECON_ADMIN_KEY`). Never pass `--dev-no-auth` in production (`recon-engine` refuses to start without `--admin-key` when `--db` or `--tb-addr` is set).
2. **TigerBeetle Quorum & Storage:** Use dedicated low-latency NVMe / `gp3` / `pd-ssd` volumes supporting `O_DIRECT` across **3 distinct availability zones** (or 6 replicas for dual-failure tolerance). Ensure `PodDisruptionBudget` keeps `minAvailable: 2`.
3. **PostgreSQL HA:** Configure synchronous replication + PITR WAL archiving (RPO ≈ 0) and connection pooling (`--db-max-conns=32` per engine pod; size Postgres `max_connections` accordingly).
4. **NATS JetStream:** 3-node R3 replicated streams for `RECON` (inbound commands) and `RECON_CDC` (outbound ledger commits).
5. **Observability & Alerts:** Import [`grafana/dashboard.json`](../grafana/dashboard.json) and load [`grafana/alerts.yaml`](../grafana/alerts.yaml) into Prometheus/Alertmanager. Verify alert routing for:
   - `ReconBlockingProofFailed` (P0 — pages immediately)
   - `ReconPendingSweeperStuck` (P0 — dual-store crash recovery lag)
   - `ReconOutboxLagHigh` (P1 — CDC relay backlog)
   - `ReconHTTP5xxRateHigh` / `ReconCommandLatencyHigh`

---

## 3. Day-1 Tenant Onboarding & Phased Cutover

Every tenant rollout follows a **4-phase risk-minimized progression**:

### Phase 1 — CI/CD Pack Certification (Automated PR Gate)
The GitHub Actions workflow [`.github/workflows/ci-and-tenant-packs.yml`](../.github/workflows/ci-and-tenant-packs.yml) enforces on every PR:
- `recon-ctl validate <pack>` (schema, unique codes, ledger isolation, CEL types)
- `recon-ctl test <pack>` (all golden scenarios + blocking proofs)
- `recon-ctl diff <base-pack> <pr-pack>` (**blocks PR on any `BREAKING` TB schema change**)
- `recon-ctl migrate --dry-run` (validates opening-balance manifest offline)
- Publishes `openapi-3.0.3.json` artifacts for `oapi-codegen` / `openapi-typescript` SDK builds.

### Phase 2 — Shadow Mode / Dark Launch (Recommended 3–7 Days)
1. Provision a shadow tenant (`<tenant>-shadow`) using `recon-ctl onboard`:
   ```bash
   RECON_ADMIN_KEY="..." recon-ctl onboard \
     --engine=https://recon.internal \
     --issue-key=shadow-adapter \
     --migrate=manifests/acme-cutover.json \
     acme-shadow configs/b2b_travel
   ```
2. Tee live production booking/cancellation/settlement events asynchronously to `acme-shadow`.
3. Run nightly `POST /v1/tenants/acme-shadow/reconcile` passing the legacy system's end-of-day balances as P1 `records`.
4. **Exit Gate:** 3+ consecutive days with **0 unexplained P1 exceptions** and `blocking_proofs_ok == true`.

### Phase 3 — Live Production Cutover (Maintenance Window or Dual-Write Freeze)
1. Freeze writes briefly on the legacy system (or cut over at a clean business-date boundary) and export the final opening-balance manifest (`stages`: allotments → pre-cutover agent bookings → agent/supplier/FX balances + `verify_records`).
2. Dry-run the final manifest offline first:
   ```bash
   recon-ctl migrate --dry-run --config=configs/b2b_travel --tenant=acme-prod manifests/acme-final.json
   ```
3. Run single-command onboarding + key issuance + idempotent migration + P1/P2/P4/P5 cutover gate:
   ```bash
   RECON_ADMIN_KEY="..." recon-ctl onboard \
     --engine=https://recon.internal \
     --issue-key=prod-primary \
     --migrate=manifests/acme-final.json \
     --concurrency=16 \
     acme-prod configs/b2b_travel
   ```
4. Store the printed one-time `rcn_...` tenant API key in Vault / Secret Manager and point the domain adapter at `acme-prod`.
5. **If cutover migration is interrupted mid-run:** Simply re-run `recon-ctl migrate` with the exact same manifest. Deterministic BLAKE3 `event_id`s skip already-committed rows (`idempotent=N`) and complete remaining rows safely.

### Phase 4 — Post-Cutover Verification
- Verify `GET /v1/tenants/acme-prod/reconcile/exceptions` has `0` OPEN exceptions.
- Confirm Prometheus metrics show `recon_outbox_unpublished == 0` and healthy `recon_tb_batch_transfers_avg`.
- Inspect `GET /v1/admin/audit` to confirm the tenant registration, API key issuance, and config activation are logged immutably.

---

## 4. Day-2 Upgrades & Schema Evolution

Use `recon-ctl upgrade` for every config change on an active tenant:

```bash
# 1. Dry-run diff & server simulation (no live mutation)
RECON_ADMIN_KEY="..." recon-ctl upgrade --dry-run \
  --engine=https://recon.internal \
  acme-prod configs/b2b_travel

# 2. Hot-swap live (zero downtime, persists versioned DRAFT -> ACTIVE, runs post-upgrade reconcile)
RECON_ADMIN_KEY="..." recon-ctl upgrade \
  --engine=https://recon.internal \
  acme-prod configs/b2b_travel
```

- **Additive (`SAFE`) changes** (new legal markets, accounts, flows, optional fields) activate live with zero downtime.
- **Structural (`BREAKING`) changes** (mutating existing account codes, ledgers, flags, or key tuples) are **blocked automatically** by both `recon-ctl upgrade` and the engine's `/admin/configs/activate` API. Use expand-and-contract (introduce v2 account → migrate balance → assert v1 == 0 → retain v1 read-only).

---

## 5. Disaster Recovery, Backup & Rollback

### RPO / RTO Targets
| Component | HA Mechanism | Backup / Recovery Strategy | Target RPO / RTO |
|---|---|---|---|
| **TigerBeetle** | 6-replica VSR consensus across 3 AZs ([`prod-6node/`](../deploy/k8s/overlays/prod-6node/)) | Tolerates 2 simultaneous failures; daily quiesced-replica CSI VolumeSnapshot via [`tigerbeetle-backup-cronjob.yaml`](../deploy/k8s/overlays/prod-6node/tigerbeetle-backup-cronjob.yaml) + deterministic cross-region `recon-ctl dr-replay` | **RPO = 0** (in-region quorum), **RTO < 30s** |
| **PostgreSQL** | Primary + synchronous standby + continuous WAL archiving (PITR) | Base backups daily + continuous WAL shipping; `PendingSweeper` reconciles any in-flight TB↔PG crash gap via `LookupTransfers` on startup | **RPO = 0**, **RTO < 2m** |
| **NATS JetStream** | 3-node R3 replicated streams | Outbox table (`tb_cdc_outbox`) in Postgres is the durable source of truth; `OutboxRelay` uses `nats.MsgId` deduplication | **RPO = 0**, **RTO < 1m** |
| **`recon-engine`** | Stateless 3..10 pod Deployment | `BootstrapFromStore` restores active tenants on restart; `Registry.SyncFromStore` (`--sync-poll=5s`) + on-demand `resolveTenant` sync propagates new tenants & hot-swaps across all pods with zero restart | **RPO = 0**, **RTO < 15s** |

### Cross-Region DR Failover Runbook
1. Promote the Region B PostgreSQL standby to primary.
2. Point `recon-engine` in Region B at the warm DR TigerBeetle cluster and promoted Postgres (`BootstrapFromStore` restores all active tenants).
3. Replay committed events since the last DR checkpoint (or full history for a cold TB cluster) in strict causal order:
   ```bash
   RECON_API_KEY="rcn_..." recon-ctl dr-replay \
     --db="$REGION_B_DATABASE_URL" \
     --engine=https://recon-dr.internal \
     --tenant=acme-prod \
     --since=2026-12-24T00:00:00Z
   ```
   Every event preserves its exact `event_id`, `correlation_id`, and `event_timestamp` (100% idempotent via `TransferExists`) and finishes with an automatic `POST /v1/tenants/{t}/reconcile` proof gate (`P2/P4/P5 == PASS`).

### Rollback Procedures
1. **`recon-engine` binary regression:** `kubectl rollout undo deployment/recon-engine -n recon-prod` (safe because TigerBeetle & Postgres schemas are backward-compatible across minor releases).
2. **Bad additive CUE config update:** Reactivate the prior `SUPERSEDED` CUE version via `/admin` UI or `recon-ctl upgrade` pointing at the previous Git commit (all historical versions are stored immutably in `config_versions`).
3. **Never delete or mutate committed ledger events (Invariant I6):** Financial or inventory mistakes post-cutover are ALWAYS corrected via forward compensating flows (e.g., `BookingCancelled`, `InventoryCorrection` T7, `SupplierClawbackOffset`).
