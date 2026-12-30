# Zero Go Code for New Accounting Rules: Compiling CUE + CEL into Atomic TigerBeetle Plans

Most double-entry ledger implementations end up tightly coupled to the first business they were built for.

You start with a `BookingService` that hardcodes account codes `100`, `200`, and `300`, builds TigerBeetle `types.Transfer` structs inline in Go, and embeds tax percentages in `if/else` blocks. Six months later, finance opens a legal entity in Germany (19% VAT) and France (20% VAT), product launches a prepaid B2B wallet, and operations asks for a clawback account. Suddenly every accounting change requires a Go PR, a binary deploy, and a manual migration prayer.

When we built **[Recon Engine](https://github.com/kbynd/recon-engine)**, we inverted that relationship: **the Go core engine (`src/`) knows nothing about travel, hotels, merchants, or tax rates.** Every ledger, account, transfer flow, invariant check, blocking proof, and golden test scenario is declared in **CUE** and evaluated with **money-safe CEL** — compiled at startup (or hot-swapped live!) into atomic TigerBeetle plans.

Here is how the compiler pipeline works, and why CUE + CEL turned out to be the ideal stack for declarative financial ledgers.

---

## Why CUE Instead of YAML or JSON?

We considered YAML and JSON Schema first, and rejected both quickly:

1. **Structural unification & schema enforcement:** CUE lets us define a strict meta-schema (`#LedgerSpec` in [`src/pkg/spec/schema.cue`](../../src/pkg/spec/schema.cue)) that rejects malformed ledgers, unknown account flags, invalid transfer modes, or missing required fields *before* a single line of business logic runs.
2. **Composable multi-file domain packs:** A large domain like [`configs/b2b_travel/`](../../configs/b2b_travel/) splits cleanly into `ledgers.cue`, `markets.cue`, `accounts.cue`, `flows.cue`, `proofs.cue`, and `scenarios.cue` under one package — CUE unifies them into a single canonical AST with a deterministic SHA-256 `content_hash`.
3. **Static graph verification before runtime:** After CUE unification, `pkg/spec.Verify` statically proves:
   - Every ledger code, account code, flow opcode, and transfer leg name is unique.
   - Every transfer's debit and credit accounts resolve to the **same ledger** (preventing accidental INR-to-EUR transfers at compile time).
   - Every `post_pending` / `void_pending` leg references an existing `pending` leg with a matching transfer code (TigerBeetle rejects mismatched codes with `TransferPendingTransferHasDifferentCode`).
   - Every `on_commit.schedule` points to a real flow with a valid duration.

---

## Money-Safe CEL: Banning Floats at Compile Time

Accounting rules need expressions: computing tax, checking conservation equations (`vendor_cost_sell + agent_commission + platform_markup + tax_amount == gross_charged`), conditionally firing cross-currency FX legs (`when: "is_cross_fx"`), and evaluating reconciliation proofs (`sum_view(accounts, 'OrderClearing', 'net_balance') == 0`).

We embedded **Google CEL (`cel-go`)** in [`src/pkg/rules/`](../../src/pkg/rules/) with deliberate financial guardrails:
- **No floating-point money:** All monetary fields are strictly `uint` / `int` minor units (paise, cents, pence) and basis points (`1800` = 18.00%).
- **Reference tables via `lookup()`:** Legal-market rules live cleanly in CUE tables instead of hardcoded `switch` statements:

```cue
tables: {
	markets: {
		IN: { currency: "INR", tax_tier: "1800", tax_type: "GST" }
		DE: { currency: "EUR", tax_tier: "1900", tax_type: "VAT" }
		FR: { currency: "EUR", tax_tier: "2000", tax_type: "VAT" }
		GB: { currency: "GBP", tax_tier: "2000", tax_type: "VAT" }
		US: { currency: "USD", tax_tier: "0",    tax_type: "NONE" }
	}
}
```

Inside a flow, CEL bindings resolve the selling currency and tax tier dynamically:

```cue
bindings: [
	{ name: "sell_currency", expr: "lookup('markets', legal_market, 'currency')" },
	{ name: "tax_tier",      expr: "string(coalesce_int(tax_rate_bps, int(lookup('markets', legal_market, 'tax_tier'))))" },
]
pre_checks: [
	{
		name:    "I4_amounts_balance"
		expr:    "supplier_cost_sell + agent_commission + platform_markup + tax_amount == gross_charged"
		message: "split must equal gross_charged in sell currency"
	},
]
```

Every CEL expression is **type-checked and compiled once** when the tenant loads — zero parsing overhead on the hot path.

---

## Deterministic BLAKE3 IDs & Cryptographic Multi-Tenancy

A subtle trap when using TigerBeetle is generating random UUIDs (`uuid.New()`) for accounts and transfers. Random IDs break idempotency on network retries and force you to do a Postgres lookup *before* every write just to find an account's `uint128` ID.

We banned `uuid.New()` completely (Invariant I3). Instead, [`src/pkg/ids/`](../../src/pkg/ids/) derives every `uint128` ID deterministically with **BLAKE3**:

- **Account ID:** `BLAKE3(len-prefixed ["tenant:" + tenantID, account.prefix, key_part_1, key_part_2, ...])[:16]`
- **Transfer ID:** `BLAKE3(eventID, correlatedEventID, "tenant:" + tenantID + ":" + legName)[:16]`

Two huge wins fall straight out of this:
1. **Zero-lookup O(1) reads & retries:** Re-submitting the same `event_id` produces the *exact* same transfer IDs, so TigerBeetle natively deduplicates retries via `TransferExists`.
2. **Cryptographic multi-tenant isolation on one TigerBeetle cluster:** Tenant `acme` and Tenant `globex` can both define account code `100` (`CustomerWallet`) and transfer code `20` on the **exact same TigerBeetle cluster** with mathematically zero chance of ID collision.

---

## Protecting Immutable Ledgers with `recon-ctl diff`

In TigerBeetle, once a single transfer writes to an account, that account's `(ledger, code, flags, key_parts)` and transfer's `(code, leg)` are **immutable forever**. Mutating them in a config update would either fail on TigerBeetle (`AccountExistsWithDifferentFlags`) or silently orphan balances under new derived IDs.

So we built a structural compatibility diff engine ([`src/pkg/spec/diff.go`](../../src/pkg/spec/diff.go)) that classifies every change between two CUE versions as **`SAFE`** or **`BREAKING`**:

- **`SAFE` (allowed for zero-downtime live hot-swap):** Adding a new market row (`ES: { currency: "EUR", tax_tier: "2100" }`), adding a new account, adding a new flow, adding an optional field, or adding a new proof.
- **`BREAKING` (blocked in CI & rejected with `HTTP 409` on `/admin/configs/activate`):** Changing an existing ledger code, account code/prefix/flags/key tuple, or transfer code/endpoints.

In CI ([`.github/workflows/ci-and-tenant-packs.yml`](../../.github/workflows/ci-and-tenant-packs.yml)), every PR touching `configs/*/` automatically runs:

```bash
recon-ctl validate configs/b2b_travel
recon-ctl test     configs/b2b_travel
recon-ctl diff     /tmp/base-repo/configs/b2b_travel configs/b2b_travel
```

And during live operations, `recon-ctl upgrade` runs server-side `/admin/configs/validate` + `/admin/configs/simulate` before saving a versioned draft and atomically swapping the live engine via `Executor.SwapEngine()`.

---

## Auto-Generated OpenAPI `3.0.3` Instead of Custom SDK Codegen

Every CUE flow automatically becomes a REST command (`POST /v1/tenants/{tenant}/commands/{flow}`). Initially, we considered writing a custom Go/TypeScript SDK generator inside `src/` — and then realized the Go and TypeScript ecosystems *already solved this*!

Instead of maintaining bespoke codegen, we upgraded [`src/pkg/engine/openapi.go`](../../src/pkg/engine/openapi.go) to emit ecosystem-grade **OpenAPI `3.0.3` and `3.1.0`** specs directly from the compiled CUE AST:
- Named `components.schemas` (`<Flow>Request` for every flow, `CommandResult`, `AccountViewsResult`, `ReconcileRequest`, `ErrorResponse`)
- `format: "int64"` on all integer/money fields
- `components.securitySchemes.BearerAuth`
- Executable request examples pulled straight from `scenarios.cue`

Now any consuming team generates a strongly-typed SDK straight from the live server or offline via `recon-ctl openapi`:

```bash
# Export OpenAPI 3.0.3 spec offline
recon-ctl openapi --tenant=starter --version=3.0.3 configs/starter > openapi.json

# Generate idiomatic Go client with oapi-codegen v2
go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen \
  -package ledgerclient -generate types,client openapi.json > client.gen.go

# Generate TypeScript types with openapi-typescript
npx openapi-typescript openapi.json -o ledger-api.d.ts
```

---

## Try Writing Your Own Flow in 2 Minutes

Check out [`configs/starter/ledger.cue`](../../configs/starter/ledger.cue) — a complete USD wallet, order payment, refund, and settlement ledger in ~130 lines of CUE. Try adding a `CashbackReward` flow or a new currency ledger, then run:

```bash
cd src
go run ./cmd/recon-ctl validate ../configs/starter
go run ./cmd/recon-ctl test     ../configs/starter
```

*Next in the series: **Article 2 — Modeling a Multi-Agent, Multi-Supplier Travel Marketplace in Double-Entry (FX, Clawbacks, and 3 Bugs Our QA Suite Caught).***
