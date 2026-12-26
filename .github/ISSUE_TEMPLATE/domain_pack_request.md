name: New CUE Domain Pack Proposal
about: Propose or contribute a declarative CUE ledger pack for a new business vertical
title: "[domain-pack]: "
labels: ["enhancement", "domain-pack"]
---

### Domain / Vertical
(e.g., Fintech Escrow, SaaS Usage Billing, Freight/Logistics, Multi-Vendor E-Commerce)

### Ledgers & Currencies
List the integer ledgers needed (e.g., `USD`, `EUR`, `credits`, `inventory`).

### Core Accounts & Invariants
- Which accounts require `debits_must_not_exceed_credits` or `credits_must_not_exceed_debits`?
- Which clearing/transit accounts must net to `0` under blocking proofs?

### Key Flows & Negative Guard Scenarios
List the core business commands and at least 2 failure cases (overdraft, overbooking, over-refund, over-settlement) that TigerBeetle must block atomically.
