# Tenant Rollout & Opening-Balance Migration Guide

This guide covers how to onboard a new tenant onto `recon-engine`, govern account/transaction codes safely across upgrades, and seed opening balances from a legacy system with zero double-entry drift.

---

## 1. Account & Transaction Code Governance

TigerBeetle creates accounts lazily and deterministically on first write (`DeriveAccountID(tenant_id, prefix, key_parts...)`), and scopes every ID cryptographically to `tenant_id`. However, **once a transfer writes to an account, that account's `(code, ledger, flags, key)` and transfer `(code, leg)` are immutable**.

Reserve stable numeric bands across your CUE templates:

| Band | Account Codes | Flow Opcodes / Transfer Codes |
|---|---|---|
| Inventory | `100–199` | `10–29` (allotment, hold, confirm, void, T7 correction) |
| Customer / Agent | `200–299` | `30–39` (wallets, deposits, commissions, clawbacks) |
| Supplier / Vendor | `300–399` | `40–59` (bookings, cancellations, refunds) |
| Platform P&L | `400–499` | `60–79` (settlement runs, FX conversions, offsets) |
| Tax Liabilities | `500–599` | — |
| Settlement Clearing | `600–699` | — |
| FX & Rollups | `700–799` | — |
| External Mirrors | `800–899` | — |
| Cutover / Migration Equity | `900–999` | `80–99` (opening balance migration flows) |

---

## 2. CI/CD Pre-Flight Gate (Every Tenant PR)

```bash
cd src
go run ./cmd/recon-ctl validate ../configs/b2b_travel
go run ./cmd/recon-ctl test     ../configs/b2b_travel
go run ./cmd/recon-ctl diff     <active-prod-pack> ../configs/b2b_travel
go run ./cmd/recon-ctl openapi  --tenant=acme-travel --version=3.0.3 ../configs/b2b_travel > openapi.json
```

`recon-ctl diff` exits non-zero on any `BREAKING` mutation to an existing ledger, account, or transfer code.

---

## 3. Day-1 Tenant Provisioning (Zero Restart)

1. **Register Tenant Live** (`POST /v1/admin/tenants` with `Authorization: Bearer $RECON_ADMIN_KEY`).
2. **Issue Scoped Tenant API Key** (`POST /v1/admin/tenants/acme-travel/keys`) and store the one-time `rcn_...` secret in your secret manager.
3. **Dry-Run Opening-Balance Migration Offline** (validates every event, P1 assertion, and blocking proof against the TB simulator before touching production):

   ```bash
   cd src
   go run ./cmd/recon-ctl migrate \
     --dry-run \
     --config=../configs/b2b_travel \
     --tenant=acme-travel \
     ../examples/travel-marketplace/migration_sample.json
   ```

4. **Execute Live Cutover Migration** (staged parallelism, deterministic BLAKE3 `event_id`s per `(tenant, batch_id, key)` for crash-safe idempotent resumes, and automatic P1 + P2/P4/P5 reconciliation gate):

   ```bash
   cd src
   RECON_API_KEY="rcn_..." go run ./cmd/recon-ctl migrate \
     --engine=http://127.0.0.1:8080 \
     --tenant=acme-travel \
     --concurrency=16 \
     ../examples/travel-marketplace/migration_sample.json
   ```

   If the process is interrupted halfway through, re-running the exact same command skips already-committed rows (`idempotent=N`) and finishes cleanly without double-seeding.

5. **Cutover Sign-Off:** `recon-ctl migrate` only exits `0` when `POST /v1/tenants/{tenant}/reconcile` returns `status=COMPLETED`, `exceptions=0`, and `blocking_proofs_ok=true` against all `verify_records`.

---

## 4. Day-2 Schema Evolution

- **Additive (`SAFE`):** New markets, accounts, flows, or optional fields → upload draft (`POST /v1/tenants/{t}/admin/configs`), dry-run (`/admin/configs/simulate`), activate live (`/admin/configs/activate`).
- **Structural (`BREAKING`):** Never mutate existing account codes/flags/keys in place. Use **expand-and-contract**: add a v2 account with a new code/prefix, add a migration transfer flow `v1 → v2`, verify `v1 == 0` via proof, and keep `v1` declared read-only for audit history.
