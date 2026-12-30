![Before You Build a Ledger — TigerBeetle Functional Primitives](images/00-primer-cover.jpg)

# Before You Build a Ledger: A Visual Guide to TigerBeetle's Functional Primitives

*Published on LinkedIn as [TigerBeetle: The Balancing Act](https://www.linkedin.com/pulse/tigerbeetle-balancing-act-kalyan-vennelakanti-gyoxf/) · Everyone talks about TigerBeetle's speed (1M+ TPS in Zig). Almost nobody talks about its real superpower: it speaks double-entry accounting natively.*

---

If you have ever built a marketplace, wallet, payment platform, or OTA, you know how the story goes.

You start with a `bookings` table and a `payments` table in PostgreSQL. Six months later, you are fighting overbooking race conditions with Redis locks, debugging `SELECT ... FOR UPDATE` deadlocks on hot accounts, and running midnight `SUM()` queries to figure out why your database disagrees with your payment gateway by \$1,420.

When we started building **[Recon Engine](https://github.com/kbynd/recon-engine)** — an open-source, declarative double-entry ledger & reconciliation engine — we chose **TigerBeetle** as our accounting core. Not just because it is fast, but because **TigerBeetle enforces core financial and inventory invariants directly inside the storage engine.**

Before we dive into our architecture, CUE/CEL rules, and production benchmarks in this series, here is a 3-minute visual guide to the **five functional primitives** that make TigerBeetle unlike any database you have used before.

---

## 1. Anatomy of TigerBeetle's Two Primitives (`Account` & `Transfer`)

![Anatomy of TigerBeetle's Two Primitives With Real Values](images/01a-tb-account-transfer-anatomy.jpg)

TigerBeetle has no SQL tables, no strings, and no floating-point numbers. Everything in the entire database lives in just two fixed 128-byte binary structs — **`Account`** and **`Transfer`** — designed around four functional ideas:

- **O(1) running counters instead of `SUM()` queries:** Every `Account` maintains live `credits_posted`, `debits_posted`, `credits_pending`, and `debits_pending` counters updated atomically on every transfer. Reading Thomas Cook's available balance (`£3,556.00`) is a constant-time lookup whether 5 or 50 million transfers exist.
- **Integer minor units only:** Amounts are stored as exact integers (`24400` = £244.00, `2` = 2 rooms). Floating-point rounding drift is impossible by construction.
- **Deterministic idempotency & OLGP lineage:** Hashing `(tenant_id, event_id, leg)` with BLAKE3 produces a deterministic `transfer.id` so network retries safely hit `TransferExists`, while `user_data_128 = event_id` links every numeric transfer straight back to its full JSON booking record in PostgreSQL.
- **Append-only immutability:** You can never `UPDATE` or `DELETE` a committed transfer. Every mistake is fixed with a forward compensating transfer — giving auditors an unbroken trail out of the box.

---

## 2. Strict Ledger Isolation (Inventory & Multi-Currency in One Cluster)

![Strict Ledger Isolation: One Cluster for Inventory & Multi-Currency Money](images/01b-tb-ledger-isolation.jpg)

Every `Account` and every `Transfer` carries a numeric **`ledger`** ID — and TigerBeetle strictly enforces that a transfer's debit account, credit account, and transfer share the exact same `ledger`.

- **Engine-enforced currency walls:** Assign ISO-4217 codes (`826` = GBP, `978` = EUR, `840` = USD, `700` = INR). The storage engine physically rejects an accidental direct `GBP → EUR` transfer — cross-currency flows *must* pass through explicit FX transit accounts.
- **Inventory is just another ledger:** Nothing says a ledger has to be money. `Ledger 1000` tracks integer hotel rooms (`SupplierInventory → AgentBookings`) alongside multi-currency money using the exact same double-entry conservation rules.

---

## 3. Two-Phase Holds & Native Balance Caps (Zero Distributed Locks)

![Two-Phase Pending Transfers & Balance Caps in TigerBeetle](images/02-tb-two-phase-pending.jpg)

In a traditional relational database, preventing two buyers from grabbing the last hotel room — or stopping a customer from overspending their wallet — means distributed locks, Redis semaphores, or fragile `SERIALIZABLE` retry loops.

In TigerBeetle, you flip **one bit flag** on the account:

- **`debits_must_not_exceed_credits`** enforces `debits_posted + debits_pending <= credits_posted` at every instant. One flag natively gives you **zero overbooking** (`SupplierInventory`), **prepaid wallet / credit limits** (`AgentWallet`), **over-settlement protection** (`SupplierPayable`), and **double-cancel blocking** (`AgentSupplierBookings`).
- **`credits_must_not_exceed_debits`** enforces the mirror rule: **over-refund protection** (`CustomerCollected` — impossible to refund more than the customer paid, even across multiple partial refunds).

Pair that with native **two-phase pending transfers**, and checkout holds become effortless:

- **Hold (`pending`):** Locks rooms or funds inside `debits_pending`, immediately reducing `available` so competing buyers are rejected atomically with `TransferExceedsCredits`.
- **Full confirm (`post_pending` with `AMOUNT_MAX`):** Moves the full reservation from pending to posted. *(Subtle real-world gotcha: passing `0` posts zero rooms — we'll share how we caught that in Article 3!)*
- **Partial confirm (`post_pending` with `amount < pending`):** Posts just what was captured (e.g., 1 of 2 held rooms) and **auto-releases the remainder** in the same operation.
- **Timeout / Abandonment (`void_pending`):** Releases the entire hold cleanly. Double-posting or double-voiding is rejected natively by the engine.

---

## 4. Atomic Cross-Ledger `Linked` Chains

![Atomic Cross-Ledger Linked Chain](images/03-tb-linked-cross-ledger.jpg)

Real marketplace transactions rarely move value between just two accounts.

Consider a UK travel agent paying **£244** from their `GBP` prepaid wallet for a Paris hotel contracted in **€200** `EUR`. Six things must happen at once: debit the agent wallet, route through a zero-netting gateway mirror, bridge `GBP → EUR` FX transit, credit the hotel's EUR payable, accrue agent commission, book platform revenue, and record 20% UK VAT.

In TigerBeetle, setting **`flags.linked = true`** on legs 1 through 5 binds all 6 transfers into **one atomic all-or-nothing commit — even across different ledgers (`GBP`, `EUR`, and `Rooms`)!**

- **All 6 legs valid:** Committed together in a single fsync, with `GatewayMirror` netting to **£0.00**.
- **Any single leg fails** (e.g., the agent's wallet is £1 short, or Night 3 of a multi-night stay is sold out): **all 6 legs roll back together.** No half-paid bookings, no orphaned supplier payables, and no midnight reconciliation panic.

---

## 5. OLTP + OLGP: Why TigerBeetle Pairs With PostgreSQL

![OLTP + OLGP: Why TigerBeetle Pairs With PostgreSQL](images/04-oltp-vs-olgp-split.jpg)

What TigerBeetle intentionally leaves *out* is just as important as what it puts *in*.

TigerBeetle does not store customer names, hotel contracts, JSON payloads, or 15-minute cron timers — and it is not meant to replace PostgreSQL or MySQL. TigerBeetle calls general-purpose relational databases **OLGP (Online General Purpose)** databases, and is built to sit right beside them:

- **TigerBeetle (OLTP Data Plane)** owns the hot, strictly serializable numeric ledger — running balances, hard balance caps, two-phase holds, and linked chains.
- **PostgreSQL (OLGP Control Plane)** owns strings, immutable JSON event logs (`ledger_events`), account name mappings (`tb_account_map`), durable TTL timers (`scheduled_actions`), and CDC outbox streaming.

Two simple patterns glue them together cleanly:

- **Deterministic BLAKE3 IDs:** Instead of random UUIDs, deriving `uint128` IDs from `(tenant_id, event_id, leg)` makes network retries 100% idempotent natively via `TransferExists`.
- **Zero-join lineage (`user_data_128 = event_id`):** Every TigerBeetle transfer carries its originating business `event_id`, pointing straight back to the full JSON event and SQL metadata in PostgreSQL.

---

## What Comes Next in This Series

Understanding these five primitives is the foundation for everything we built in **[Recon Engine](https://github.com/kbynd/recon-engine)** (Apache 2.0) — where domain teams declare accounts, flows, FX chains, and blocking proofs in **CUE + CEL** instead of writing custom Go ledger code.

In the next article — **"The Balance IS the Answer"** — we'll show how this architecture powers a live multi-agent, multi-supplier B2B travel marketplace, including real benchmarks, the subtle bugs we caught against real TigerBeetle, and a live 3-node `kill -9` failover drill.

*If you've built a ledger or marketplace reconciliation system on PostgreSQL, MySQL, or TigerBeetle — what was the nastiest race condition or accounting bug you ran into in production? Drop it in the comments!*
