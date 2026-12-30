![The Balance IS the Answer — Declarative Multi-Tenant Ledger on TigerBeetle](images/00-flagship-cover.jpg)

# The Balance IS the Answer: Building a Declarative, Multi-Tenant Ledger & Reconciliation Engine on TigerBeetle

*Why we open-sourced [Recon Engine](https://github.com/kbynd/recon-engine) under Apache 2.0 — a 100% domain-agnostic double-entry ledger powered by TigerBeetle (OLTP), PostgreSQL (OLGP), CUE, and CEL.*

> *New to TigerBeetle's accounting model? Start with our visual precursor primer: [TigerBeetle: The Balancing Act](https://www.linkedin.com/pulse/tigerbeetle-balancing-act-kalyan-vennelakanti-gyoxf/) ([repo copy](00-primer-tigerbeetle-functional-features.md)).*

---

Every marketplace, OTA, and fintech starts the same way.

On day one, you have a `bookings` table, a `payments` table, and a `payouts` table in PostgreSQL. When finance asks *"how much do we owe Hotel Group X today?"* or *"how many rooms did Agent Y actually confirm?"*, someone writes a `SELECT SUM(...) FROM bookings JOIN payments ... WHERE status = 'CONFIRMED' AND cancelled_at IS NULL`.

Six months later, production reality hits:

- **Overbooking races** when two travel agents grab the last room in the same millisecond.
- **Partial-refund drift** when a booking is cancelled *after* the supplier wire went out or *after* an agent's commission was already paid.
- **Cross-currency headaches** when a UK travel agent pays in `GBP` for a European hotel contracted in `EUR` and treasury settles FX three days later at a different rate.
- **Nightly reconciliation spreadsheets** trying to figure out why the payment gateway, the supplier extranet, and your `bookings` table disagree by \$1,420.

When we set out to solve this permanently, we locked onto one non-negotiable principle:

> **Every business answer must be derivable from TigerBeetle account balances alone — no aggregation query, no table scan, no SQL join. The balance IS the answer.**

Today, we are releasing **[Recon Engine v0.1.0](https://github.com/kbynd/recon-engine)** under **Apache License 2.0**: a **100% domain-agnostic, multi-tenant double-entry ledger & reconciliation engine** built on **TigerBeetle (OLTP)**, **PostgreSQL (OLGP)**, **CUE**, and **CEL**.

---

## 1. The Architecture: Why TigerBeetle + PostgreSQL (OLTP + OLGP)?

![Recon Engine Architecture: Declarative CUE/CEL + OLTP/OLGP Split](images/00-flagship-architecture.jpg)

The first question every architect asks is: *"Why not just build double-entry tables inside PostgreSQL?"*

Two concrete reasons:

1. **VOPR-validated accounting correctness:** TigerBeetle is not just fast — its double-entry state machine, strict serializability, `DebitsMustNotExceedCredits` guards, two-phase `Pending` / `PostPending` / `VoidPending` holds, atomic cross-ledger `Linked` transfer chains, and storage fault repair are fuzz-tested across millions of fault-injected simulated years (VOPR). Hand-rolling that in SQL pushes every MVCC edge case, lock-ordering deadlock, and partial-capture race onto your own team.
2. **Hot-account contention:** In any real marketplace, every single booking hits the same hot accounts (`PaymentGatewayMirror[IN]`, `PlatformRevenue[IN, 2026-12-30]`, `SupplierInventory[TAJ-GOA, DELUXE]`). TigerBeetle absorbs hot-account bursts via single-threaded group commits (`<= 8,189` transfers per fsync) with zero deadlocks and O(1) fixed-size balance reads forever.

At the same time, TigerBeetle deliberately has **no strings, no SQL queries, and no ad-hoc metadata**. So Recon Engine embraces the exact **OLTP + OLGP** split:

- **TigerBeetle (OLTP Data Plane):** Owns numeric balances, overdraft/overbooking caps, 15-minute pending holds, and atomic cross-ledger financial chains.
- **PostgreSQL (OLGP Control Plane):** Owns `ledger_events` (immutable event log & cold DR replay source), `tb_account_map` (`uint128` ID ↔ string index), `scheduled_actions` (durable TTL holds via `FOR UPDATE SKIP LOCKED`), `tb_cdc_outbox` (relayed to NATS JetStream), `config_versions`, SHA-256 tenant API keys, and `admin_audit_log`.

---

## 2. Declarative Accounting: Zero Go Code for New Business Rules

![Zero Go Code: From CUE Declaration to Atomic TigerBeetle Plan](images/00-flagship-cue-pipeline.jpg)

Most ledger platforms hardcode business commands (`BookingPaid`, `SettlementRun`, `CommissionClawback`) directly into Go or Java services. Every time finance introduces a new tax tier, a new legal entity, or a refund receivable account, engineering has to ship a new binary.

Instead, `recon-engine`'s Go core (`src/`) contains **zero domain-specific code**. Every business domain is declared in a **CUE** pack unified against a strict `#LedgerSpec` schema, paired with **money-safe CEL** expressions (floating-point math is banned at compile time; everything runs in integer minor units and basis points).

From a single CUE flow like `PayOrder` (shown above from `configs/starter/ledger.cue`), Recon Engine compiles everything automatically:

- **Compile-time safety (`recon-ctl validate` & `recon-ctl diff`):** Verifies ledger isolation, unique transfer codes, CEL type safety, and blocks `BREAKING` TigerBeetle schema mutations in CI PRs while allowing safe additive zero-downtime hot-swaps.
- **Offline golden simulation (`recon-ctl test`):** Executes bundled business scenarios, overdraft/overbooking rejections, and blocking proofs (P2, P4, P5) before a single line touches production.
- **Ecosystem-ready APIs & SDKs:** Exposes `POST /v1/tenants/{t}/commands/{flow}` and exports **OpenAPI `3.0.3` / `3.1.0`** specs with named schemas ready for **`oapi-codegen`** (Go) and **`openapi-typescript`** (TypeScript).
- **Live `/admin` Configurator UI:** Inspect domain tables, run commands, resolve P1 reconciliation exceptions via T7 forward corrections, and hot-swap tenant specs across pods with zero restart.

![Recon Engine /admin Configurator UI](../images/recon-engine-admin-ui.jpg)

---

## 3. Proving It Live: GlobalBed Exchange (B2B Travel Marketplace)

![GlobalBed Exchange — Multi-Agent × Multi-Supplier B2B Travel Marketplace](../images/globalbed-marketplace-ui.jpg)

To prove the engine on real-world accounting complexity instead of toy wallet demos, we built **GlobalBed Exchange** (`configs/b2b_travel/` + `examples/travel-marketplace/`): an interactive B2B travel marketplace where **4 global travel agents** (MakeMyTrip `INR`, Thomas Cook `GBP`, DER Touristik `EUR`, Expedia TAAP `USD`) race to book hotel rooms from **4 multi-currency suppliers** (Taj Hotels `INR`, Marriott Europe `EUR`, Hilton `USD`, Accor UK `GBP`).

Every hard B2B accounting problem runs natively inside TigerBeetle with zero custom Go ledger logic:

- **Zero-Join Agent × Supplier Matrix:** Every hold debits `SupplierInventory` and credits `AgentSupplierBookings[agent_id, supplier_id, date, hotel, room]`. Answering *"how many rooms did Thomas Cook confirm from Marriott?"* is an O(1) balance lookup — zero `SUM()` queries.
- **Zero Overbooking & Hard Credit Caps:** 12 concurrent requests racing for 5 villas → TigerBeetle confirms exactly 5 and rejects 7 with `TransferExceedsCredits`. Prepaid agent wallets enforce deposit and credit caps the exact same way.
- **Atomic 5-Leg Cross-Currency FX Chains:** A UK agent paying in `GBP` for a `EUR` hotel atomically bridges `FXTransitSell` (`GBP`) and `FXTransitBuy` (`EUR`) in one linked batch, later settled via `FXSettled` into `FXGainLoss`.
- **Post-Settlement Clawbacks:** Cancelling a booking *after* the supplier wire went out or *after* agent commission was paid automatically routes reversals into `SupplierReceivable`, `AgentCommissionClawback`, and `FXRefundTransit` without ever violating `DebitsMustNotExceedCredits`.
- **P1 Drift → T7 Forward Correction:** Inject a simulated supplier extranet mismatch, flag a P1 exception, and resolve it with an immutable forward `InventoryCorrection` event while blocking proofs (P2, P4, P5) prevent `COMPLETED` status on drift.

---

## 4. Real Benchmarks & Hard-Won Real-TB Lessons

![Grafana Soak Dashboard — Command vs. Selective Reconcile Latency, Micro-Batcher & Heap](../images/grafana-soak-dashboard.jpg)

Running soak tests and adversarial QA suites against **real TigerBeetle + PostgreSQL** uncovered four engineering surprises you only see when real storage engines are under load:

- **1-stage unified micro-batching beat 2-stage pipelining by ~2×** (`~1,127` vs `581 cmds/s` on a single local TB node) because TigerBeetle is single-threaded and commits one fsync per batch — keeping accounts and transfers in one unified stage halved round trips.
- **Selective `ProofAccounts` filtering cut `POST /reconcile` latency from 2.3–4.4s down to 49–65ms** (`~220ms` under soak load) with a flat **42–50 MiB** Go heap (visible in the Grafana dashboard above).
- **Real TigerBeetle caught a `PostPendingTransfer` bug our simulator masked:** Passing `Amount: 0` posts *zero* rooms on real TigerBeetle `0.16.78` — full capture requires TigerBeetle's `AMOUNT_MAX` (`2^128 - 1`) sentinel.
- **Live 3-node VSR `kill -9` drill + cold DR replay:** Killing replica 2 mid-traffic continued committing with zero errors on 2/3 quorum, and `recon-ctl dr-replay` rebuilt a cold empty TigerBeetle cluster from committed PostgreSQL events with **byte-for-byte identical account IDs and balances**.

---

## 5. Try Recon Engine in 5 Minutes

We ship a 3-tier progression of CUE packs — start with the 1-file `configs/starter/` wallet ledger, explore `configs/b2b_travel/` (GlobalBed Exchange), or inspect the full enterprise OTA pack in `configs/travel/`:

```bash
git clone https://github.com/kbynd/recon-engine.git
cd recon-engine

# 1. Validate & simulate the 5-minute starter ledger pack offline
cd src
go run ./cmd/recon-ctl validate ../configs/starter
go run ./cmd/recon-ctl test     ../configs/starter

# 2. Launch the interactive GlobalBed Exchange B2B Marketplace (real embedded TigerBeetle!)
cd ..
USE_REAL_TB=1 ./scripts/start_marketplace_demo.sh
# Marketplace UI: http://127.0.0.1:8095
# Core /admin UI: http://127.0.0.1:8080/admin

# 3. Run the live 3-node TigerBeetle kill-9 HA + cold DR replay chaos drill
./scripts/ha_dr_chaos_test.sh
```

---

## What's Next in This Series

Over the next 5 articles, we will open the hood on every piece of the engine with real code, benchmarks, and war stories:

1. **Zero Go Code for New Accounting Rules:** Compiling CUE + CEL into Atomic TigerBeetle Plans
2. **Modeling a Multi-Agent Travel Marketplace in Double-Entry:** FX, Clawbacks, and 3 Real Bugs Our QA Suite Caught
3. **Why Our Clever 2-Stage TigerBeetle Micro-Batcher Was 2× Slower** *(and Two Other Real-TB Surprises)*
4. **Making TigerBeetle + PostgreSQL Crash-Safe Together:** Window A/B Recovery, Leases, and Multi-Pod Sync
5. **Running 6-Node TigerBeetle on AWS:** `kill -9` Quorum Drills, Quiesced Backups, and Deterministic DR Replay

**Repo (Apache 2.0):** https://github.com/kbynd/recon-engine

Issues, architectural critiques, and new CUE domain packs (fintech escrow, SaaS usage billing, logistics inventory) are very welcome — see `CONTRIBUTING.md` to jump in.
