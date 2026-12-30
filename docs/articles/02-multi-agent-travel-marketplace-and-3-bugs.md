# Modeling a Multi-Agent, Multi-Supplier Travel Marketplace in Double-Entry (FX, Clawbacks, and 3 Bugs Our QA Suite Caught)

Toy ledger tutorials always show the same example: *Alice sends \$10 to Bob.*

Real marketplaces are never Alice-to-Bob. In a B2B travel exchange (think Hotelbeds, WebBeds, or TBO), you have:
- **Multiple hotel suppliers** contracted in different currencies (`INR`, `EUR`, `USD`, `GBP`) loading and revoking room allotments per hotel, room type, and stay date.
- **Multiple travel agents** operating in different legal markets (`IN` 18% GST, `GB` 20% VAT, `DE` 19% VAT, `US` 0% tax) with prepaid credit-line wallets, direct card gateways, and tiered agent commissions.
- **Concurrent races** where a dozen agents try to grab the last 5 villas at the same resort on the same night.
- **Messy post-booking lifecycles:** 15-minute checkout holds that expire, cross-currency FX treasury settlements days later, supplier wire runs, agent commission payouts — and then a guest cancels *after* all three have already been settled!

We modeled this entire exchange declaratively in [`configs/b2b_travel/`](../../configs/b2b_travel/) and built an interactive web app (**GlobalBed Exchange** in [`examples/travel-marketplace/`](../../examples/travel-marketplace/)) on top of `recon-engine` with **zero changes to `src/`**. Along the way, our adversarial real-TigerBeetle QA suite caught **3 real-world accounting bugs** that any production marketplace would hit.

---

## 1. Two-Account Inventory Isolation + Zero-Join Agent × Supplier Matrix

A classic travel-tech bug is using one counter for both *contractual allotment* and *live sellable rooms*. Once bookings, holds, cancellations, and operational write-downs mix into the same number, you can no longer prove what the hotel originally contracted versus what's currently sellable.

In [`configs/b2b_travel/accounts.cue`](../../configs/b2b_travel/accounts.cue), we track integer rooms on TigerBeetle's `inventory` ledger (`code: 1000`) using **five clean accounts**:

1. **`SupplierAllotment`** (`103`, `debits_must_not_exceed_credits`): Contractual allotment (touched *only* by `AllotmentLoaded` / `AllotmentRevoked` and T7 allotment corrections).
2. **`SupplierInventory`** (`100`, `debits_must_not_exceed_credits`): Live sellable room pool per `(supplier_id, business_date, hotel_code, room_type)`. **TigerBeetle hard-blocks overbooking** even when 50 agents race simultaneously.
3. **`AgentSupplierBookings`** (`105`, `debits_must_not_exceed_credits`): Keyed by **`[agent_id, supplier_id, business_date, hotel_code, room_type]`**.

Look what happens when Thomas Cook holds 2 rooms at Marriott Paris:
- `InventoryHeld` creates a **pending transfer** (`debit: SupplierInventory → credit: AgentSupplierBookings`, amount `2`) and persists a durable 15-minute auto-void schedule (`InventoryVoided`).
- `InventoryConfirmed` posts that pending transfer.
- `BookingCancelled` debits `AgentSupplierBookings` and credits `SupplierInventory` — **atomically linked** with the financial refund!

Because `AgentSupplierBookings` has `debits_must_not_exceed_credits`:
- Answering *"how many rooms did Agent X book from Supplier Y?"* is an **O(1) TigerBeetle point lookup** (zero SQL joins!).
- Double-cancelling a booking is **mathematically impossible in TigerBeetle** — the second cancel fails atomically on the room-release leg, rolling back the entire financial refund!

And our blocking conservation proof (`P2_inventory_conservation`) checks every single room across the entire exchange:

```cue
sum_view(accounts, 'SupplierInventory', 'available') +
sum_view(accounts, 'SupplierInventory', 'on_hold') ==
sum_view(accounts, 'InventoryPool', 'net_pooled') -
sum_view(accounts, 'AgentSupplierBookings', 'confirmed_rooms')
```

---

## 2. Hybrid Prepaid Agent Wallets + 5-Leg Cross-Currency FX Chains

Every `BookingPaid` enforces Invariant I4 via CEL *before* touching TigerBeetle:

```text
gross_charged == supplier_cost_sell + agent_commission + platform_markup + tax_amount
```

When a UK travel agent (`GBP`, `GB` legal market) books a Paris hotel contracted in `EUR` using their prepaid wallet (`AgentWallet`, `debits_must_not_exceed_credits`), TigerBeetle executes an **atomic cross-ledger linked chain**:

