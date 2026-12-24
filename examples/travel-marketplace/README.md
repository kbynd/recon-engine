# GlobalBed Exchange — Multi-Agent × Multi-Supplier B2B Travel Marketplace

A real-life interactive B2B travel exchange built on top of **`recon-engine`** with **zero changes to the Core Engine (`src/`)**. All domain accounting rules live declaratively in [`configs/b2b_travel/`](../../configs/b2b_travel/).

## What It Demonstrates

- **4 Hotel Suppliers** across 4 currencies:
  - **Taj Hotels & Palaces** (`INR` — Goa, Mumbai)
  - **Marriott Europe** (`EUR` — Berlin, Paris)
  - **Hilton Americas** (`USD` — New York)
  - **Accor UK Luxury** (`GBP` — London)
- **4 Travel Agents** across 4 legal markets:
  - **MakeMyTrip B2B** (`IN` / `INR`, Prepaid Wallet, 10% commission, 18% GST)
  - **Thomas Cook UK** (`GB` / `GBP`, Prepaid Wallet, 12% commission, 20% VAT)
  - **DER Touristik DE** (`DE` / `EUR`, Prepaid Wallet, 8% commission, 19% VAT)
  - **Expedia TAAP US** (`US` / `USD`, Direct Card + Wallet, 10% commission, 0% tax)
- **Zero-Join Agent × Supplier Matrix:** Every booking credits `AgentSupplierBookings[agent_id, supplier_id, date, hotel, room]` and debits `SupplierInventory`. Answering *"how many rooms did Thomas Cook book from Marriott?"* is an O(1) TigerBeetle balance lookup.
- **Hard TigerBeetle Invariants:**
  - Zero overbooking when agents race concurrently (`SupplierInventory` `debits_must_not_exceed_credits`)
  - Prepaid wallet / credit-line cap (`AgentWallet` `debits_must_not_exceed_credits`)
  - Atomic cancel + refund blocking double-cancellations (`BookingCancelled` links room release + financial reversal)
  - 5-leg cross-currency FX bridge (`FXTransitSell` / `FXTransitBuy` → `FXSettled` → `FXGainLoss`)
  - Durable 15m hold auto-void schedules (I5), `SettlementClearing == 0` (I7), `PaymentGatewayMirror == 0` (P5), and P1 Extranet Drift → T7 `InventoryCorrection`.

## Quick Start

From the repository root:

```bash
./scripts/start_marketplace_demo.sh
```

Then open:
- **B2B Marketplace UI:** <http://127.0.0.1:8095>
- **Core Engine `/admin` UI:** <http://127.0.0.1:8080/admin>

To run against a **real TigerBeetle** instance instead of the in-memory simulator:

```bash
USE_REAL_TB=1 ./scripts/start_marketplace_demo.sh
```
