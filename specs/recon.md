# Travel Marketplace Ledger — Requirements Specification

> [!NOTE]
> **Implementation Status:** This requirements specification has been realized via the declarative **Core Ledger Engine** ([specs/engine.md](file:///Users/kalyan/projects/travel_recon/specs/engine.md)) and the executable Travel Marketplace CUE domain pack in [`configs/travel/`](file:///Users/kalyan/projects/travel_recon/configs/travel/flows.cue) (v2.1.0), with two architectural evolutions:
> 1. **Two-account inventory isolation** (`VendorAllotment` code 103 + `VendorInventory` code 100) so cancellations never distort contractual allotment.
> 2. **Legal-market selling currency & cross-currency FX** (`tables.markets` derives `sell_currency` and default tax tier from `legal_market`; cross-currency bookings bridge `sell_currency` and `vendor_currency` atomically via `FXTransitSell`/`FXTransitBuy` + `FXSettled` + `FXGainLoss`, with `PaymentGatewayMirror` clearing to 0 and `CustomerCollected` enforcing `credits_must_not_exceed_debits`).

## Design Philosophy

The value of this system is not data ingestion. It is **provability**.

At any point in time, for any vendor, for any booking window, the ledger
must be able to answer:

- How many rooms did this vendor give us for this date? (allotment)
- How many of those have we confirmed to guests? (booked)
- How many are on hold right now? (pending)
- How many are recoverable available? (available)
- What does this vendor owe us, or we owe them? (payable)
- What is our earned margin for this period? (revenue)
- What is our GST liability? (tax)

Every answer must be derivable from TB account balances alone — no
aggregation query, no scan, no join. The balance IS the answer.

Parsers, APIs, and queues are implementation plumbing. The account
topology and transfer semantics are the system. Get those right and
everything else is substitutable.

---

## Ledger Codes

```go
const (
    LedgerInventory uint32 = 1000 // unit: integer rooms
    LedgerINR       uint32 = 700  // unit: paise (1 INR = 100 paise)
    LedgerUSD       uint32 = 840  // unit: cents  — Phase 3
    LedgerEUR       uint32 = 978  // unit: cents  — Phase 3
)
```

Ledger codes are the namespace boundary in TB. A transfer can only move
value between accounts on the same ledger. This enforces that inventory
movements and financial movements are always separate — they can never
accidentally mix.

---

## Account Taxonomy

This is the complete account map. Every account in the system must appear
here. No account is created outside this taxonomy.

### Account type codes

```go
const (
    // Inventory ledger accounts (LedgerInventory)
    AccountTypeInventoryVendor    uint16 = 100 // per vendor-date-hotel-roomtype
    AccountTypeInventorySource    uint16 = 101 // platform contra for allotment loads
    AccountTypeInventoryTransit   uint16 = 102 // platform contra for bookings

    // Financial ledger accounts (LedgerINR / LedgerUSD)
    AccountTypeCustomerCollected  uint16 = 200 // per booking: gross collected from guest
    AccountTypeVendorPayable      uint16 = 300 // per vendor per currency: amount owed to vendor
    AccountTypePlatformRevenue    uint16 = 400 // platform: earned margin (markup + fees)
    AccountTypeGSTPayable         uint16 = 500 // tax authority: GST liability
    AccountTypeSettlementClearing uint16 = 600 // transit: zeroed after each settlement run
    AccountTypeFXTransit          uint16 = 700 // cross-currency transit — Phase 3
)
```

### Inventory accounts (LedgerInventory = 1000)

#### VendorInventory account

One account per `(VendorID, BusinessDate, HotelCode, RoomTypeCode)`.

```
ID:     DeriveAccountID("inventory", VendorID, BusinessDate, HotelCode, RoomTypeCode)
Ledger: LedgerInventory
Code:   AccountTypeInventoryVendor
Flags:  DebitsMustNotExceedCredits = true  ← hard overbooking cap

credits_posted   = total allotment loaded from vendor contracts
debits_posted    = total rooms confirmed to guests
credits_pending  = rooms being released (cancellations posting)
debits_pending   = rooms on hold (pre-confirmation)

Derived values (computed at read time, never stored):
  Allotment  = credits_posted
  Booked     = debits_posted
  OnHold     = debits_pending
  Available  = credits_posted - debits_posted - debits_pending

Business question this account answers:
  "For vendor V, on date D, at hotel H, room type R:
   what is our inventory position right now?"

Reconciliation target:
  credits_posted vs vendor's reported allotment
  debits_posted  vs vendor's reported confirmed bookings
```

#### InventorySource account (platform contra)

One account per vendor (not per date). The debit side of all allotment loads.

```
ID:     DeriveAccountID("inventory_source", VendorID)
Ledger: LedgerInventory
Code:   AccountTypeInventorySource
Flags:  none

debits_posted = total rooms allotted across all dates for this vendor

Business question:
  "What is the total allotment commitment from vendor V across all dates?"

This account exists to satisfy TB's double-entry requirement for allotment
loads. It has no operational meaning beyond balancing the books.
```

#### InventoryTransit account (platform contra)

One account per platform (single global account).

```
ID:     DeriveAccountID("inventory_transit")
Ledger: LedgerInventory
Code:   AccountTypeInventoryTransit
Flags:  none

credits_posted = total rooms confirmed across all vendors and dates
debits_posted  = total rooms cancelled across all vendors and dates

Business question:
  "What is the platform's total net confirmed inventory position?"

This account exists to satisfy TB's double-entry requirement for bookings.
It is also a useful global sanity check: sum of all VendorInventory.debits_posted
must equal InventoryTransit.credits_posted.
```

### Financial accounts (LedgerINR = 700)

#### CustomerCollected account

One account per booking reference.

```
ID:     DeriveAccountID("customer_collected", BookingRef)
Ledger: LedgerINR (or LedgerUSD for foreign-currency bookings)
Code:   AccountTypeCustomerCollected

credits_posted = gross amount collected from guest (inclusive of all charges)
debits_posted  = amount refunded to guest

Net balance = outstanding liability to guest
            = 0 after full settlement (booking completed, no refund due)
            = positive if partial refund pending

Flags: DebitsMustNotExceedCredits = true  (cannot refund more than collected)

Business question:
  "For booking BK-XXXX, what did we collect and what have we refunded?"

Lifecycle:
  HOLD:    no financial transfer yet (inventory hold only)
  CONFIRM: credit CustomerCollected (full gross amount collected)
  CANCEL:  debit CustomerCollected (refund, partial or full)
```

#### VendorPayable account

One account per `(VendorID, CurrencyLedger)`.

```
ID:     DeriveAccountID("vendor_payable", VendorID, CurrencyCode)
Ledger: LedgerINR (or LedgerUSD for USD-contracted vendors)
Code:   AccountTypeVendorPayable

credits_posted = total cost of confirmed bookings owed to vendor
debits_posted  = total amounts paid to vendor (settlement wires)
                 + total cancelled booking costs returned

Net balance = current outstanding payable to vendor
            = 0 after settlement run
            = always non-negative (cannot owe negative to vendor)

Flags: DebitsMustNotExceedCredits = true  ← cannot over-pay a vendor

Business question:
  "How much do we owe vendor V right now?"

Settlement trigger:
  Net balance at settlement cutoff = wire amount
  Settlement transfer zeros this account
  No aggregation query. The balance IS the invoice.

Reconciliation target:
  credits_posted (period) vs vendor's invoice for same period
```

#### PlatformRevenue account

One account per currency (single global account per ledger).

```
ID:     DeriveAccountID("platform_revenue", CurrencyCode)
Ledger: LedgerINR
Code:   AccountTypePlatformRevenue

credits_posted = total markup + fees earned (gross of GST)
debits_posted  = GST transferred to GSTPayable account
                 + revenue reversed on cancellations

Net balance = earned margin net of GST, net of cancellation reversals

Business question:
  "What is the platform's earned margin to date?"

GL journal entry (period close):
  Dr  PlatformRevenue  (balance)
  Cr  GL Income account
```

#### GSTPayable account

One account per GST rate tier (single account for 18% tier, Phase 1).

```
ID:     DeriveAccountID("gst_payable", "18")
Ledger: LedgerINR
Code:   AccountTypeGSTPayable

credits_posted = GST collected on platform markup
debits_posted  = GST paid to tax authority
                 + GST reversed on cancellations

Net balance = GST liability outstanding to tax authority

Business question:
  "What is our current GST liability?"

GL journal entry (monthly):
  Dr  GSTPayable  (balance)
  Cr  GL GST liability account
```

#### SettlementClearing account

One account per `(VendorID, SettlementPeriodRef)`.

```
ID:     DeriveAccountID("settlement_clearing", VendorID, SettlementPeriodRef)
Ledger: LedgerINR
Code:   AccountTypeSettlementClearing

This is a transit account. After a settlement run completes:
  credits_posted == debits_posted  (net balance = 0)

Non-zero balance after a completed run = incomplete settlement.
This is an auditable invariant checked after every settlement run.

Business question:
  "Did the settlement run for vendor V period P complete cleanly?"
```

---

## Transfer Taxonomy

Every transfer type in the system. No transfer is issued outside this taxonomy.

### Transfer type codes

```go
const (
    // Inventory transfers (LedgerInventory)
    CodeAllotmentLoad      uint16 = 10
    CodeAllotmentRevoke    uint16 = 11
    CodeInventoryHold      uint16 = 20 // pending transfer
    CodeInventoryConfirm   uint16 = 21 // posts the pending hold
    CodeInventoryVoid      uint16 = 22 // voids the pending hold
    CodeInventoryCancel    uint16 = 30
    CodeInventoryCorrection uint16 = 40

    // Financial transfers (LedgerINR / LedgerUSD)
    CodePaymentCollect     uint16 = 110
    CodeVendorCost         uint16 = 120
    CodePlatformMarkup     uint16 = 130
    CodeGSTCapture         uint16 = 140
    CodeRefundGuest        uint16 = 150
    CodeVendorCostReverse  uint16 = 160
    CodeMarkupReverse      uint16 = 170
    CodeGSTReverse         uint16 = 180
    CodeSettlementWire     uint16 = 200
    CodeFinancialCorrection uint16 = 210
)
```

### user_data encoding

TB provides 128 bits of user data per transfer, split as two uint64 fields.

```go
// Hi = primary Postgres row ID (booking_inventory_ledger.id or contract.id)
// Lo = secondary reference (linked transfer ID lo, or 0)
// Every transfer must have Hi != 0. Zero Hi = invalid, reject before submission.
type UserData128 struct {
    Hi uint64
    Lo uint64
}
```

---

## Transfer Definitions

### T1 — AllotmentLoad

```
When:    Vendor contract confirmed, allotment assigned for a date
Effect:  InventorySource.debits_posted  += rooms
         VendorInventory.credits_posted += rooms

Debit:   InventorySource(VendorID)
Credit:  VendorInventory(VendorID, Date, Hotel, RoomType)
Amount:  contract.allotment_rooms
Ledger:  LedgerInventory
Code:    CodeAllotmentLoad
UserData: Hi=contract_id, Lo=0

Audit question answered:
  "When did vendor V give us these rooms, and under which contract?"
```

### T2 — AllotmentRevoke

```
When:    Vendor amends contract, reducing allotment
Effect:  VendorInventory.credits_posted -= rooms

Debit:   VendorInventory(VendorID, Date, Hotel, RoomType)
Credit:  InventorySource(VendorID)
Amount:  rooms_revoked
Ledger:  LedgerInventory
Code:    CodeAllotmentRevoke
UserData: Hi=amendment_id, Lo=original_contract_id_lo

Constraint: rooms_revoked must not exceed (credits_posted - debits_posted)
            Cannot revoke already-booked rooms without cancelling first.
            TB enforces this via DebitsMustNotExceedCredits on VendorInventory.
```

### T3 — InventoryHold (pending)

```
When:    Booking service commits to a vendor after sourcing decision
Effect:  VendorInventory.debits_pending += rooms
         Available immediately reduced — no double-booking possible

Debit:   VendorInventory(VendorID, Date, Hotel, RoomType)
Credit:  InventoryTransit
Amount:  room_count
Ledger:  LedgerInventory
Code:    CodeInventoryHold
Flags:   Pending = true
UserData: Hi=booking_inventory_ledger_id, Lo=0

TTL:     15 minutes. VOID must be scheduled immediately on submission.

Audit question answered:
  "At what time was this room taken off the available pool?"
```

### T4 — InventoryConfirm

```
When:    Payment captured, booking confirmed
Effect:  VendorInventory.debits_pending → debits_posted

pending_id: T3.transfer_id
Flags:      PostPendingTransfer = true
UserData:   Hi=booking_inventory_ledger_id, Lo=T3.transfer_id.Lo

Audit question answered:
  "When was this room definitively booked, and which hold did it post?"
```

### T5 — InventoryVoid

```
When:    Hold TTL expires, or guest abandons before payment
Effect:  VendorInventory.debits_pending -= rooms (restored to available)

pending_id: T3.transfer_id
Flags:      VoidPendingTransfer = true
UserData:   Hi=booking_inventory_ledger_id, Lo=T3.transfer_id.Lo

Audit question answered:
  "When was this held room returned to available, and why?"
```

### T6 — InventoryCancel

```
When:    Confirmed booking cancelled (must follow T4)
Effect:  VendorInventory.debits_posted -= rooms

Debit:   InventoryTransit
Credit:  VendorInventory(VendorID, Date, Hotel, RoomType)
Amount:  room_count
Ledger:  LedgerInventory
Code:    CodeInventoryCancel
UserData: Hi=booking_inventory_ledger_id, Lo=T4.transfer_id.Lo

Audit question answered:
  "When was this confirmed booking cancelled, and which confirmation did it reverse?"
```

### T7 — InventoryCorrection

```
When:    Reconciliation exception confirmed as our error
Effect:  Adjusts VendorInventory balance to match vendor's ground truth

Over-counted bookings (TB.booked > vendor.booked):
    Debit:  InventoryTransit
    Credit: VendorInventory
    Amount: delta
    Code:   CodeInventoryCorrection

Under-counted allotment (TB.allotment < vendor.allotment):
    Debit:  InventorySource
    Credit: VendorInventory
    Amount: delta
    Code:   CodeInventoryCorrection

UserData: Hi=reconciliation_exception_id, Lo=session_id

Invariant: corrections are always additive forward entries.
           Original transfers are never modified or deleted.
           The correction and the original are both visible in transfer history.

Audit question answered:
  "What was corrected, when, and against which reconciliation session?"
```

### T8 — Booking financial set (linked, atomic)

```
When:    T4 (InventoryConfirm) posts. All four legs issued as a linked set.
         All succeed or all fail — no partial commit possible.

Pre-flight check (enforced before submission):
  vendor_cost + markup_amount + gst_amount == gross_collected
  Reject and halt if this does not hold. Do not submit to TB.

Leg A — PaymentCollect:
  Debit:   CustomerCollected(BookingRef)
  Credit:  PaymentGatewayMirror
  Amount:  gross_collected
  Code:    CodePaymentCollect
  Flags:   Linked = true

Leg B — VendorCost:
  Debit:   PaymentGatewayMirror
  Credit:  VendorPayable(VendorID, INR)
  Amount:  vendor_cost
  Code:    CodeVendorCost
  Flags:   Linked = true

Leg C — PlatformMarkup:
  Debit:   PaymentGatewayMirror
  Credit:  PlatformRevenue(INR)
  Amount:  markup_amount
  Code:    CodePlatformMarkup
  Flags:   Linked = true

Leg D — GSTCapture:
  Debit:   PlatformRevenue(INR)
  Credit:  GSTPayable("18")
  Amount:  gst_amount
  Code:    CodeGSTCapture
  Flags:   Linked = false  ← last in chain

UserData on all four legs: Hi=booking_financial_ledger_id, Lo=booking_inventory_ledger_id

Audit question answered:
  "For booking BK-XXXX, how much went to vendor, platform, and tax,
   and when was it captured?"
```

### T9 — Cancellation financial set (linked, atomic)

```
When:    T6 (InventoryCancel) commits. Amounts depend on cancellation policy.

Leg A — RefundGuest:
  Debit:   CustomerCollected(BookingRef)
  Credit:  PaymentGatewayMirror (refund)
  Amount:  refund_amount
  Code:    CodeRefundGuest
  Flags:   Linked = true

Leg B — VendorCostReverse (if vendor refunds us):
  Debit:   VendorPayable(VendorID, INR)
  Credit:  PaymentGatewayMirror
  Amount:  vendor_refund_amount
  Code:    CodeVendorCostReverse
  Flags:   Linked = true

Leg C — MarkupReverse (if markup refunded):
  Debit:   PlatformRevenue(INR)
  Credit:  PaymentGatewayMirror
  Amount:  markup_refund_amount
  Code:    CodeMarkupReverse
  Flags:   Linked = true

Leg D — GSTReverse (if GST refunded):
  Debit:   GSTPayable("18")
  Credit:  PlatformRevenue(INR)
  Amount:  gst_refund_amount
  Code:    CodeGSTReverse
  Flags:   Linked = false

UserData on all: Hi=cancellation_financial_id, Lo=original_booking_financial_ledger_id

Constraint: refund_amount must not cause CustomerCollected.debits > credits
            TB enforces this via DebitsMustNotExceedCredits flag.
```

### T10 — SettlementWire (linked, atomic)

```
When:    Weekly/monthly settlement run for a vendor

Leg A — Payable to Clearing:
  Debit:   VendorPayable(VendorID, INR)
  Credit:  SettlementClearing(VendorID, PeriodRef)
  Amount:  VendorPayable.net_balance at settlement cutoff
  Code:    CodeSettlementWire
  Flags:   Linked = true
  UserData: Hi=settlement_run_id, Lo=period_end_unix_seconds

Leg B — Clearing to Bank:
  Debit:   SettlementClearing(VendorID, PeriodRef)
  Credit:  BankMirror(VendorID)
  Amount:  same
  Code:    CodeSettlementWire
  Flags:   Linked = false

Post-run invariant check:
  VendorPayable.net_balance       must equal 0
  SettlementClearing.net_balance  must equal 0
  Non-zero on either = settlement incomplete, run must not be marked COMPLETED
```

---

## Reconciliation Proofs

Structural invariants the system must satisfy at all times.
These are not queries — they hold by construction from the account topology.

### P1 — Inventory proof (per vendor-date-hotel-roomtype)

```
Match condition:
  TB.credits_posted == Vendor.allotment   AND
  TB.debits_posted  == Vendor.confirmed

Exception condition:
  Any deviation generates a reconciliation_exception row.
  Transfer history via get_account_transfers(account_id) provides
  the complete ordered movement history for dispute resolution.

Resolution path:
  T7 (InventoryCorrection) if TB is wrong
  Exception marked VENDOR_ERROR if transfer history proves vendor's file is wrong
```

### P2 — Double-entry proof (inventory, checked after every session)

```
SUM(VendorInventory.credits_posted  for all accounts) == InventorySource.debits_posted
SUM(VendorInventory.debits_posted   for all accounts) == InventoryTransit.credits_posted
SUM(VendorInventory.debits_pending  for all accounts) == InventoryTransit.credits_pending

Failure means a transfer was issued outside the taxonomy.
This check must block reconciliation session from being marked COMPLETED.
```

### P3 — Financial balance proof (per booking, pre-flight)

```
vendor_cost + markup_amount + gst_amount == gross_collected

Enforced at two points:
  1. booking_financial_ledger CHECK constraint (Postgres, before row insert)
  2. Application pre-flight check (before TB submission)
TB enforces atomicity. Application enforces correctness of amounts.
```

### P4 — Settlement proof (post-run)

```
VendorPayable.net_balance       == 0
SettlementClearing.net_balance  == 0
SettlementClearing.credits_posted == amount in bank wire instruction
```

### P5 — GST proof (period close)

```
GSTPayable.net_balance
== 18% of PlatformRevenue.credits_posted (period)
   - 18% of PlatformRevenue reversals (period)

Derivable from TB alone. Input to GST return filing.
```

---

## Account ID Derivation

```go
// DeriveAccountID returns a stable uint128 for any combination of string keys.
// Keys are joined with "|" separator then BLAKE3-hashed.
func DeriveAccountID(keys ...string) tb.Uint128

// Canonical calls — these exact calls define the account topology:
DeriveAccountID("inventory",         VendorID, BusinessDate, HotelCode, RoomTypeCode)
DeriveAccountID("inventory_source",  VendorID)
DeriveAccountID("inventory_transit")
DeriveAccountID("customer_collected", BookingRef)
DeriveAccountID("vendor_payable",    VendorID, CurrencyCode)
DeriveAccountID("platform_revenue",  CurrencyCode)
DeriveAccountID("gst_payable",       RateTier)   // e.g. "18"
DeriveAccountID("settlement_clearing", VendorID, PeriodRef)
DeriveAccountID("payment_gateway_mirror")
DeriveAccountID("bank_mirror",       VendorID)
```

Every account ID must have a row in `tb_account_map` before any transfer
references it. `key_parts` column stores the exact slice passed to DeriveAccountID.

---

## Transfer ID Derivation

```go
// DeriveTransferID returns a stable uint128 for a business event leg.
// ref must be a Postgres-committed business reference (never a generated UUID).
// legType must be one of the constants below.
// attempt is a Postgres-managed monotonic counter (starts at 1).
func DeriveTransferID(ref, legType string, attempt int) tb.Uint128

const (
    LegAllotmentLoad     = "allotment_load"
    LegAllotmentRevoke   = "allotment_revoke"
    LegInventoryHold     = "inventory_hold"
    LegInventoryConfirm  = "inventory_confirm"
    LegInventoryVoid     = "inventory_void"
    LegInventoryCancel   = "inventory_cancel"
    LegInventoryCorrect  = "inventory_correction"
    LegPaymentCollect    = "payment_collect"
    LegVendorCost        = "vendor_cost"
    LegPlatformMarkup    = "platform_markup"
    LegGSTCapture        = "gst_capture"
    LegRefundGuest       = "refund_guest"
    LegVendorCostReverse = "vendor_cost_reverse"
    LegMarkupReverse     = "markup_reverse"
    LegGSTReverse        = "gst_reverse"
    LegSettlementWire    = "settlement_wire"
    LegFinancialCorrect  = "financial_correction"
)
// uuid.New() is banned in any package that touches TB.
```

---

## Postgres Schema

### tb_account_map

```sql
CREATE TABLE tb_account_map (
    tb_account_id  BYTEA     PRIMARY KEY,   -- 16 bytes big-endian uint128
    account_type   SMALLINT  NOT NULL,
    ledger         INTEGER   NOT NULL,
    key_parts      TEXT[]    NOT NULL,      -- exact args to DeriveAccountID
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
COMMENT ON TABLE tb_account_map IS
  'Every TB account must have a row here before any transfer references it.
   key_parts are the exact strings passed to DeriveAccountID — stored for
   human-readable audit trail and for re-derivation verification.';
```

### booking_inventory_ledger

```sql
CREATE TABLE booking_inventory_ledger (
    id             BIGSERIAL  PRIMARY KEY,
    booking_ref    TEXT       NOT NULL,
    vendor_id      TEXT       NOT NULL,
    hotel_code     TEXT       NOT NULL,
    room_type_code TEXT       NOT NULL,
    business_date  DATE       NOT NULL,
    room_count     INTEGER    NOT NULL DEFAULT 1 CHECK (room_count > 0),
    event_type     TEXT       NOT NULL
                     CHECK (event_type IN
                       ('ALLOTMENT_LOAD','ALLOTMENT_REVOKE',
                        'HOLD','CONFIRM','VOID','CANCEL','CORRECTION')),
    attempt        INTEGER    NOT NULL DEFAULT 1,
    tb_transfer_id BYTEA,
    tb_pending_id  BYTEA,     -- HOLD: the pending transfer ID
                              -- CONFIRM/VOID: copied from HOLD row
    status         TEXT       NOT NULL DEFAULT 'PENDING'
                     CHECK (status IN ('PENDING','COMMITTED','FAILED')),
    failure_reason TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    committed_at   TIMESTAMPTZ,
    UNIQUE (booking_ref, event_type, attempt)
);
CREATE INDEX ON booking_inventory_ledger (booking_ref);
CREATE INDEX ON booking_inventory_ledger (vendor_id, business_date);
CREATE INDEX ON booking_inventory_ledger (status) WHERE status = 'PENDING';
```

### booking_financial_ledger

```sql
CREATE TABLE booking_financial_ledger (
    id               BIGSERIAL  PRIMARY KEY,
    booking_ref      TEXT       NOT NULL,
    inventory_leg_id BIGINT     NOT NULL REFERENCES booking_inventory_ledger(id),
    event_type       TEXT       NOT NULL
                       CHECK (event_type IN ('COLLECT','CANCEL','CORRECTION')),
    attempt          INTEGER    NOT NULL DEFAULT 1,
    gross_collected  BIGINT     NOT NULL,
    vendor_cost      BIGINT     NOT NULL,
    markup_amount    BIGINT     NOT NULL,
    gst_amount       BIGINT     NOT NULL,
    tb_leg_collect   BYTEA,
    tb_leg_cost      BYTEA,
    tb_leg_markup    BYTEA,
    tb_leg_gst       BYTEA,
    status           TEXT       NOT NULL DEFAULT 'PENDING'
                       CHECK (status IN ('PENDING','COMMITTED','FAILED')),
    failure_reason   TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    committed_at     TIMESTAMPTZ,
    UNIQUE (booking_ref, event_type, attempt),
    CONSTRAINT amounts_balance CHECK (
        vendor_cost + markup_amount + gst_amount = gross_collected
    )
);
COMMENT ON CONSTRAINT amounts_balance ON booking_financial_ledger IS
  'Enforces P3 at the Postgres layer before TB submission.
   If this constraint fires, the application has a logic error — stop and alert.';
```

### reconciliation_sessions

```sql
CREATE TABLE reconciliation_sessions (
    id              BIGSERIAL  PRIMARY KEY,
    session_ref     TEXT       NOT NULL UNIQUE,
    vendor_id       TEXT       NOT NULL,
    period_start    DATE       NOT NULL,
    period_end      DATE       NOT NULL,
    triggered_by    TEXT       NOT NULL,
    file_ref        TEXT,
    status          TEXT       NOT NULL DEFAULT 'RUNNING'
                      CHECK (status IN ('RUNNING','COMPLETED','FAILED')),
    total_accounts  INTEGER,
    matched         INTEGER,
    exceptions      INTEGER,
    p2_source_ok    BOOLEAN,   -- P2 check: inventory source balanced
    p2_transit_ok   BOOLEAN,   -- P2 check: inventory transit balanced
    run_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at    TIMESTAMPTZ
);
```

### reconciliation_exceptions

```sql
CREATE TABLE reconciliation_exceptions (
    id                      BIGSERIAL  PRIMARY KEY,
    session_id              BIGINT     NOT NULL REFERENCES reconciliation_sessions(id),
    vendor_id               TEXT       NOT NULL,
    business_date           DATE       NOT NULL,
    hotel_code              TEXT       NOT NULL,
    room_type_code          TEXT       NOT NULL,
    tb_account_id           BYTEA      NOT NULL,
    tb_allotment            INTEGER    NOT NULL,
    tb_booked               INTEGER    NOT NULL,
    tb_pending              INTEGER    NOT NULL,
    vendor_allotment        INTEGER,
    vendor_booked           INTEGER,
    delta_allotment         INTEGER    NOT NULL,  -- TB minus vendor
    delta_booked            INTEGER    NOT NULL,  -- TB minus vendor
    resolution_status       TEXT       NOT NULL DEFAULT 'OPEN'
                              CHECK (resolution_status IN
                                ('OPEN','CORRECTED','VENDOR_ERROR','WRITTEN_OFF')),
    correcting_tb_transfer  BYTEA,
    resolution_notes        TEXT,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at             TIMESTAMPTZ
);
COMMENT ON COLUMN reconciliation_exceptions.delta_booked IS
  'Positive: TB over-counts bookings (we may have paid vendor for uncancelled booking).
   Negative: TB under-counts bookings (potential revenue leak — vendor booked, we missed).';
CREATE INDEX ON reconciliation_exceptions (session_id);
CREATE INDEX ON reconciliation_exceptions (resolution_status) WHERE resolution_status = 'OPEN';
```

### tb_cdc_outbox

```sql
CREATE TABLE tb_cdc_outbox (
    id                BIGSERIAL  PRIMARY KEY,
    event_type        TEXT       NOT NULL,
    tb_transfer_id    BYTEA      NOT NULL,
    ledger            INTEGER    NOT NULL,
    amount            BIGINT     NOT NULL,
    debit_account_id  BYTEA      NOT NULL,
    credit_account_id BYTEA      NOT NULL,
    transfer_code     SMALLINT   NOT NULL,
    user_data_hi      BIGINT     NOT NULL,
    user_data_lo      BIGINT     NOT NULL,
    payload           JSONB      NOT NULL,
    published         BOOLEAN    NOT NULL DEFAULT false,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at      TIMESTAMPTZ
);
CREATE INDEX ON tb_cdc_outbox (id) WHERE published = false;
COMMENT ON TABLE tb_cdc_outbox IS
  'Written in the same Postgres transaction as the booking/allotment row.
   Published to SNS by a separate poller (batch 100, poll 5s).
   GL consumer aggregates events into period journal entries.
   This table is the delivery boundary for Phase 1 GL integration.';
```

---

## Invariants — Every One Must Have a Test

```
I1: Every TB account has a row in tb_account_map before any transfer is submitted.

I2: Every TB transfer has UserData.Hi != 0 pointing to a Postgres row.
    Zero Hi is rejected by the writer before TB submission.

I3: Transfer IDs are always DeriveTransferID(ref, legType, attempt).
    uuid.New() is banned in any package under internal/transfers/.

I4: booking_financial_ledger.amounts_balance CHECK constraint holds before insert.
    vendor_cost + markup_amount + gst_amount == gross_collected.
    Application pre-flight check runs before Postgres insert.

I5: Every HOLD transfer (T3) has a scheduled VOID (SQS delay, 15 min).
    Scheduled immediately upon TB confirmation. No exceptions.

I6: No COMMITTED row in booking_inventory_ledger or booking_financial_ledger
    ever has tb_transfer_id, amount, or status mutated after commit.
    Corrections use new rows (new attempt) and new TB transfers.

I7: SettlementClearing.net_balance == 0 after settlement run COMPLETED.
    Non-zero blocks status update to COMPLETED.

I8: P2 double-entry check runs at end of every reconciliation session.
    p2_source_ok = false or p2_transit_ok = false blocks status COMPLETED.
```

---

## What Is Explicitly Out of Scope

The following are implementation details. They are substitutable and must
not be over-specified here.

- Vendor settlement file format and parsing (each vendor gets its own adapter)
- API authentication and rate limiting
- Lambda / SQS configuration specifics
- Monitoring thresholds and alerting rules
- GL journal entry format (depends on target GL)
- Vendor banking details and wire instruction generation
- Reporting UI

The account topology, transfer taxonomy, reconciliation proofs, and
invariants above are the system. Everything else serves them.
