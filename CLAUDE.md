# CLAUDE.md

Guidance for coding agents working in this repository.

## Project Overview

A **configurable double-entry ledger & reconciliation platform** built on **TigerBeetle**, split cleanly into two independent layers:

1. **Core Ledger Engine (`src/`)** — 100% domain-agnostic Go runtime. Compiles a declarative **CUE** ledger specification (`#LedgerSpec`), type-checks and compiles **CEL** rules, builds TigerBeetle plans via `pkg/flows.Builder`, enforces invariants **I1–I8**, writes `tb_account_map` + `tb_cdc_outbox`, runs durable TTL schedules, executes reconciliation proofs (**P1–P5**), and hosts the Option B Runtime Configurator UI (`/admin`).
2. **Domain Config Packs (`configs/`) + External Adapters (`adapters/`)** — Business-specific topology, reference tables, rules, proofs, and scenarios live in CUE (e.g. `configs/travel/`). Domain master data (`vendors`, `contracts`, `rate_plans`) lives strictly outside the Core Engine in standalone adapters (e.g. `adapters/travel/`) that talk to `recon-engine` over HTTP.

Core principle: **every business answer is derivable from TigerBeetle account balances alone — no aggregation query, no scan, no join. The balance IS the answer.**

## Repository Layout

```text
travel_recon/
├── configs/travel/            # Travel Marketplace CUE domain pack (v2.2.0)
│   ├── ledgers.cue            # inventory(1000), INR(700), GBP(826), USD(840), EUR(978)
│   ├── markets.cue            # tables.markets: legal_market -> currency + default tax_tier
│   ├── accounts.cue           # 25 accounts: 2-account inventory, market sell-side, vendor, FX, subsidy, dispute, clawback
│   ├── flows.cue              # 21 business commands (T1–T11, MultiNight, Subsidies, Clawbacks, Chargebacks, FX Refund)
│   ├── proofs.cue             # P2 inventory conservation, P4 clearing zero, P5 gateway zero
│   └── scenarios.cue          # 25 executable golden scenarios (also used as OpenAPI command examples)
├── adapters/travel/           # Standalone Go module: vendors, contracts, rate_plans, enrichment
├── specs/
│   ├── engine.md              # Core Ledger Engine & Configurer specification
│   ├── recon.md               # Original Travel Marketplace requirements spec
│   ├── ids.md                 # Deterministic BLAKE3 ID derivation spec
│   └── events.md              # Event model & correlation spec
└── src/                       # Core Ledger Engine Go module (zero travel-specific code)
    ├── cmd/
    │   ├── recon-ctl/         # Phase A Configurer CLI: validate, inspect, test, diff, openapi
    │   └── recon-engine/      # Core Engine server (HTTP API, /admin UI, TTL scheduler, NATS)
    ├── internal/tbserver/     # Embedded TigerBeetle process manager
    └── pkg/
        ├── ids/               # Deterministic BLAKE3 account & transfer IDs (no uuid.New())
        ├── spec/              # CUE #LedgerSpec schema, loader, static verifier, compatibility diff
        ├── rules/             # Money-safe CEL compiler & evaluator (no floats, lookup tables)
        ├── flows/             # Domain-agnostic TigerBeetle Plan IR & fluent Builder
        ├── engine/            # Compiled Spec -> Plan builder, views evaluator, TB simulator
        ├── corestore/         # Generic Postgres & Memory store (I1, I2, I5, I6, I8, outbox, configs)
        ├── executor/          # Atomic event executor, batch pass ordering, durable TTL scheduler
        ├── tbbackend/         # CGO TigerBeetle client wrapper (isolated from pure-Go core pkgs)
        ├── recon/             # Reconciliation runner (P1 external compare, P2/P4/P5 proofs, I8, T7)
        ├── coreapi/           # Single-tenant HTTP handler (/v1/events/{flow}, /v1/accounts/{account}, ...)
        ├── tenant/            # Multi-tenant Registry, Business Command API (/v1/tenants/{t}/commands/{cmd}), OpenAPI 3.1
        ├── coreworker/        # Generic NATS JetStream worker preserving source event_id
        └── admin/             # Option B Runtime Configurator API & multi-tenant /admin UI (with Command Playground)
```

## Key Accounting Rules (Travel Pack: `configs/travel/`)

