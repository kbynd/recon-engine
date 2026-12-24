# pkg/events — Event Model Specification

---

## 1. Overview

Business activity reaches the ledger as **events**. Each event is a business
fact that carries enough information to produce one or more TigerBeetle
account registrations and transfers. The source of events (Postgres CDC, SQS,
API, test fixture) is irrelevant to the ledger layer.

---

## 2. Event Structure

Every event has a **header** and one or more **rows**. The header identifies
the event. Each row produces one TB transfer (or transfer set for linked
multi-leg operations).

```
Event
├── Header
│   ├── event-id        uint64     — unique per event, assigned by source system
│   ├── correlation-id  uint64     — assigned by the first system in a transaction chain;
│   │                                carried unchanged by all downstream events in the chain
│   ├── event-source    string     — identifier of the originating system
│   ├── event-opcode    uint16     — identifies event type and row payload shape
│   └── timestamp       time.Time  — UTC
└── Rows  []EventRow               — one row per TB transfer (or transfer set) to produce
```

### 2.1 Opcodes

| Opcode | Event | TB Operation |
|--------|-------|-------------|
| 10 | `AllotmentLoaded` | T1 |
| 11 | `AllotmentRevoked` | T2 |
| 20 | `InventoryHeld` | T3 (pending) |
| 21 | `InventoryConfirmed` | T4 (post pending) |
| 22 | `InventoryVoided` | T5 (void pending) |
| 30 | `InventoryCancel` | T6 |
| 110 | `BookingPaid` | T8 (4-leg linked) |
| 120 | `BookingCancelled` | T9 (4-leg linked) |
| 200 | `SettlementRun` | T10 (2-leg linked) |

Opcodes mirror the TB transfer codes intentionally. Opcode 20 produces
transfer code 20, making the event → transfer mapping immediately readable.

### 2.2 Fan-out and Fan-in

**Fan-out** (one event → N TB transfers): the event carries N rows, each with
a distinct `correlated-event-id`. Example: one `InventoryConfirmed` event
confirming N holds.

**Fan-in** (N upstream events → one event): the event carries N rows, each
row's `correlated-event-id` pointing to one of the upstream events. Example:
one `SettlementRun` event settling N bookings.

Single-transfer events are treated as fan-out/fan-in of one: one row,
`correlated-event-id = 0`.

---

## 3. UserData Convention

Every TB transfer carries:

```
UserData.Hi = event-id            — which event produced this transfer
UserData.Lo = correlated-event-id — which upstream event this row references (0 if none)
```

This is uniform across all transfer types. Given any TB transfer, you can
immediately identify:
- The event that produced it (Hi)
- The upstream event it relates to (Lo)

---

## 4. Transfer ID Derivation

Each row produces a unique TB transfer ID derived from three components:

```
DeriveTransferID(eventID, correlatedEventID, legType) → Uint128

input = strconv.FormatUint(eventID, 10) + "|" +
        strconv.FormatUint(correlatedEventID, 10) + "|" +
        legType
```

For events with a single row and no correlation (`correlated-event-id = 0`),
the `"0"` is still included — the derivation is always from all three
components, no special cases.

Multi-leg linked transfers (T8, T9, T10) all share the same `eventID` and
`correlatedEventID`; only `legType` differs across legs. This produces
distinct IDs for each leg while keeping them clearly associated.

---

## 5. Event Definitions

### 5.1 AllotmentLoaded (opcode 10)

**Trigger**: Vendor contract confirmed; platform receives allotment for a
date-hotel-roomtype.

**Header-level fields** (same for all rows):

| Field | Type | Description |
|-------|------|-------------|
| VendorID | string | Vendor identifier |
| HotelCode | string | Hotel identifier |
| RoomTypeCode | string | Room type identifier |
| BusinessDate | string | ISO 8601 date (YYYY-MM-DD) |

**Row payload** (single row):

| Field | Type | Description |
|-------|------|-------------|
| correlated-event-id | uint64 | 0 |
| Rooms | uint32 | Number of rooms being allotted |
| ContractID | string | Contract authorising this allotment (audit trail) |

**TB operation** (T1):
```
Debit:  InventorySource(VendorID)
Credit: VendorInventory(VendorID, BusinessDate, HotelCode, RoomTypeCode)
Amount: Rooms
```

---

### 5.2 AllotmentRevoked (opcode 11)

**Trigger**: Vendor amends contract, reducing allotment.

**Header-level fields**:

| Field | Type | Description |
|-------|------|-------------|
| VendorID | string | Vendor identifier |
| HotelCode | string | Hotel identifier |
| RoomTypeCode | string | Room type identifier |
| BusinessDate | string | ISO 8601 date |

**Row payload** (single row):

| Field | Type | Description |
|-------|------|-------------|
| correlated-event-id | uint64 | Original AllotmentLoaded event-id |
| Rooms | uint32 | Number of rooms being revoked |
| AmendmentID | string | Amendment authorising the revocation (audit trail) |

