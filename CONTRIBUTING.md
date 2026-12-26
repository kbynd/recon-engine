# Contributing to Recon Engine

Thanks for your interest in contributing! We welcome bug reports, core engine improvements, observability enhancements, and **new declarative CUE domain packs** (e.g., fintech escrow, SaaS usage billing, marketplace payouts, logistics).

## Core Architectural Rules

1. **Keep `src/` 100% domain-agnostic:** Business-specific entities (hotels, vendors, airlines, merchants, tax slabs) belong strictly in `configs/<domain>/` (CUE packs) or external adapters (`adapters/`, `examples/`), never inside `src/`.
2. **Never break TigerBeetle immutability invariants (I1–I8):**
   - No `uuid.New()` for account/transfer IDs — always derive deterministically via `pkg/ids` (BLAKE3).
   - No floating-point math in accounting rules — integer minor units and basis points only.
   - Committed `ledger_events` rows are immutable (I6); errors are corrected via forward compensating flows.
3. **Never disable blocking reconciliation proofs (P2, P4, P5 / I8).**

## Local Development Setup

- **Go:** `1.26+` (pure-Go tests run without TigerBeetle CGO; `cmd/recon-engine` links `tigerbeetle-go@v0.16.78`).
- **macOS x86\_64 note:** When building/running `cmd/recon-engine`, pass `-ldflags="-extldflags=-Wl,-ld_classic"`.

### Running Tests

```bash
# Core Engine pure-Go race test suite
cd src && go test -race -count=1 ./pkg/... ./cmd/recon-ctl

# Validate & simulate every CUE domain pack
cd src
for dir in ../configs/*/; do
  go run ./cmd/recon-ctl validate "$dir"
  go run ./cmd/recon-ctl test "$dir"
done

# Travel Adapter & B2B Marketplace example tests
cd ../adapters/travel && go test -race -count=1 ./...
cd ../../examples/travel-marketplace && go test -race -count=1 ./...

# Optional: Live real-TigerBeetle adversarial QA & 3-node HA chaos drill
cd ../..
python3 scripts/qa_marketplace_real_tb.py
./scripts/ha_dr_chaos_test.sh
```

## Contributing a New CUE Domain Pack

1. Copy [`configs/starter/`](configs/starter/) to `configs/<your_domain>/`.
2. Define your `ledgers`, `tables`, `accounts`, `flows`, `proofs`, and executable golden `scenarios` (including negative guard scenarios asserting `TransferExceedsCredits` / `TransferExceedsDebits`).
3. Verify locally:
   ```bash
   cd src
   go run ./cmd/recon-ctl validate ../configs/<your_domain>
   go run ./cmd/recon-ctl test     ../configs/<your_domain>
   ```
4. Open a PR — GitHub Actions automatically runs `validate`, `test`, `diff`, and OpenAPI `3.0.3` export.

## Pull Request Checklist

- [ ] `go test -race ./...` passes cleanly across modified modules.
- [ ] All CUE packs pass `recon-ctl validate` and `recon-ctl test`.
- [ ] No `BREAKING` changes introduced to existing CUE packs (`recon-ctl diff` exits 0).
- [ ] No hardcoded secrets, local paths, or `.tigerbeetle` datafiles committed.
