# Companion Launch Posts — Article 0 (*The Balance IS the Answer* + `v0.1.0` Release)

---

## LinkedIn Feed Post

> Paste this into your LinkedIn feed with a link to your published Article 0 (attach `images/00-flagship-architecture.jpg` or a 3-slide carousel of `00-flagship-architecture.jpg`, `00-flagship-cue-pipeline.jpg`, and `../images/globalbed-marketplace-ui.jpg` for strong visual engagement).

Six months into almost every marketplace or fintech, finance asks a simple question:

*"How much do we owe Supplier X today — and why does our bookings table disagree with our payment gateway by \$1,420?"*

And engineering responds with a 40-line `SELECT SUM(...)` query, Redis locks to stop overbooking, and a nightly reconciliation cron job.

We wanted to kill that entire class of bugs with one design rule:

**The balance IS the answer.** No aggregation queries. No table scans. No SQL joins.

Today we're open-sourcing **Recon Engine v0.1.0** (Apache 2.0): a 100% domain-agnostic, multi-tenant double-entry ledger & reconciliation engine powered by **TigerBeetle (OLTP)**, **PostgreSQL (OLGP)**, **CUE**, and **CEL**.

What's inside `v0.1.0`:
- **Zero Go code for new accounting rules:** Declare ledgers, accounts, atomic linked flows, and blocking proofs in CUE + money-safe CEL → get a multi-tenant REST API, OpenAPI `3.0.3` spec (`oapi-codegen` / `openapi-typescript`), `/admin` UI, and CI breaking-diff gate automatically.
- **GlobalBed Exchange flagship demo:** A live multi-agent × multi-supplier B2B travel marketplace with 4 currencies (`INR`, `EUR`, `USD`, `GBP`), atomic 5-leg FX chains, post-settlement clawbacks, and zero-overbooking caps running on real TigerBeetle.
- **Production-tested under load & chaos:** 1-stage micro-batching (`~1,127 cmds/s` local TB), `49–65ms` selective reconciliation (`42–50 MiB` flat heap), AWS 6-node NVMe Terraform stack, and a live 3-node `kill -9` + cold DR replay drill proving byte-for-byte parity.

Read the full architecture breakdown: [LINK TO ARTICLE 0]
Open-source repo (`v0.1.0`, Apache 2.0): https://github.com/kbynd/recon-engine
Missed the precursor visual guide to TigerBeetle's accounting primitives? Start here: https://www.linkedin.com/pulse/tigerbeetle-balancing-act-kalyan-vennelakanti-gyoxf/

What domain would you model first in declarative CUE — fintech escrow, SaaS usage credits, or marketplace payouts?

#OpenSource #TigerBeetle #FinTech #DistributedSystems #Golang #SystemDesign #DoubleEntry #Architecture

---

## Show HN Launch Blurb (Optional — `news.ycombinator.com`)

**Title:** `Show HN: Recon Engine – Declarative multi-tenant ledger on TigerBeetle, Postgres, CUE`
**URL:** `https://github.com/kbynd/recon-engine`

**First Comment:**
> Hi HN! We built and open-sourced Recon Engine (Apache 2.0) around a simple rule: *every business answer should come from O(1) TigerBeetle account balances, not `SUM()` queries across relational tables.*
>
> Instead of hardcoding business flows in Go, you define ledgers, accounts, atomic linked transfer chains, money-safe CEL rules (floats banned), and blocking reconciliation proofs in CUE. The domain-agnostic Go core compiles that pack into a multi-tenant API, OpenAPI 3.0.3 spec, 1-stage TB micro-batcher, durable Postgres TTL hold scheduler (`FOR UPDATE SKIP LOCKED`), Window A/B dual-store crash sweeper, and `/admin` UI.
>
> You can try the 1-file starter wallet pack (`configs/starter/`) in 5 minutes, launch the multi-currency B2B Travel Marketplace demo (`USE_REAL_TB=1 ./scripts/start_marketplace_demo.sh`), or run our 3-node TB `kill -9` + cold DR replay drill (`./scripts/ha_dr_chaos_test.sh`).
>
> A few real-TB surprises we hit along the way (1-stage vs 2-stage batcher throughput, `AMOUNT_MAX` on `PostPendingTransfer`, and cutting `POST /reconcile` from 4.4s to 49ms) are written up in `docs/articles/`. Would love your feedback on the architecture and edge cases!
