# Why Our Clever 2-Stage TigerBeetle Micro-Batcher Was 2× Slower (and Two Other Real-TB Surprises)

Building a ledger against an in-memory mock feels great — everything passes in 5 milliseconds and scales linearly with CPU cores.

Then you plug in **real TigerBeetle + real PostgreSQL** under concurrent load, and reality politely hands you three humbling lessons. Here are the three biggest surprises we hit while load-testing and soak-testing **[Recon Engine](https://github.com/kbynd/recon-engine)** — with actual benchmark numbers and the fixes that worked.

---

## Surprise #1: Our "Clever" 2-Stage Micro-Batcher Cut Throughput in Half

TigerBeetle achieves its extraordinary throughput through **batching**: up to `8,189` transfers (or accounts) per network round-trip and disk fsync. If 64 HTTP goroutines submit 1 transfer each sequentially, you get 64 fsyncs and terrible throughput.

Our first micro-batcher ([`src/pkg/executor/batcher.go`](../../src/pkg/executor/batcher.go)) was a simple **1-stage unified batcher**: coalesce concurrent `CreateAccounts` calls into one batch and concurrent `CreateTransfers` calls into one batch over a `1ms` window (`<= 4,096` items).

Against real embedded TigerBeetle on a laptop SSD, it hit **`1,127 cmds/s`** (with ~4 transfers per command).

Then we got "clever." Since an event often creates accounts *before* submitting transfers, we hypothesized: *"What if we split the batcher into a **2-stage pipelined architecture** with separate account and transfer flush loops overlapping in flight?"*

We built it, ran the exact same `recon-load` benchmark against real TigerBeetle, and watched throughput **collapse**:

| Micro-Batcher Design | Real TigerBeetle Throughput | Relative Speed |
|---|---|---|
| **1-Stage Unified `MicroBatcher`** | **1,127 cmds/s** | **1.00× (Winner)** |
| **2-Stage Pipelined Split** | **581 cmds/s** | **0.52× (~2× slower!)** |

### Why Did Pipelining Hurt?
**TigerBeetle is intentionally single-threaded.** Every RPC batch (`CreateAccounts` or `CreateTransfers`) commits through **one sequential fsync** on the primary replica's journal.
- Splitting a request across two staggered batch windows **doubled the number of tiny fsyncs per command** and fractured batch sizes!
- Worse, because our `Executor` caches already-created account IDs in an in-memory map (`accountCache`), steady-state traffic has a **>99% account cache hit rate** — so `CreateAccounts` is rarely even called once accounts warm up!

**Lesson:** Never guess about TigerBeetle concurrency. Measure against a real TigerBeetle datafile, keep the batcher **1-stage unified**, and let TigerBeetle's own 8,189-item batch limit do the heavy lifting.

---

## Surprise #2: `POST /reconcile` Spiked to 4.4 Seconds (and Dropped to 49ms)

During our multi-minute soak test (Prometheus + Grafana scraping `/metrics`), command latency looked healthy — until `POST /reconcile` ran periodically in the background.

On Grafana, p99 HTTP latency jumped to **2.3–4.4 seconds**, and Go heap climbed toward **1 GiB**.

### What Happened?
Our reconciliation runner ([`src/pkg/recon/recon.go`](../../src/pkg/recon/recon.go)) was calling `repo.ListAccountMap(ctx)` — loading **every single account ever created** in `tb_account_map` (including tens of thousands of high-cardinality per-booking accounts like `CustomerCollected[booking_ref, legal_market]`), then fetching all of them from TigerBeetle via `LookupAccounts`!

Yet look at what our blocking proofs (`P2`, `P4`, `P5`) actually reference:
- `P2_inventory_conservation`: `VendorAllotment`, `InventorySource`, `VendorInventory`, `InventoryPool`, `InventoryTransit`
- `P4_settlement_clearing_zero`: `SettlementClearing`
- `P5_gateway_transit_zero`: `PaymentGatewayMirror`

**None of the proofs touch per-booking `CustomerCollected` accounts!**

### The Static-Analysis Fix
Because all proofs and `post_checks` are compiled CEL ASTs inside `Engine`, we added two static extractors:
1. **`Engine.ProofAccounts(scope)`** — extracts the exact set of account type names referenced by `sum_view(accounts, '<AccountName>', ...)` for the requested reconciliation scope, and queries Postgres via `ListAccountMapByNames(ctx, names)` (indexed on `(tenant_id, account_name)`).
2. **`Engine.PostCheckAccounts(flow)`** — skips `LookupAccounts` entirely on flows with 0 `post_checks` (and only looks up the exact accounts referenced by `post_checks`, instead of all 7 accounts in a booking plan!).

The result on the exact same soak test:

| Metric | Before Selective Filtering | After `ProofAccounts` + `PostCheckAccounts` |
|---|---|---|
| **`POST /reconcile` idle latency** | **2,300 – 4,400 ms** | **49 – 65 ms (~50× faster!)** |
| **`POST /reconcile` under soak load** | **4,400 ms** | **~220 ms** |
| **Go Heap Inuse (`heap_inuse_MiB`)** | Spiked to **~1,000 MiB** | Flat **42 – 50 MiB** |
| **Idle Goroutines** | — | Steady **16 – 20** (zero leaks) |

---

## Surprise #3: `PostPendingTransfer` with `Amount: 0` Silently Posted ZERO Rooms

This one is our favorite cautionary tale about simulators vs. real databases.

In our CUE flows (`InventoryConfirmed`), `room_count` is optional:
- Pass `room_count: 1` → partially confirm 1 room of a 2-room hold.
- Omit `room_count` (`0`) → confirm the **full** pending hold.

Our pure-Go simulator (`src/pkg/engine/sim.go`) implemented that naively:

```go
if postAmt == 0 {
    postAmt = origAmt // BUG: masked real TigerBeetle behavior!
}
```

Every unit test and all 29 CUE scenarios passed on `--sim`. Then we launched our live B2B Travel Marketplace against **real TigerBeetle `0.16.78`**, booked a room, and clicked **Cancel & Refund**:

```text
Cancel Rejected: tb CreateTransfer[0]: TransferExceedsCredits
```

Wait — how could `AgentSupplierBookings` have `0` posted credits right after `InventoryConfirmed` succeeded?!

Because in **real TigerBeetle's binary protocol**:
- `PostPendingTransfer` with **`Amount == 0`** literally posts **`0`** and releases the hold back to available!
- To post the **full pending amount**, TigerBeetle requires **`AMOUNT_MAX` (`2^128 - 1 = 0xffffffffffffffffffffffffffffffff`)**!

### The Clean Fix (Keeping Protocol Details Out of CUE)
We asked ourselves: *"Should domain authors write `2^128 - 1` in CUE?"*
**No!** `AMOUNT_MAX` is a uint128 wire-protocol sentinel (it doesn't even fit in CEL's signed `int64`). CUE owns the business policy (*is `room_count` optional or required?*), while Go's TigerBeetle adapter ([`src/pkg/flows/builder.go`](../../src/pkg/flows/builder.go)) owns the protocol encoding:

```go
var AmountMax = types.Uint128{
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
}

func (r *TransferRef) Amount(n uint64) *TransferRef {
	if r.def.flags.PostPendingTransfer && n == 0 {
		r.def.amount = AmountMax
		return r
	}
	r.def.amount = types.ToUint128(n)
	return r
}
```

And we immediately tightened `sim.go` to require `tr.Amount == flows.AmountMax` (never `0`), so the simulator can **never** diverge from real TigerBeetle on this again.

---

## Takeaways for Anyone Building on TigerBeetle

1. **Always benchmark against a real TigerBeetle datafile** — 1-stage unified batching matches TB's single-threaded journal fsync loop far better than multi-stage pipelines.
2. **Never scan high-cardinality accounts during reconciliation** — statically derive the exact accounts needed by your proofs.
3. **Run real-TigerBeetle integration & adversarial tests in addition to simulators** — protocol edge cases like `AMOUNT_MAX` only show up against the real binary.

*Next in the series: **Article 4 — Making TigerBeetle + PostgreSQL Crash-Safe Together: Window A/B Recovery, Leases, and Multi-Pod Sync.***
