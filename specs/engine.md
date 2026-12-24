# Core Ledger Engine & Configurer Specification

## Overview

The system separates **ledger physics** (Core Engine) from **business accounting rules** (Declarative CUE Domain Packs) and **domain master data** (External Adapters):

```text
External Adapter (e.g. adapters/travel)
  - Owns domain tables: vendors, contracts, rate_plans
  - Enriches events and POSTs to Core Engine over HTTP/NATS
          │
          ▼
Core Ledger Engine (src/cmd/recon-engine)
  - Loads & verifies CUE #LedgerSpec (pkg/spec)
  - Compiles money-safe CEL expressions once at load time (pkg/rules)
  - Translates EventEnvelopes -> TigerBeetle Plans via Builder IR (pkg/engine, pkg/flows)
  - Enforces I1–I8, CDC outbox, durable TTL scheduler (pkg/corestore, pkg/executor)
  - Runs reconciliation sessions & blocking proofs (pkg/recon)
  - Exposes generic /v1 API (pkg/coreapi) + Option B /admin Configurator UI (pkg/admin)
```

## CUE Meta-Schema (`#LedgerSpec`)

Defined in [src/pkg/spec/schema.cue](file:///Users/kalyan/projects/travel_recon/src/pkg/spec/schema.cue). A domain pack declares:

| Section | Purpose |
|---|---|
| `ledgers` | TigerBeetle ledger codes and units (e.g. `inventory: 1000`, `INR: 700`, `EUR: 978`, `USD: 840`, `GBP: 826`) |
| `tables` | Declarative reference lookup tables (e.g. `tables.markets` mapping `legal_market` → `currency`, `tax_tier`, `tax_type`) queried via CEL `lookup(table, key, col)` and validated via `in_table` |
| `accounts` | TB account code, key prefix, static `ledger` or dynamic `ledger_from`, deterministic `key` expressions, TB enforcement `flags`, and CEL `views` |
| `flows` | Event opcode, typed `fields`, sequential `bindings`, `pre_checks` (CEL), optional `for_each` + `row_bindings`, `transfers` (with `standard`/`pending`/`post_pending`/`void_pending`, `linked`, `when`), `post_checks` (CEL), and `on_commit.schedule` (durable TTL) |
| `proofs` | Named reconciliation/settlement/period-close assertions (`blocking: true` enforces Invariant I8) |
| `scenarios` | Bundled golden test scenarios executed against an in-memory TB simulator by `recon-ctl test` and `/v1/admin/configs/simulate` |

## Static Verification & Backward-Compatibility Diff

At load time (`pkg/spec.Verify` + `pkg/engine.Compile`) and via `recon-ctl diff`:
- **Ledger isolation:** Every transfer's debit & credit must resolve to the same ledger (cross-ledger transfers are rejected statically; dynamic-to-dynamic legs require a `when` guard and are also checked at runtime). Atomic `Linked` chains may span multiple currency ledgers (enabling atomic cross-currency FX booking & settlement).
- **Pending integrity:** `post_pending` / `void_pending` legs must reference an existing `pending` leg with matching transfer `code`.
- **Key completeness:** Every account key CEL expression is type-checked against every flow referencing that account.
- **No floats:** CEL outputs of type `double` are prohibited in ledger rules.
- **Compatibility diff:** Adding ledgers, markets/table entries, accounts, flows, views, or proofs is `SAFE`. Mutating existing ledger codes, market currencies, account keys/codes/flags, or transfer legs/codes is `BREAKING` and blocked by `/v1/admin/configs/activate` (`409 Conflict`).

## HTTP API Reference

### Multi-Tenant Business Command API (`pkg/tenant`)
Every `flow` declared in a tenant's CUE pack is automatically exposed as a typed REST command endpoint, cryptographically isolated per tenant (`"tenant:" + tenantID` namespace in TigerBeetle IDs + tenant-scoped Postgres rows):
- `GET  /v1/tenants` — list all registered tenants and spec summaries
- `POST /v1/admin/tenants/{tenant}` — onboard a new tenant live from CUE source (zero restart)
- `GET  /v1/tenants/{tenant}/commands` — auto-generated Command Catalog (JSON Schema 2020-12, live `in_table` enums, and golden examples from `scenarios.cue`)
- `GET  /v1/tenants/{tenant}/openapi.json` — live OpenAPI 3.1.0 specification for all tenant commands and queries
- `POST /v1/tenants/{tenant}/commands/{command}` — execute a business command (accepts either `{event_id, payload}` envelope or flat command JSON with `X-Event-Id` header)
- `GET  /v1/tenants/{tenant}/accounts/{account}?<params>` — derive tenant-scoped TB ID, fetch balance, evaluate all CEL `views`
- `POST /v1/tenants/{tenant}/reconcile` — run P1 external comparison + scoped proofs (`422` if blocking proof fails)
- `POST /v1/tenants/{tenant}/reconcile/exceptions/{id}/resolve` — resolve exception (`CORRECTED` emits forward correcting command)
- `GET  /v1/tenants/{tenant}/outbox?limit=100` — list unpublished tenant `tb_cdc_outbox` entries
- `GET  /v1/tenants/{tenant}/spec` — full active `#LedgerSpec` JSON for tenant
- `GET/POST /v1/tenants/{tenant}/admin/configs/{active,versions,validate,simulate,draft,activate}` — tenant-scoped Option B hot-swapping

*(Single-tenant `/v1/events/{flow}`, `/v1/accounts/{account}`, `/v1/reconcile`, `/v1/outbox`, `/v1/spec`, and `/v1/admin/configs/*` remain available as default-tenant aliases.)*

### Runtime Configurator UI (`pkg/admin` — Option B)
- `GET  /admin` — embedded Multi-Tenant Configurator UI (Tenant Switcher, Commands & Live API Playground, OpenAPI 3.1 link, Domain Tables, Ledgers & Accounts, Flows, Proofs, CUE Editor/Simulator, Version History, and Onboard New Tenant modal)