- **Two-account inventory isolation:** `VendorAllotment` (code `103`) tracks contractual allotment (T1/T2 only); `VendorInventory` (code `100`, `DebitsMustNotExceedCredits`) tracks operational availability.
- **Legal-market currency & tax isolation:** Selling currency and default tax regime are derived from `tables.markets` via CEL `lookup('markets', legal_market, 'currency')`. Sell-side accounts (`CustomerCollected`, `PaymentGatewayMirror`, `PlatformRevenue`, `TaxPayable`) partition by `legal_market` (so `DE` 19% VAT and `FR` 20% VAT remain separate legal-entity books on `LedgerEUR`).
- **Same-currency vs. Cross-currency FX:**
  - `CustomerCollected` uses `credits_must_not_exceed_debits` (debits = collected, credits = refunded; TB enforces `refunded <= collected`).
  - `PaymentGatewayMirror` nets to `0` after every `BookingPaid` and `BookingCancelled`.
  - When `sell_currency != vendor_currency`, `BookingPaid` / `BookingCancelled` execute a **5-leg atomic linked chain spanning both ledgers** via `FXTransitSell` (`710`, sell ledger) and `FXTransitBuy` (`711`, vendor ledger).
  - `FXSettled` (T11) zeroes both FX transit accounts and records realized gain/loss in `FXGainLoss` (`712`).

## Invariants (I1–I8) — All Enforced & Tested

- **I1:** `tb_account_map` populated with exact `key_parts` before TB submission (`pkg/executor`).
- **I2:** Every transfer has `UserData.Hi == event_id != 0` pointing directly to `ledger_events.event_id` (source ID never overwritten).
- **I3:** Deterministic `DeriveAccountID` / `DeriveTransferID` (BLAKE3); `uuid.New()` banned.
- **I4 (P3):** `vendor_cost_sell + markup_amount + tax_amount == gross_collected` enforced by CEL pre-check before DB/TB writes.
- **I5:** `on_commit.schedule` persists durable `scheduled_actions` rows (e.g. `InventoryHeld` → 15m `InventoryVoided`); automatically cancelled on early confirm/void.
- **I6:** `COMMITTED` rows in `ledger_events` are immutable (enforced by Postgres trigger + MemoryStore); corrections issue new forward events (T7).
- **I7 (P4):** `SettlementClearing.net_balance == 0` enforced by CEL `post_checks` after `SettlementRun`.
- **I8 (P2):** Blocking proofs run at end of every reconciliation session; any failure sets `status = 'FAILED'` and blocks `COMPLETED` (enforced by Go + Postgres `CHECK`).

## Common Commands

```bash
# Run all Core Engine tests (pure Go, fast)
cd src && go test -v ./...

# Validate, inspect, simulate, and export OpenAPI spec for the Travel CUE pack
cd src && go run ./cmd/recon-ctl validate ../configs/travel
cd src && go run ./cmd/recon-ctl test     ../configs/travel
cd src && go run ./cmd/recon-ctl inspect  ../configs/travel
cd src && go run ./cmd/recon-ctl openapi  --tenant=travel-in --version=3.0.3 ../configs/travel > openapi.json

# Start Core Engine (multi-tenant Business Command API + /admin UI at http://127.0.0.1:8080/admin)
cd src && go run -ldflags="-extldflags=-Wl,-ld_classic" ./cmd/recon-engine \
  --tenant=travel-in:../configs/travel --sim --listen=127.0.0.1:8080

# Discover auto-generated commands & live OpenAPI spec (3.1.0 default, or ?version=3.0 for oapi-codegen)
curl http://127.0.0.1:8080/v1/tenants/travel-in/commands
curl http://127.0.0.1:8080/v1/tenants/travel-in/openapi.json
curl http://127.0.0.1:8080/v1/tenants/travel-in/openapi.json?version=3.0

# Test & run the standalone Travel Domain Adapter
cd adapters/travel && go test -v ./...
cd adapters/travel && go run ./cmd/travel-adapter --engine=http://127.0.0.1:8080 --listen=127.0.0.1:8090
```

> Note on macOS x86_64: Linking `tigerbeetle-go@v0.16.78` requires `-ldflags="-extldflags=-Wl,-ld_classic"` when building `cmd/recon-engine` (CGO is isolated to `pkg/tbbackend` so all core unit tests and `recon-ctl` run without it).
