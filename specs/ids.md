# pkg/ids — Specification

---

## 1. Business Requirements

**BR-1: Idempotent TB submissions** — the same business event submitted twice must produce the same transfer ID so TB deduplicates it.

**BR-2: Auditability** — given any TB transfer ID, the originating event must be reconstructable without a lookup table.

**BR-3: Consistent account identity** — any service computing the same logical account from the same business keys must get the same ID.

**BR-4: No zero IDs** — TB reserves zero as invalid. Zero output must halt before submission.

**BR-5: No random IDs** — `uuid.New()` and equivalents are banned in any code path producing a TB account or transfer ID.

---

## 2. Design

### 2.1 Hash Algorithm

BLAKE3. Deterministic, collision-resistant at our cardinality, pure Go (no CGO), fast. We take the first 16 bytes of the 32-byte digest as the `types.Uint128`.

### 2.2 DeriveAccountID

All inputs are variable-length strings joined with `"\x00"` (null byte) separator.

```
input  = strings.Join(keys, "\x00")
digest = BLAKE3(input)
id     = digest[0:16]
```

Null byte cannot appear in any key domain in this system (vendor IDs, hotel codes, room type codes, booking refs, ISO 8601 dates, ISO 4217 currency codes, GST rate tiers, period refs), making it injection-safe regardless of key content.

The first key is always the account-type prefix (e.g. `"inventory"`, `"vendor_payable"`). This namespaces the hash and prevents collisions between account types that share the same entity keys.

### 2.3 DeriveTransferID

Inputs are two fixed-width `uint64` values followed by a variable-length `legType` string. The uint64s are encoded as 8 bytes each (big-endian). No separator is needed between the fixed-width fields; a separator is not needed before the string either since the boundary is unambiguous.

```
buf:
  [0:8]   eventID           — big-endian uint64
  [8:16]  correlatedEventID — big-endian uint64
  [16:]   legType           — raw UTF-8 bytes

digest = BLAKE3(buf)
id     = digest[0:16]
```

`eventID` — the event's own identifier. Stable across retries; the event source owns uniqueness.

`correlatedEventID` — the upstream event-id this row references (e.g. holdEventID for confirm/void rows). Pass `0` for standalone transfers with no cross-event reference. Including it ensures uniqueness across fan-out rows that share the same `eventID`.

`legType` — distinguishes legs within a multi-leg linked transfer (T8, T9, T10).

### 2.4 Output Type

`types.Uint128` is `[16]byte`. The first 16 bytes of the BLAKE3 digest are copied into the array at indices 0–15, no endian conversion. This convention is fixed at system inception.

### 2.5 Zero-ID Guard

After any derivation, panic if the result is all-zero bytes. This is a programming error (empty or zero inputs), not a recoverable condition.

---

## 3. Canonical Inputs

### Account calls

| Account | Keys passed to DeriveAccountID |
|---------|-------------------------------|
| VendorInventory | `"inventory"`, VendorID, BusinessDate, HotelCode, RoomTypeCode |
| InventorySource | `"inventory_source"`, VendorID |
| InventoryTransit | `"inventory_transit"` |
| CustomerCollected | `"customer_collected"`, BookingRef |
| VendorPayable | `"vendor_payable"`, VendorID, CurrencyCode |
| PlatformRevenue | `"platform_revenue"`, CurrencyCode |
| GSTPayable | `"gst_payable"`, RateTier |
| SettlementClearing | `"settlement_clearing"`, VendorID, PeriodRef |
| PaymentGatewayMirror | `"payment_gateway_mirror"` |
| BankMirror | `"bank_mirror"`, VendorID |

### Leg type constants

| Constant | Value | Transfer |
|----------|-------|----------|
| `LegAllotmentLoad` | `"allotment_load"` | T1 |
| `LegAllotmentRevoke` | `"allotment_revoke"` | T2 |
| `LegInventoryHold` | `"inventory_hold"` | T3 |
| `LegInventoryConfirm` | `"inventory_confirm"` | T4 |
| `LegInventoryVoid` | `"inventory_void"` | T5 |
| `LegInventoryCancel` | `"inventory_cancel"` | T6 |
| `LegInventoryCorrect` | `"inventory_correction"` | T7 |
| `LegPaymentCollect` | `"payment_collect"` | T8-A |
| `LegVendorCost` | `"vendor_cost"` | T8-B |
| `LegPlatformMarkup` | `"platform_markup"` | T8-C |
| `LegGSTCapture` | `"gst_capture"` | T8-D |
| `LegRefundGuest` | `"refund_guest"` | T9-A |
| `LegVendorCostReverse` | `"vendor_cost_reverse"` | T9-B |
| `LegMarkupReverse` | `"markup_reverse"` | T9-C |
| `LegGSTReverse` | `"gst_reverse"` | T9-D |
| `LegSettlementWire` | `"settlement_wire"` | T10 |
| `LegFinancialCorrect` | `"financial_correction"` | — |

---

## 4. Implementation

### 4.1 Files

```
pkg/ids/
  ids.go       — DeriveAccountID, DeriveTransferID, Leg* constants
  ids_test.go  — test suite
  SPEC.md      — this document
```

### 4.2 Public API

```go
package ids

import "github.com/tigerbeetle/tigerbeetle-go/pkg/types"

func DeriveAccountID(keys ...string) types.Uint128

func DeriveTransferID(eventID, correlatedEventID uint64, legType string) types.Uint128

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
```

### 4.3 Dependencies

| Module | Reason |
|--------|--------|
| `github.com/tigerbeetle/tigerbeetle-go` | `types.Uint128` |
| `lukechampine.com/blake3` | BLAKE3, pure Go, no CGO |

### 4.4 Tests

| Test | What it checks |
|------|---------------|
| TC-1 Determinism | Same inputs → identical output across N calls |
| TC-2 Golden values | Fixed inputs → exact expected `[16]byte` (locks in algorithm) |
| TC-3 Separator safety | `("a","b")` ≠ `("a\|b")` for DeriveAccountID |
| TC-4 Prefix distinctness | All 10 account prefixes produce distinct IDs |
| TC-5 Leg distinctness | All 17 Leg* constants produce distinct IDs for same eventID+correlatedEventID |
| TC-6 EventID distinctness | Different eventID → different transfer ID |
| TC-7 CorrelatedID distinctness | Different correlatedEventID → different transfer ID (fan-out guarantee) |
| TC-8 Non-zero: accounts | All 10 canonical account calls return non-zero |
| TC-9 Non-zero: transfers | All 17 leg constants return non-zero for eventID=1, correlatedEventID=0 |
