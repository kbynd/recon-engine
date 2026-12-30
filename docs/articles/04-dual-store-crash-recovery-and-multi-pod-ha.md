# Making TigerBeetle + PostgreSQL Crash-Safe Together: Window A/B Recovery, Leases, and Multi-Pod Sync

The moment you adopt TigerBeetle (OLTP) alongside PostgreSQL (OLGP), you leave the cozy world of single-database ACID transactions and enter **dual-store distributed systems**.

There is no two-phase commit (2PC) coordinator spanning PostgreSQL and TigerBeetle. That means a process crash (`SIGKILL`, OOM, node eviction) at the wrong millisecond *will* leave the two stores temporarily out of sync.

If you don't engineer for every crash window explicitly, you will either leak pending room holds forever, drop CDC outbox events, or double-apply commands across pods. Here is how **[Recon Engine](https://github.com/kbynd/recon-engine)** makes TigerBeetle + PostgreSQL crash-safe and multi-pod HA without distributed locks or 2PC.

---

## The Two Dual-Store Crash Windows

Every command executed by `pkg/executor` follows a strict 4-step write protocol:

```text
  Step 1: Postgres  -> UpsertPendingEvent(event_id, payload, event_timestamp)  [status = 'PENDING']
                       UpsertAccountMap(tb_account_id, key_parts)              [Invariant I1]
  ───────────────────  [CRASH WINDOW A]  ──────────────────────────────────────────────────────────
  Step 2: TigerBeetle -> CreateAccounts + CreateTransfers (deterministic BLAKE3 IDs)
  ───────────────────  [CRASH WINDOW B]  ──────────────────────────────────────────────────────────
  Step 3: Postgres  -> CommitEvent(status = 'COMMITTED', outbox rows, 15m TTL scheduled_actions)
```

Notice the two exact places a pod can die:

### Crash Window A — Died *Before* Reaching TigerBeetle
- **State on disk:** Postgres has `ledger_events(status = 'PENDING')`. TigerBeetle has **zero** transfers for this `event_id`.
- **If the caller retries:** `Executor` sees the existing `PENDING` row, reloads its **pinned `event_timestamp`**, rebuilds the identical plan, submits to TigerBeetle, and commits Postgres cleanly.
- **If the caller NEVER retries:** The `PENDING` row stays stranded unless swept.

### Crash Window B — Died *After* TigerBeetle Committed, *Before* Postgres Committed
- **State on disk:** TigerBeetle **already committed** the transfers (e.g., locked 2 rooms in a pending hold!), while Postgres still says `status = 'PENDING'` — meaning **no `tb_cdc_outbox` event was written and no 15-minute `InventoryVoided` TTL schedule was persisted!**
- **Why this is dangerous:** If the caller never retries after a network timeout, those 2 held rooms would stay locked **forever** (leaked inventory!).

---

## Healing Both Windows Automatically with `PendingSweeper`

Because every transfer ID in Recon Engine is derived deterministically from `(tenant_id, event_id, correlated_event_id, leg_name)` via BLAKE3, we don't have to guess whether TigerBeetle committed a stranded `PENDING` row — **we can ask TigerBeetle directly.**

Every 15 seconds (`--sweep-poll`), [`PendingSweeper`](../../src/pkg/executor/recovery.go) scans `ledger_events` for stale `PENDING` rows older than 30 seconds:

1. Rebuilds the exact `Plan` from the stored `payload` and **pinned `event_timestamp`** (critical! If a flow uses `event.date` for `booking_date`, pinning `event_timestamp` in `ledger_events` guarantees the sweeper derives the exact same account IDs even if recovery runs past midnight UTC!).
2. Calls **`backend.LookupTransfers(ctx, transferIDs)`** on TigerBeetle:
   - **Found in TigerBeetle (Window B!):** Calls `repo.CommitEvent(...)` idempotently — marking the event `COMMITTED`, writing the missing `tb_cdc_outbox` rows, and **restoring the missing 15-minute `scheduled_actions` TTL hold expiry!** Even if the caller disappeared forever, the hold auto-voids on time.
   - **Not found in TigerBeetle (Window A!):** Calls `repo.FailEvent(ctx, eventID, "abandoned_pending_window_a")` so the row never stalls reconciliation or operators.

