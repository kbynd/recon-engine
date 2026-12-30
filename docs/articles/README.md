# Technical Article Series — Recon Engine & TigerBeetle

A 7-part engineering series (1 functional primer + 1 flagship overview + 5 deep dives) documenting how we built, benchmarked, chaos-tested, and open-sourced a declarative multi-tenant double-entry ledger & reconciliation engine on **TigerBeetle + PostgreSQL + CUE + CEL**.

| # | Title | Status | Target Audience |
|---|---|---|---|
| **Primer** | [Before You Build a Ledger: A Functional Guide to TigerBeetle's Accounting Primitives](00-primer-tigerbeetle-functional-features.md) ([Read on LinkedIn](https://www.linkedin.com/pulse/tigerbeetle-balancing-act-kalyan-vennelakanti-gyoxf/)) | **Published** | Precursor / newcomers to TigerBeetle's accounting model |
| **0** | [The Balance IS the Answer: Building a Declarative, Multi-Tenant Ledger & Reconciliation Engine on TigerBeetle](00-the-balance-is-the-answer.md) | **Ready** | Flagship launch post (Substack / LinkedIn / Show HN) |
| **1** | [Zero Go Code for New Accounting Rules: Compiling CUE + CEL into Atomic TigerBeetle Plans](01-declarative-accounting-cue-cel.md) | **Ready** | Go / CUE / Architecture (`r/golang`, Dev.to) |
| **2** | [Modeling a Multi-Agent, Multi-Supplier Travel Marketplace in Double-Entry (FX, Clawbacks, and 3 Bugs Our QA Suite Caught)](02-multi-agent-travel-marketplace-and-3-bugs.md) | **Ready** | FinTech & Marketplace engineers |
| **3** | [Why Our Clever 2-Stage TigerBeetle Micro-Batcher Was 2× Slower (and Two Other Real-TB Surprises)](03-tigerbeetle-microbatcher-and-amount-max.md) | **Ready** | Performance & Systems (HN, Lobste.rs) |
| **4** | [Making TigerBeetle + PostgreSQL Crash-Safe Together: Window A/B Recovery, Leases, and Multi-Pod Sync](04-dual-store-crash-recovery-and-multi-pod-ha.md) | **Ready** | Distributed Systems engineers |
| **5** | [Running 6-Node TigerBeetle on AWS: Kill-9 Quorum Drills, Quiesced Backups, and Deterministic DR Replay](05-aws-ha-kill-9-chaos-and-dr-replay.md) | **Ready** | SRE / AWS / Platform engineers |