1. `AgentWallet (GBP)` → `PaymentGatewayMirror (GBP)` for `gross_charged` *(TB hard-blocks if the agent exceeds their deposit/credit limit!)*
2. `PaymentGatewayMirror (GBP)` → `FXTransitSell (GBP)` for `supplier_cost_sell`
3. `FXTransitBuy (EUR)` → `SupplierPayable (EUR)` for `supplier_cost`
4. `PaymentGatewayMirror (GBP)` → `AgentCommissionPayable (GBP)` for `agent_commission`
5. `PaymentGatewayMirror (GBP)` → `PlatformRevenue (GBP)` for `platform_markup`
6. `PaymentGatewayMirror (GBP)` → `TaxPayable (GBP, 2000 bps)` for `tax_amount`

Notice two beautiful invariants:
- **`PaymentGatewayMirror` nets to `0.00` after every single booking** (enforced by Proof P5).
- Later, when treasury converts `GBP` into `EUR` at the actual spot rate, `FXSettled` zeroes both `FXTransitSell` and `FXTransitBuy` and books the exact realized spread to **`FXGainLoss`** (`post_checks` assert both transit accounts equal `0`).

---

## 3. Three Real Accounting Bugs Our Adversarial QA Suite Caught

After building the marketplace, we wrote a 21-check adversarial QA script ([`scripts/qa_marketplace_real_tb.py`](../../scripts/qa_marketplace_real_tb.py)) that boots **real TigerBeetle**, fires 12 concurrent threads at 5 villas, drains wallets mid-hold, revokes allotments under active bookings, settles FX & suppliers, pays commissions, and tries to break everything.

18 checks passed immediately — and **3 failed, exposing real accounting bugs**:

### Bug 1: Gross `debits_posted` Inflating Confirmed Counts After Cancellation
- **Symptom:** After cancelling 1 of 8 confirmed rooms, the Agent × Supplier Matrix showed `7 confirmed`, while the Supplier summary card showed `8 confirmed`!
- **Root Cause:** `SupplierInventory.views.confirmed` was defined as `debits_posted` (cumulative lifetime bookings). When a booking cancels, `BookingCancelled` *credits* `SupplierInventory` (restoring `available`), leaving `debits_posted` permanently at `8`.
- **Fix:** Compute net active confirmed rooms per slot directly from `SUM(AgentSupplierBookings.confirmed_rooms)` across agents (`credits_posted - debits_posted`), reconciling 1-to-1 with `Allotted - Available - OnHold`.

### Bug 2: Cancelling a Booking *After* Agent Commission Was Paid Out
- **Symptom:** MakeMyTrip B2B earned ₹2,400 commission, we wired their full commission (`AgentCommissionPayable` dropped to `0`), and then a guest cancelled `BKG-SEED-001` → **rejected with `TransferExceedsCredits` on `cancel_commission`!**
- **Root Cause:** `AgentCommissionPayable` has `debits_must_not_exceed_credits` (to block over-paying agents). Once commission has already left the building, you can't debit a zeroed payable account.
- **Fix:** Added **`AgentCommissionClawback`** (`code: 221`, `credits_must_not_exceed_debits`) + `AgentCommissionClawbackOffset`. When `AgentCommissionPayable.payable < commission_reversal`, `BookingCancelled` sets `post_commission_payout: true` and debits `AgentCommissionClawback` — creating an auditable debit note owed *by* the agent, offset against future earnings.

### Bug 3: Cancelling a Cross-FX Booking *After* FX Settlement & Supplier Wire
- **Symptom:** We settled `GBP → EUR` FX transit (`FXTransitSell == 0`, `FXTransitBuy == 0`) and wired Marriott's EUR payable (`SupplierPayable == 0`), then cancelled `BKG-SEED-002` → **rejected with `TransferExceedsCredits`!**
- **Root Cause:** Exact same real-world settlement boundary — you can't reverse a zeroed payable or a closed FX transit pool.
- **Fix:** Added **`SupplierReceivable`** (`301`, supplier clawback debit note) + **`FXRefundTransitSell`** (`713`) and **`FXRefundTransitBuy`** (`714`) for reverse-FX refund pools. Before cancelling, the marketplace inspects live TB balances and automatically sets `post_supplier_settlement` and `post_fx_settlement`, routing cleanly while preserving every single TB balance guard.

After fixing all three (still **zero changes to `src/`** — purely CUE pack + marketplace app!), all **21/21 real-TigerBeetle checks passed (`bugs found = 0`)**.

---

## Run the Live Exchange Yourself

```bash
USE_REAL_TB=1 ./scripts/start_marketplace_demo.sh
# Marketplace UI: http://127.0.0.1:8095
# Core Engine:    http://127.0.0.1:8080/admin

# Or run the 21-check real-TigerBeetle adversarial QA suite:
python3 scripts/qa_marketplace_real_tb.py
```

*Next in the series: **Article 3 — Why Our Clever 2-Stage TigerBeetle Micro-Batcher Was 2× Slower (and Two Other Real-TB Surprises).***
