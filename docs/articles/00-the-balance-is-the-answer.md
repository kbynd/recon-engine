# The Balance IS the Answer: Building a Declarative, Multi-Tenant Ledger & Reconciliation Engine on TigerBeetle

> *New to TigerBeetle's accounting model? Start with our precursor primer: [TigerBeetle: The Balancing Act](https://www.linkedin.com/pulse/tigerbeetle-balancing-act-kalyan-vennelakanti-gyoxf/) ([repo copy](00-primer-tigerbeetle-functional-features.md)).*

Every marketplace, OTA, and fintech starts the same way.

On day one, you have a `bookings` table, a `payments` table, and a `payouts` table in PostgreSQL. When finance asks *"how much do we owe Hotel Group X today?"* or *"how many rooms did Agent Y actually confirm?"*, someone writes a `SELECT SUM(...) FROM bookings JOIN payments ... WHERE status = 'CONFIRMED' AND cancelled_at IS NULL`.

Six months later, you have:
- **Overbooking races** when two travel agents grab the last room in the same millisecond.
- **Partial-refund drift** when a booking is cancelled *after* the supplier wire went out or *after* an agent's commission was paid.
- **Cross-currency headaches** when a UK travel agent pays in `GBP` for a European hotel contracted in `EUR` and treasury settles FX three days later at a different rate.
- **Nightly reconciliation spreadsheets** trying to figure out why the payment gateway, the supplier extranet, and your `bookings` table disagree by \$1,420.

When we set out to fix this properly, we locked onto one non-negotiable design principle:

> **Every business answer must be derivable from TigerBeetle account balances alone — no aggregation query, no table scan, no SQL join. The balance IS the answer.**

Today, we're open-sourcing **Recon Engine** under Apache 2.0: a **100% domain-agnostic, multi-tenant double-entry ledger & reconciliation engine** built on **TigerBeetle (OLTP)**, **PostgreSQL (OLGP)**, **CUE**, and **CEL**.

---

## Why TigerBeetle + PostgreSQL (OLTP + OLGP)?

A common first question is: *"Why not just build double-entry tables inside PostgreSQL?"*

Two reasons:

1. **VOPR-validated accounting correctness:** TigerBeetle isn't just fast — its double-entry engine, strict serializability, `DebitsMustNotExceedCredits` guards, two-phase `Pending`/`PostPending`/`VoidPending` holds, atomic cross-ledger `Linked` transfer chains, and storage corruption repair have been fuzz-tested across millions of fault-injected simulated years (VOPR). Hand-rolling that in SQL shifts every MVCC isolation anomaly, lock-ordering deadlock, and partial-post edge case onto your own team.
2. **Hot-account contention:** In any real marketplace, every booking touches the same shared rows (`PaymentGatewayMirror[IN]`, `PlatformRevenue[IN, 2026-12-26]`, `SupplierInventory[TAJ-GOA, DELUXE, 2026-12-28]`). TigerBeetle absorbs high-contention writes on hot accounts via single-threaded group commits (`<= 8,189` transfers per fsync) with zero deadlocks and O(1) fixed-size balance reads forever.

At the same time, TigerBeetle intentionally has **no strings, no SQL queries, and no ad-hoc metadata**. So we embrace the exact **OLTP + OLGP** split:

- **TigerBeetle (OLTP Data Plane):** Owns numeric balances, overdraft/overbooking caps, 15-minute pending holds, and atomic linked financial chains.
- **PostgreSQL (OLGP Control Plane):** Owns `ledger_events` (immutable event log), `tb_account_map` (ID ↔ string index), `scheduled_actions` (durable TTL holds via `FOR UPDATE SKIP LOCKED`), `tb_cdc_outbox` (relayed to NATS JetStream), `config_versions`, per-tenant API keys, and `admin_audit_log`.