**Constraint**: Rooms must not exceed current available allotment.
TB enforces this via `DebitsMustNotExceedCredits` on VendorInventory.

**TB operation** (T2):
```
Debit:  VendorInventory(VendorID, BusinessDate, HotelCode, RoomTypeCode)
Credit: InventorySource(VendorID)
Amount: Rooms
```

---

### 5.3 InventoryHeld (opcode 20)

**Trigger**: Booking service commits to a vendor after sourcing decision.
Reduces Available immediately; no double-booking possible.

**Header-level fields**:

| Field | Type | Description |
|-------|------|-------------|
| VendorID | string | Vendor identifier |
| HotelCode | string | Hotel identifier |
| RoomTypeCode | string | Room type identifier |
| BusinessDate | string | ISO 8601 date |

**Row payload** (single row):

| Field | Type | Description |
|-------|------|-------------|
| correlated-event-id | uint64 | 0 |
| BookingRef | string | Booking reference (entity-id) |
| RoomCount | uint32 | Number of rooms being held |

**TTL**: A corresponding `InventoryVoided` event must be scheduled for
15 minutes after this event is processed. No exceptions (invariant I5).

**TB operation** (T3 — pending):
```
Debit:  VendorInventory(VendorID, BusinessDate, HotelCode, RoomTypeCode)
        Flags: Pending = true
Credit: InventoryTransit
Amount: RoomCount
```

---

### 5.4 InventoryConfirmed (opcode 21)

**Trigger**: Payment captured; posts one or more pending holds.

**Header-level fields**: none beyond the common header.

**Row payload** (one row per hold being confirmed):

| Field | Type | Description |
|-------|------|-------------|
| correlated-event-id | uint64 | InventoryHeld event-id being posted |
| RoomCount | uint32 | 0 = post full hold amount; >0 = partial post |

**TB operation per row** (T4 — post pending):
```
pending_id: DeriveTransferID(correlatedEventID, 0, LegInventoryHold)
Flags:      PostPendingTransfer = true
Amount:     RoomCount (0 = full amount from pending transfer)
```

Note: TB derives debit/credit accounts from the pending transfer when
`PostPendingTransfer = true`. Account keys are not re-specified.

---

### 5.5 InventoryVoided (opcode 22)

**Trigger**: Hold TTL expired, or guest abandoned before payment.
Restores rooms to Available.

**Header-level fields**: none beyond the common header.

**Row payload** (one row per hold being voided):

| Field | Type | Description |
|-------|------|-------------|
| correlated-event-id | uint64 | InventoryHeld event-id being voided |

**TB operation per row** (T5 — void pending):
```
pending_id: DeriveTransferID(correlatedEventID, 0, LegInventoryHold)
Flags:      VoidPendingTransfer = true
```

---

### 5.6 InventoryCancel (opcode 30)

**Trigger**: A confirmed booking is cancelled.

**Header-level fields**:

| Field | Type | Description |
|-------|------|-------------|
| VendorID | string | Vendor identifier |
| HotelCode | string | Hotel identifier |
| RoomTypeCode | string | Room type identifier |
| BusinessDate | string | ISO 8601 date |

**Row payload** (single row):

| Field | Type | Description |
|-------|------|-------------|
| correlated-event-id | uint64 | InventoryConfirmed event-id being reversed |
| BookingRef | string | Booking reference |
| RoomCount | uint32 | Number of rooms being cancelled |

**TB operation** (T6):
```
Debit:  InventoryTransit
Credit: VendorInventory(VendorID, BusinessDate, HotelCode, RoomTypeCode)
Amount: RoomCount
```

---

### 5.7 BookingPaid (opcode 110)

**Trigger**: Payment confirmed; records the full financial breakdown.
Issued atomically with InventoryConfirmed (same correlation-id).

**Header-level fields**:

| Field | Type | Description |
|-------|------|-------------|
| BookingRef | string | Booking reference (entity-id) |
| VendorID | string | Vendor identifier |
| CurrencyCode | string | ISO 4217 (e.g. "INR") |

**Row payload** (single row):

| Field | Type | Description |
|-------|------|-------------|
| correlated-event-id | uint64 | InventoryConfirmed event-id |
| GrossCollected | uint64 | Total collected from guest (paise / cents) |
| VendorCost | uint64 | Amount owed to vendor |
| MarkupAmount | uint64 | Platform margin |
| GSTAmount | uint64 | GST on markup |

**Constraint** (P3 — enforced before TB submission):
```
VendorCost + MarkupAmount + GSTAmount == GrossCollected
```

