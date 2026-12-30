# Recon Engine — Declarative, Multi-Tenant Double-Entry Ledger & Reconciliation Engine

[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![Go Version](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go)](src/go.mod)
[![TigerBeetle](https://img.shields.io/badge/TigerBeetle-0.16.78-f59e0b)](https://tigerbeetle.com)

> **Core Principle:** Every business answer is derivable from TigerBeetle account balances alone — no aggregation query, no table scan, no SQL join. **The balance IS the answer.**

**Recon Engine** is an open-source, **100% domain-agnostic double-entry ledger & reconciliation platform** powered by **TigerBeetle (OLTP)**, **PostgreSQL (OLGP control plane)**, **CUE** (declarative schemas), and **CEL** (money-safe integer rules).

Define your ledgers, accounts, atomic transfer flows, blocking reconciliation proofs, and golden test scenarios declaratively in CUE — and `recon-engine` compiles them into a cryptographically isolated multi-tenant REST API, OpenAPI `3.0.3` / `3.1.0` spec (ready for `oapi-codegen` and `openapi-typescript`), durable TTL hold scheduler, CDC outbox relay, and live `/admin` Configurator UI with **zero Go code changes**.

---

## Architecture (OLTP + OLGP Split)

```mermaid
flowchart LR
    CUE["Declarative CUE + CEL Pack\n(configs/starter, b2b_travel, travel)"]
    CLI["recon-ctl CLI\nvalidate • test • diff • openapi\nonboard • upgrade • migrate • dr-replay"]
    subgraph Engine["recon-engine (Domain-Agnostic Go Core)"]
        API["Multi-Tenant Command API\nPOST /v1/tenants/{t}/commands/{flow}\nGET /accounts/{acct} • /openapi.json"]
        BATCH["1-Stage Unified TB MicroBatcher"]
        REC["Reconciliation & Proof Runner\n(P1 External • P2/P4/P5 Blocking Proofs • T7)"]
        OPS["Scheduler (I5) • PendingSweeper • StoreSync • /admin UI"]
    end
    TB[("TigerBeetle VSR Cluster (OLTP)\nBalances • Overdraft/Overbook Caps\n2-Phase Pending Holds • Linked FX Chains")]
    PG[("PostgreSQL (OLGP Control Plane)\nledger_events • tb_account_map • schedules\noutbox • config_versions • audit_log")]
    NATS["NATS JetStream\nInbound Events & Outbound CDC"]

    CUE --> CLI
    CUE --> Engine
    API --> BATCH --> TB
    Engine --> PG
    Engine <--> NATS
    REC --> TB
    REC --> PG
```

---

## 5-Minute Quickstart (`configs/starter/`)

Start with the single-file, zero-jargon **"Hello Ledger"** (`USD`, 6 accounts, 4 commands: `FundWallet`, `PayOrder`, `RefundOrder`, `SettleMerchant`):

```bash
# 1. Validate CUE schema, static graph, CEL types, and run golden scenarios offline
cd src
go run ./cmd/recon-ctl validate ../configs/starter
go run ./cmd/recon-ctl test     ../configs/starter

# 2. Boot recon-engine (simulator mode — instant start; or pass --tb-data=/tmp/tb-starter for real TigerBeetle)
go run ./cmd/recon-engine --tenant=starter:../configs/starter --sim --listen=127.0.0.1:8080
```

*(On macOS x86\_64, pass `-ldflags="-extldflags=-Wl,-ld_classic"` when building/running `cmd/recon-engine` due to `tigerbeetle-go` CGO archive alignment.)*

```bash
# 3. Fund Alice's wallet ($100.00) and pay a $60.00 order ($54 merchant + $6 fee)
curl -s -X POST http://127.0.0.1:8080/v1/tenants/starter/commands/FundWallet \
  -H 'Content-Type: application/json' \
  -d '{"event_id":1,"payload":{"customer_id":"alice","amount":10000,"funding_ref":"ACH-1"}}' | jq

curl -s -X POST http://127.0.0.1:8080/v1/tenants/starter/commands/PayOrder \
  -H 'Content-Type: application/json' \
  -d '{"event_id":2,"payload":{"order_id":"ORD-1","customer_id":"alice","merchant_id":"acme","gross_amount":6000,"merchant_amount":5400,"fee_amount":600}}' | jq

# 4. Attempt to overspend ($50 when $40 remains) -> TigerBeetle rejects with TransferExceedsCredits!
curl -s -X POST http://127.0.0.1:8080/v1/tenants/starter/commands/PayOrder \
  -H 'Content-Type: application/json' \
  -d '{"event_id":3,"payload":{"order_id":"ORD-OVER","customer_id":"alice","merchant_id":"acme","gross_amount":5000,"merchant_amount":4500,"fee_amount":500}}' | jq

# 5. Query Alice's live balance directly from TigerBeetle (O(1), zero SQL joins)
curl -s "http://127.0.0.1:8080/v1/tenants/starter/accounts/CustomerWallet?customer_id=alice" | jq
```

Open the embedded **Configurator UI & Command Playground** at **http://127.0.0.1:8080/admin** or inspect the live OpenAPI `3.0.3` spec at **http://127.0.0.1:8080/v1/tenants/starter/openapi.json?version=3.0**.

![Recon Engine /admin Configurator UI](docs/images/recon-engine-admin-ui.jpg)

---

## Flagship Showcase: Interactive B2B Travel Marketplace

See a real-life **Multi-Agent × Multi-Supplier Travel Exchange** (*GlobalBed Exchange*) powered purely by [`configs/b2b_travel/`](configs/b2b_travel/) and [`examples/travel-marketplace/`](examples/travel-marketplace/) — 4 hotel suppliers (`INR`, `EUR`, `USD`, `GBP`), 4 global travel agents, zero-join Agent × Supplier room matrix, prepaid wallet credit limits, 5-leg cross-currency FX chains, post-settlement clawbacks, P1 extranet drift → T7 correction, and a concurrent live traffic simulator:

```bash
# Simulator mode (instant):
./scripts/start_marketplace_demo.sh

# Or against REAL embedded TigerBeetle:
USE_REAL_TB=1 ./scripts/start_marketplace_demo.sh
```

Open **http://127.0.0.1:8095** (Marketplace UI) and **http://127.0.0.1:8080/admin** (Core Engine Console).

![GlobalBed Exchange — Multi-Agent × Multi-Supplier B2B Travel Marketplace](docs/images/globalbed-marketplace-ui.jpg)

---

## 3-Tier CUE Domain Pack Progression

| Pack | Scale | What It Demonstrates |
|---|---|---|
| **[`configs/starter/`](configs/starter/README.md)** | 1 ledger, 6 accounts, 4 flows, 2 scenarios | 5-minute zero-jargon "Hello Ledger" self-test & clean skeleton for new domains |
| **[`configs/b2b_travel/`](configs/b2b_travel/)** | 5 ledgers, 27 accounts, 19 flows, 6 scenarios | Multi-agent × multi-supplier B2B exchange, prepaid wallets, commission & supplier clawbacks, cross-currency FX, opening-balance cutover migrations |
| **[`configs/travel/`](configs/travel/)** | 5 ledgers, 25 accounts, 21 flows, 25 scenarios | Full enterprise OTA reference (multi-night atomic holds, GST slabs, chargebacks, goodwill subsidies, contract close rollups, reverse FX slippage) |

---

## Key Capabilities

- **Declarative CUE + Money-Safe CEL:** Static schema unification, unique code/ledger verification, floats banned, deterministic integer basis-point math, and `recon-ctl diff` blocking `BREAKING` TigerBeetle schema changes in CI.
- **Hard Invariants (I1–I8) & Proofs (P1–P5):** Deterministic BLAKE3 IDs (no `uuid.New()`), `tb_account_map` indexing (I1), `UserData.Hi == event_id` lineage (I2), CEL equation pre-checks (I4), durable `FOR UPDATE SKIP LOCKED` 15m TTL schedules (I5), immutable `COMMITTED` ledger events with forward T7 corrections (I6), `SettlementClearing == 0` post-checks (I7), and blocking reconciliation proofs preventing `COMPLETED` status on drift (I8).
- **Dual-Store Crash Recovery & Multi-Pod HA:** `PendingSweeper` auto-heals Window A/B crashes between TigerBeetle and PostgreSQL via `LookupTransfers` + pinned `event_timestamp`; `Registry.SyncFromStore` + on-demand `resolveTenant` sync propagates live tenant onboarding and hot-swaps across all pods with zero restart.
- **Performance (Verified on Real TigerBeetle + PostgreSQL):**
  - 1-stage unified `MicroBatcher` (`~1,127 cmds/s` on single local TB node; scales cleanly with 3/6-node NVMe clusters).
  - Selective `ProofAccounts` & `PostCheckAccounts` reconciliation: **`49–65ms`** idle (`~220ms` under soak load) with steady **`42–50 MiB`** Go heap.

![Grafana Soak Dashboard — Command vs. Selective Reconcile Latency, Micro-Batcher & Heap](docs/images/grafana-soak-dashboard.jpg)
- **Production Rollout, HA & DR Tooling:**
  - `recon-ctl onboard`, `recon-ctl upgrade`, `recon-ctl migrate` (staged idempotent cutover + P1/P2/P4/P5 gate), `recon-ctl dr-replay` (cold DR rebuild from Postgres `ledger_events`), and `recon-ctl openapi`.
  - Ready-to-deploy **[AWS HA Terraform stack](deploy/aws/terraform/README.md)** (3-AZ VPC, 6-node `i4i.large` NVMe TigerBeetle VSR, RDS PostgreSQL Multi-AZ, ECS Fargate `recon-engine`) and **[Kubernetes manifests + 6-node overlay & quiesced backup CronJob](deploy/k8s/overlays/prod-6node/kustomization.yaml)**.
  - Verified live via [`scripts/ha_dr_chaos_test.sh`](scripts/ha_dr_chaos_test.sh) (3-node TB `kill -9` quorum survival + cold DR replay byte-for-byte parity) and [`scripts/qa_marketplace_real_tb.py`](scripts/qa_marketplace_real_tb.py) (21-check real-TB adversarial QA).

---

## Repository Structure

```text
├── configs/
│   ├── starter/                # 5-minute "Hello Ledger" CUE pack
│   ├── b2b_travel/             # Multi-agent × multi-supplier B2B marketplace CUE pack
│   └── travel/                 # Full enterprise travel OTA reference CUE pack (v2.2.0)
├── src/                        # 100% domain-agnostic Core Ledger Engine (Go)
│   ├── cmd/recon-ctl/          # CLI: validate, inspect, test, diff, openapi, migrate, onboard, upgrade, dr-replay
│   ├── cmd/recon-engine/       # Multi-tenant runtime server, /admin UI, Prometheus /metrics, NATS worker/relay
│   ├── cmd/recon-load/         # Concurrent load & soak test harness
│   └── pkg/                    # ids, spec, rules, flows, engine, corestore, executor, tbbackend, recon, tenant, admin, auth, metrics
├── examples/travel-marketplace/# Interactive GlobalBed Exchange B2B web app + traffic simulator
├── adapters/travel/            # Standalone domain adapter (vendors, contracts, rate plans)
├── deploy/
│   ├── aws/terraform/          # Turnkey AWS HA stack (6-node/3-node NVMe TB + RDS Multi-AZ + ECS Fargate)
│   ├── k8s/                    # Kubernetes manifests + 6-node VSR overlay + quiesced snapshot CronJob
│   └── docker-compose.beta.yml # Local full-stack Beta Compose (Postgres + NATS + TB + Engine + Grafana)
├── grafana/                    # Provisioned Grafana dashboard (16 panels) & Prometheus alert rules
├── docs/                       # Production rollout blueprint, tenant rollout guide, beta runbook, articles
├── specs/                      # Engine, ID derivation, event model, and original requirements specs
└── scripts/                    # Marketplace launcher, beta smoke (13 gates), real-TB QA (21 checks), 3-node HA chaos drill
```

---

## Documentation & Articles

- [Production Rollout Architecture & DR Blueprint](docs/production-rollout-blueprint.md)
- [Tenant Rollout & Opening-Balance Migration Guide](docs/tenant-rollout.md)
- [Beta Operations Runbook](docs/beta-runbook.md)
- [Core Engine Specification](specs/engine.md)
- [Technical Article Series](docs/articles/) — start with the published LinkedIn primer: [TigerBeetle: The Balancing Act](https://www.linkedin.com/pulse/tigerbeetle-balancing-act-kalyan-vennelakanti-gyoxf/)

---

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