```text
  CUE + CEL Domain Pack  ──▶  recon-engine (Go Core)  ──▶  TigerBeetle VSR (OLTP)
  (ledgers, accounts,            │   ├── Multi-Tenant API        (balances & guards)
   flows, proofs, tests)         │   ├── 1-Stage MicroBatcher
                                 │   ├── PendingSweeper (Window A/B crash healing)
                                 │   └── Reconciliation (P1 external + P2/P4/P5)
                                 │
                                 └──▶  PostgreSQL (OLGP Control Plane + Event Log)
                                 └──▶  NATS JetStream (CDC Outbox Relay)
```

---

## Declarative Accounting: Zero Go Code for New Business Rules

Most ledger projects hardcode business flows ("BookingPaid", "SettlementRun") into Go/Java services. Every time finance adds a new tax slab, a new legal entity, or a commission clawback account, engineering has to ship a new binary.

Instead, `recon-engine`'s Go codebase (`src/`) contains **zero travel-specific code**. Every business domain lives in a declarative **CUE** pack unified against a strict `#LedgerSpec` schema, with **money-safe CEL** expressions (floats are banned; everything is integer minor units and basis points).

Here is a real flow from our 5-minute starter pack (`configs/starter/ledger.cue`):

```cue
PayOrder: {
	opcode:      20
	description: "Atomically debits CustomerWallet and splits payment into MerchantPayable + PlatformFee"
	fields: {
		order_id:        { type: "string", required: true }
		customer_id:     { type: "string", required: true }
		merchant_id:     { type: "string", required: true }
		gross_amount:    { type: "uint",   required: true, min: 1 }
		merchant_amount: { type: "uint",   required: true, min: 1 }
		fee_amount:      { type: "uint",   required: true }
		fee_date:        { type: "date",   required: false }
	}
	bindings: [
		{ name: "fee_date", expr: "coalesce(fee_date, event.date)" },
	]
	pre_checks: [
		{
			name:    "amounts_balance"
			expr:    "merchant_amount + fee_amount == gross_amount"
			message: "merchant_amount + fee_amount must equal gross_amount"
		},
	]
	linked: true
	transfers: [
		{ leg: "order_charge_wallet",   code: 20, debit: "CustomerWallet", credit: "OrderClearing",   amount: "gross_amount" },
		{ leg: "order_credit_merchant", code: 21, debit: "OrderClearing",  credit: "MerchantPayable", amount: "merchant_amount" },
		{ leg: "order_credit_fee",      code: 22, when: "fee_amount > 0", debit: "OrderClearing", credit: "PlatformFee", amount: "fee_amount" },
	]
	post_checks: [
		{ name: "clearing_zero", expr: "sum_view(accounts, 'OrderClearing', 'net_balance') == 0" },
	]
}
```

From that declaration alone, `recon-engine` automatically:
1. Validates the graph statically (`recon-ctl validate`) and verifies ledger isolation.
2. Runs bundled golden scenarios and blocking proofs offline (`recon-ctl test`).
3. Exposes `POST /v1/tenants/{tenant}/commands/PayOrder` and emits an **OpenAPI `3.0.3` spec** with named schemas ready for **`oapi-codegen`** (Go) and **`openapi-typescript`** (TypeScript).
4. Enforces `recon-ctl diff` in CI — automatically **blocking any PR that mutates an immutable TigerBeetle ledger/account/transfer code** on a live tenant, while allowing safe additive hot-swaps with zero downtime.

---

## Proving It on a Real-Life Multi-Agent, Multi-Supplier Travel Marketplace

To push the engine beyond toy demos, we built **GlobalBed Exchange** (`configs/b2b_travel/` + `examples/travel-marketplace/`): a real-life B2B travel exchange where **4 global travel agents** (MakeMyTrip `INR`, Thomas Cook `GBP`, DER Touristik `EUR`, Expedia TAAP `USD`) race to book hotel rooms from **4 multi-currency suppliers** (Taj Hotels `INR`, Marriott Europe `EUR`, Hilton `USD`, Accor UK `GBP`).

