# Companion LinkedIn Feed Post (To Share the Primer Article)

> Copy-paste this into your LinkedIn feed with a link to the published LinkedIn Article (and attach `images/01a-tb-account-transfer-anatomy.jpg` or a 5-slide PDF carousel of `images/01a`–`04` for maximum reach).

---

Everyone talks about TigerBeetle being fast (1M+ TPS in Zig).

Almost nobody talks about why it's actually a game-changer for marketplaces, wallets, and fintechs:

**It speaks double-entry accounting natively inside the storage engine.**

No Redis locks to prevent hotel overbooking.
No `SELECT ... FOR UPDATE` deadlocks on hot revenue accounts.
No midnight `SUM()` scans to figure out why your DB disagrees with your payment gateway.

Just 4 functional primitives baked right into the database:
1. Strict `ledger` isolation (track hotel rooms, GBP, EUR, USD, and INR safely in one cluster)
2. Native balance caps (`debits_must_not_exceed_credits` blocks overbooking, wallet overdrafts, and over-payouts with 1 bit flag)
3. Two-phase `pending` / `post_pending` / `void_pending` transfers (15-min checkout holds & partial capture out of the box)
4. Cross-ledger `linked` chains (commit a 6-leg UK-to-Paris cross-currency booking atomically in 1 fsync — or roll back all 6)

I just published a 3-minute visual guide walking through these 4 primitives (and how TigerBeetle OLTP pairs with PostgreSQL OLGP) as the kickoff to our open-source **Recon Engine** series.

Read the visual primer here: https://www.linkedin.com/pulse/tigerbeetle-balancing-act-kalyan-vennelakanti-gyoxf/
Open-source repo (Apache 2.0): https://github.com/kbynd/recon-engine

What's the nastiest race condition or reconciliation drift bug you've had to debug in production?

#DistributedSystems #FinTech #TigerBeetle #SystemDesign #Golang #DoubleEntry #OpenSource
