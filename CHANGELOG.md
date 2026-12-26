# Changelog

All notable changes to this project will be documented in this file.

## [0.1.0] - 2026-12-26

Initial open-source release under the Apache License 2.0.

### Added
- **Core Ledger Engine (`src/`):**
  - Declarative CUE `#LedgerSpec` loader, static graph verifier, and `SAFE`/`BREAKING` compatibility diff engine (`pkg/spec`).
  - Money-safe integer CEL rule compiler & evaluator with reference lookup tables (`pkg/rules`).
  - Deterministic BLAKE3 account & transfer ID derivation (`pkg/ids`) and TigerBeetle Plan Builder with `AMOUNT_MAX` full `post_pending` semantics (`pkg/flows`).
  - 1-stage unified TigerBeetle `MicroBatcher` and dual-store crash recovery (`PendingSweeper`, `LookupTransfers`, `event_timestamp` pinning) (`pkg/executor`).
  - Multi-tenant HTTP Command API, OpenAPI `3.0.3` & `3.1.0` generator (for `oapi-codegen` / `openapi-typescript`), SHA-256 per-tenant API keys, fail-closed auth guard, immutable `admin_audit_log`, and multi-pod `Registry.SyncFromStore` convergence (`pkg/tenant`, `pkg/auth`).
  - Selective `ProofAccounts` reconciliation runner (P1 external comparison, P2/P4/P5 blocking proofs, Invariant I8, T7 resolution) (`pkg/recon`).
  - Embedded multi-tenant `/admin` Configurator UI with CUE editor, Command Playground, SDK quickstart, T7 Exceptions workbench, Durable TTL Schedules, API Keys, and Audit Trail (`pkg/admin`).
  - Prometheus `/metrics`, structured JSON request logging, Grafana dashboard & alert rules (`pkg/metrics`, `grafana/`).
  - NATS JetStream multi-tenant consumer and `nats.MsgId`-deduplicated CDC `OutboxRelay` (`pkg/coreworker`).
- **`recon-ctl` CLI:** `validate`, `inspect`, `test`, `diff`, `openapi`, `migrate`, `onboard`, `upgrade`, and `dr-replay`.
- **Declarative CUE Domain Packs (`configs/`):**
  - `configs/starter/` — 5-minute "Hello Ledger" USD wallet & merchant pack.
  - `configs/b2b_travel/` — Multi-agent × multi-supplier B2B travel exchange pack (wallets, commissions, clawbacks, cross-currency FX, opening-balance migrations).
  - `configs/travel/` (v2.2.0) — Enterprise OTA reference pack (25/25 scenarios).
- **Flagship Showcase & External Adapter:**
  - `examples/travel-marketplace/` — Interactive *GlobalBed Exchange* web app + live traffic simulator.
  - `adapters/travel/` — Standalone Travel Domain Adapter (vendors, contracts, rate plans).
- **Production Rollout, HA & DR:**
  - `deploy/aws/terraform/` — Multi-AZ AWS HA stack (6-node/3-node `i4i.large` NVMe TigerBeetle VSR, RDS PostgreSQL Multi-AZ, ECS Fargate `recon-engine`).
  - `deploy/k8s/` + `deploy/k8s/overlays/prod-6node/` — Kubernetes manifests + 6-node TB overlay & quiesced-replica CSI VolumeSnapshot CronJob.
  - `scripts/ha_dr_chaos_test.sh`, `scripts/qa_marketplace_real_tb.py`, and `scripts/beta_smoke.sh`.
  - GitHub Actions CI (`ci-and-tenant-packs.yml`) and tag-driven Release workflow (`release.yml`).