**TB operation** (T8 — 4-leg linked, all or nothing):
```
Leg A (PaymentCollect):  Debit CustomerCollected(BookingRef)
                         Credit PaymentGatewayMirror
                         Amount: GrossCollected  |  Flags: Linked

Leg B (VendorCost):      Debit PaymentGatewayMirror
                         Credit VendorPayable(VendorID, CurrencyCode)
                         Amount: VendorCost      |  Flags: Linked

Leg C (PlatformMarkup):  Debit PaymentGatewayMirror
                         Credit PlatformRevenue(CurrencyCode)
                         Amount: MarkupAmount    |  Flags: Linked

Leg D (GSTCapture):      Debit PlatformRevenue(CurrencyCode)
                         Credit GSTPayable("18")
                         Amount: GSTAmount       |  Flags: none (last leg)
```

All four legs share the same UserData: Hi = event-id, Lo = correlated-event-id.

---

### 5.8 BookingCancelled (opcode 120)

**Trigger**: Confirmed booking cancelled; reverses financial legs per
cancellation policy.

**Header-level fields**:

| Field | Type | Description |
|-------|------|-------------|
| BookingRef | string | Booking reference |
| VendorID | string | Vendor identifier |
| CurrencyCode | string | ISO 4217 |

**Row payload** (single row):

| Field | Type | Description |
|-------|------|-------------|
| correlated-event-id | uint64 | BookingPaid event-id being reversed |
| RefundAmount | uint64 | Amount refunded to guest |
| VendorRefundAmount | uint64 | Amount vendor returns to platform |
| MarkupRefundAmount | uint64 | Markup reversed |
| GSTRefundAmount | uint64 | GST reversed |

**Constraint**: RefundAmount must not cause CustomerCollected debits to
exceed credits. TB enforces via `DebitsMustNotExceedCredits`.

**TB operation** (T9 — 4-leg linked):
```
Leg A (RefundGuest):        Debit CustomerCollected(BookingRef)
                            Credit PaymentGatewayMirror
                            Amount: RefundAmount         |  Flags: Linked

Leg B (VendorCostReverse):  Debit VendorPayable(VendorID, CurrencyCode)
                            Credit PaymentGatewayMirror
                            Amount: VendorRefundAmount   |  Flags: Linked

Leg C (MarkupReverse):      Debit PlatformRevenue(CurrencyCode)
                            Credit PaymentGatewayMirror
                            Amount: MarkupRefundAmount   |  Flags: Linked

Leg D (GSTReverse):         Debit GSTPayable("18")
                            Credit PlatformRevenue(CurrencyCode)
                            Amount: GSTRefundAmount      |  Flags: none (last leg)
```

---

### 5.9 SettlementRun (opcode 200)

**Trigger**: Finance system initiates a settlement run for a vendor period.
Fan-in: one event, one row per booking being settled.

**Header-level fields**:

| Field | Type | Description |
|-------|------|-------------|
| VendorID | string | Vendor identifier |
| PeriodRef | string | Settlement period identifier |
| CurrencyCode | string | ISO 4217 |

**Row payload** (one row per booking being settled):

| Field | Type | Description |
|-------|------|-------------|
| correlated-event-id | uint64 | BookingPaid event-id for this booking |
| Amount | uint64 | Vendor cost for this booking |

**Constraint**: Sum of all row Amounts must equal VendorPayable net balance
at settlement cutoff. Verified before TB submission.

**TB operation** (T10 — 2-leg linked, one per row):
```
Leg A (SettlementWire):  Debit VendorPayable(VendorID, CurrencyCode)
                         Credit SettlementClearing(VendorID, PeriodRef)
                         Amount: row.Amount               |  Flags: Linked

Leg B (SettlementWire):  Debit SettlementClearing(VendorID, PeriodRef)
                         Credit BankMirror(VendorID)
                         Amount: row.Amount               |  Flags: none (last leg)
```

**Post-run invariants** (I7):
```
VendorPayable(VendorID, CurrencyCode).net_balance      == 0
SettlementClearing(VendorID, PeriodRef).net_balance    == 0
```
Non-zero on either blocks the settlement event from being marked complete.

---

## 6. Invariants

```
EI-1: Every event-id is a positive uint64. Zero is invalid.

EI-2: correlation-id is set by the first system in the transaction chain
      and carried unchanged by all downstream events. For standalone events
      with no chain, correlation-id == event-id.

EI-3: Every row in InventoryConfirmed and InventoryVoided must have
      correlated-event-id pointing to an InventoryHeld event-id.

EI-4: P3 (VendorCost + MarkupAmount + GSTAmount == GrossCollected) is
      enforced before any BookingPaid event is submitted to TB.

EI-5: Every InventoryHeld event must result in a scheduled InventoryVoided
      event within 15 minutes. No exceptions.

EI-6: SettlementRun row amounts must sum to VendorPayable.net_balance
      at the settlement cutoff before TB submission.
```

---

## 7. What This Package Does NOT Define

- How events are stored or transported (Postgres, SQS, Kafka, etc.)
- How events are generated by source systems
- Retry and delivery guarantees (those belong to the transport layer)
- The TB client or account creation logic