Both failure modes are tested directly with fault-injected backends in [`src/pkg/executor/recovery_test.go`](../../src/pkg/executor/recovery_test.go) (`TestCrashWindowB_PendingSweeperAutoHealsHoldAndRestoresTTL` and `TestCrashWindowA_PendingSweeperMarksAbandonedFailed`), plus concurrent duplicate-`event_id` idempotency tests under `-race`.

---

## Making Background Loops Safe Across N `recon-engine` Pods

In production, you run **3+ stateless `recon-engine` pods** behind an ALB/Ingress sharing one TigerBeetle cluster and one PostgreSQL database. Every background loop must be multi-pod safe:

| Subsystem | Multi-Pod Coordination Mechanism |
|---|---|
| **Command Writes** | Deterministic BLAKE3 IDs + TigerBeetle `TransferExists` idempotency; Postgres `ON CONFLICT DO NOTHING` on `event_id` |
| **Durable TTL Scheduler (I5)** | `ListDueScheduledActions` claims due rows with **`FOR UPDATE SKIP LOCKED`** and a 30s lease ([`postgres.go`](../../src/pkg/corestore/postgres.go)) so two pods never double-fire the same expiry |
| **Crash Sweeper (`PendingSweeper`)** | Read-only `LookupTransfers` + idempotent `CommitEvent` / `FailEvent` |
| **CDC Outbox Relay** | Publishes to NATS JetStream with **`nats.MsgId(<tenant>-<tb_transfer_id>)`** ([`outbox_relay.go`](../../src/pkg/coreworker/outbox_relay.go)), so JetStream deduplicates concurrent pod relays cleanly |

---

## The Subtle Multi-Pod Bug We Found (and Fixed): Cross-Pod Config Sync

When we audited our multi-pod HA design against our actual code, we caught a real gap:

Suppose 3 pods (`pod-0`, `pod-1`, `pod-2`) are live behind a load balancer:
1. Ops runs `recon-ctl onboard acme-prod ...` → ALB routes `POST /v1/admin/tenants/acme-prod` to **`pod-0`**.
2. `pod-0` registers `acme-prod` in memory and persists `config_versions (ACTIVE)` to PostgreSQL.
3. One second later, the first booking for `acme-prod` hits **`pod-1`** — which didn't know `acme-prod` existed yet and returned **`404 unknown_tenant`**!
4. Similarly, if ops runs `recon-ctl upgrade acme-prod` on `pod-0` to hot-swap a new legal market (`ES`), `pod-1` and `pod-2` kept running the old compiled Engine in memory until restarted.

### The Fix: Periodic `SyncFromStore` + On-Demand Zero-404 Catch-Up
We closed both holes cleanly in [`src/pkg/tenant/registry.go`](../../src/pkg/tenant/registry.go) and [`src/pkg/admin/service.go`](../../src/pkg/admin/service.go):

1. **Periodic `Registry.RunStoreSync` (`--sync-poll=5s`):** Every pod polls `PlatformStore.ListActiveTenants(ctx)`:
   - Unknown tenant in Postgres → registers it locally.
   - Known tenant whose `content_hash != rt.Admin.ActiveHash()` → compiles the new CUE and atomically hot-swaps via `rt.Admin.SyncActive()` → `exec.SwapEngine(eng)` without touching Postgres!
2. **On-Demand `resolveTenant` Catch-Up:** When an incoming HTTP request hits a pod for a `tenant_id` not yet in memory, `resolveTenant` triggers a single immediate `SyncFromStore` before returning 404:

```go
func (s *Server) resolveTenant(w http.ResponseWriter, r *http.Request) (*Runtime, bool) {
	tid := r.PathValue("tenant")
	rt, ok := s.reg.Get(tid)
	if !ok && s.platform != nil {
		_, _ = s.reg.SyncFromStore(r.Context(), s.platform)
		rt, ok = s.reg.Get(tid)
	}
	if !ok {
		writeStructuredErr(w, r, http.StatusNotFound, "unknown_tenant", "unknown tenant: "+tid)
		return nil, false
	}
	return rt, true
}
```

Result: **zero 404 window** on live tenant onboarding and **<5s convergence** across all pods on zero-downtime config upgrades — verified under `-race` in `TestBeta_MultiPodSyncOnboardingAndHotSwap`.

*Next in the series: **Article 5 — Running 6-Node TigerBeetle on AWS: Kill-9 Quorum Drills, Quiesced Backups, and Deterministic DR Replay.***
