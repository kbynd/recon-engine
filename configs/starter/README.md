# Starter Ledger Pack — 5-Minute Self-Test

`configs/starter/` is a single-file, zero-jargon **"Hello Ledger"** (`USD`, 6 accounts, 4 commands, 1 blocking proof, 2 executable scenarios) so you can validate, run, and tweak your own ledger rules in 5 minutes.

## 1. Validate & Simulate Locally (No Server Needed)

```bash
cd src
go run ./cmd/recon-ctl validate ../configs/starter
go run ./cmd/recon-ctl test     ../configs/starter
go run ./cmd/recon-ctl inspect  ../configs/starter
```

## 2. Start `recon-engine` with the Starter Pack

```bash
cd src
# Simulator mode (instant start):
go run -ldflags="-extldflags=-Wl,-ld_classic" ./cmd/recon-engine \
  --tenant=starter:../configs/starter --sim --listen=127.0.0.1:8080

# Or with REAL embedded TigerBeetle:
go run -ldflags="-extldflags=-Wl,-ld_classic" ./cmd/recon-engine \
  --tenant=starter:../configs/starter --tb-data=/tmp/tb-starter --dev-no-auth --listen=127.0.0.1:8080
```

*(Omit `-ldflags="-extldflags=-Wl,-ld_classic"` on Linux or Apple Silicon.)*

## 3. Execute Commands & Watch TigerBeetle Enforce Limits

```bash
# 1. Fund Alice's wallet with $100.00 (10,000 cents)
curl -s -X POST http://127.0.0.1:8080/v1/tenants/starter/commands/FundWallet \
  -H 'Content-Type: application/json' \
  -d '{"event_id":1,"payload":{"customer_id":"alice","amount":10000,"funding_ref":"ACH-1"}}' | jq

# 2. Pay a $60.00 order ($54.00 merchant + $6.00 platform fee)
curl -s -X POST http://127.0.0.1:8080/v1/tenants/starter/commands/PayOrder \
  -H 'Content-Type: application/json' \
  -d '{"event_id":2,"payload":{"order_id":"ORD-1","customer_id":"alice","merchant_id":"acme","gross_amount":6000,"merchant_amount":5400,"fee_amount":600}}' | jq

# 3. Try to overspend ($50.00 when only $40.00 remains) -> TigerBeetle rejects with TransferExceedsCredits!
curl -s -X POST http://127.0.0.1:8080/v1/tenants/starter/commands/PayOrder \
  -H 'Content-Type: application/json' \
  -d '{"event_id":3,"payload":{"order_id":"ORD-OVERDRAFT","customer_id":"alice","merchant_id":"acme","gross_amount":5000,"merchant_amount":4500,"fee_amount":500}}' | jq

# 4. Read Alice's live balance directly from TigerBeetle (O(1) lookup, zero SQL joins)
curl -s "http://127.0.0.1:8080/v1/tenants/starter/accounts/CustomerWallet?customer_id=alice" | jq

# 5. Run reconciliation proof (P_clearing_zero == 0)
curl -s -X POST http://127.0.0.1:8080/v1/tenants/starter/reconcile \
  -H 'Content-Type: application/json' \
  -d '{"session_ref":"starter-check-1","scope":"all"}' | jq
```

## 4. Explore the UI & Typed SDK Spec

- **Configurator UI & Command Playground:** <http://127.0.0.1:8080/admin>
- **OpenAPI 3.0.3 Spec (for `oapi-codegen` / `openapi-typescript`):** <http://127.0.0.1:8080/v1/tenants/starter/openapi.json?version=3.0>

Try editing `configs/starter/ledger.cue` (for example, add a `TaxPayable` account or a `CashbackReward` flow) and hot-swapping it live via the `/admin` CUE Editor or `recon-ctl upgrade`!