Every hard B2B accounting problem runs natively in TigerBeetle:
- **Zero-Join Agent × Supplier Matrix:** Every hold debits `SupplierInventory` and credits `AgentSupplierBookings[agent_id, supplier_id, date, hotel, room]`. Answering *"how many rooms did Thomas Cook book from Marriott?"* is a single O(1) TB balance lookup.
- **Zero Overbooking & Hard Credit Caps:** 12 concurrent threads racing for 5 villas → TigerBeetle confirms exactly 5 and rejects 7 with `TransferExceedsCredits`. Prepaid agent wallets enforce deposit/credit limits identically.
- **5-Leg Cross-Currency FX Chains:** A UK agent paying in `GBP` for a `EUR` hotel atomically bridges `FXTransitSell` (`GBP`) and `FXTransitBuy` (`EUR`) in one linked batch, settled later via `FXSettled` into `FXGainLoss`.
- **Post-Settlement Clawbacks:** Cancelling a booking *after* the supplier was wired or *after* agent commission was paid automatically routes reversals to `SupplierReceivable`, `AgentCommissionClawback`, and `FXRefundTransit` without ever violating `DebitsMustNotExceedCredits`.
- **P1 Drift → T7 Forward Correction:** Inject a simulated supplier extranet mismatch, flag a P1 reconciliation exception, and resolve it via a forward compensating `InventoryCorrection` event (preserving immutable event history) while blocking proofs (P2, P4, P5) gate session completion.

---

## Real Numbers & Hard-Won Lessons (Preview of the Series)

Building and soak-testing this against real TigerBeetle + PostgreSQL taught us lessons you only find when running real storage engines under load:

- **1-stage unified micro-batching beat 2-stage pipelining by ~2×** (`1,127` vs `581 cmds/s` on a single local TB node) because TigerBeetle is single-threaded and commits one fsync per batch.
- **Selective `ProofAccounts` filtering cut `POST /reconcile` latency from 2.3–4.4s down to 49–65ms** (`~220ms` under soak load) with a flat **42–50 MiB** Go heap.
- **Real TigerBeetle caught a `PostPendingTransfer` bug our simulator hid:** Passing `Amount: 0` posts *zero* rooms on real TigerBeetle `0.16.78` — full confirmation requires TigerBeetle's `AMOUNT_MAX` (`2^128 - 1`) sentinel.
- **Live 3-node VSR kill drill & cold DR replay:** Killing replica 2 (`kill -9`) mid-traffic continued committing with zero errors on 2/3 quorum, and `recon-ctl dr-replay` rebuilt a cold empty TigerBeetle cluster from committed events with **byte-for-byte identical account IDs and balances**.

We'll unpack each of these in depth over the next 5 articles in this series:
1. **Compiling CUE + CEL into Atomic TigerBeetle Plans**
2. **Modeling a Multi-Agent B2B Travel Marketplace & 3 Real Bugs Our QA Suite Caught**
3. **Why Our Clever 2-Stage TigerBeetle Micro-Batcher Was 2× Slower (+ the `AMOUNT_MAX` War Story)**
4. **Dual-Store Crash Safety Between TigerBeetle and PostgreSQL (Window A/B Recovery & Multi-Pod HA)**
5. **Running 6-Node TigerBeetle on AWS: Kill-9 Chaos Drills, Quiesced Backups & Deterministic DR Replay**

---

## Try It Yourself in 5 Minutes

```bash
# 1. Validate & simulate the 5-minute starter ledger pack
cd src
go run ./cmd/recon-ctl validate ../configs/starter
go run ./cmd/recon-ctl test     ../configs/starter

# 2. Or launch the full interactive B2B Travel Marketplace demo (with real TigerBeetle!)
cd ..
USE_REAL_TB=1 ./scripts/start_marketplace_demo.sh
# Open http://127.0.0.1:8095 (Marketplace) and http://127.0.0.1:8080/admin (Engine Console)

# 3. Or run the live 3-node TigerBeetle kill-9 HA + cold DR replay chaos drill!
./scripts/ha_dr_chaos_test.sh
```

Feedback, issues, and new CUE domain packs (fintech escrow, SaaS usage billing, marketplace payouts) are very welcome — check out `CONTRIBUTING.md` to jump in!
