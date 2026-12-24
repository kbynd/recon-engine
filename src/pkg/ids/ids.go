// Package ids derives deterministic TigerBeetle account and transfer IDs
// from business keys. IDs are stable across retries, auditable, and
// collision-resistant. Random ID generation is prohibited in this package
// and in any package that imports it for ID purposes.
package ids

import (
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"lukechampine.com/blake3"
)

// Transfer leg type constants. These are the only valid legType values for
// DeriveTransferID. Each constant maps to one leg of one transfer type in
// the system.
const (
	LegAllotmentLoad       = "allotment_load"
	LegAllotmentRevoke     = "allotment_revoke"
	LegAllotmentLoadAvail  = "allotment_load_avail"   // T1 leg B: InventoryPool → VendorInventory
	LegAllotmentRevokeAvail = "allotment_revoke_avail" // T2 leg B: VendorInventory → InventoryPool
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
	LegSettlementWirePay = "settlement_wire_pay" // VendorPayable → SettlementClearing
	LegSettlementWireOut = "settlement_wire_out" // SettlementClearing → BankMirror
	LegFinancialCorrect  = "financial_correction"
	LegContractRollup    = "contract_rollup" // daily VendorPayable → ContractSettlementBalance
)

// DeriveAccountID returns a stable 128-bit TigerBeetle account ID from an
// ordered set of business keys. Keys are joined with "|" and hashed with
// BLAKE3. The first key must be the account-type prefix (e.g. "inventory",
// "vendor_payable") to namespace the ID.
//
// Panics if the derived ID is zero — indicates empty or invalid input.
func DeriveAccountID(keys ...string) types.Uint128 {
	input := strings.Join(keys, "\x00")
	digest := blake3.Sum256([]byte(input))
	return toUint128(digest, fmt.Sprintf("DeriveAccountID(%v)", keys))
}

// DeriveTransferID returns a stable 128-bit TigerBeetle transfer ID for one
// leg of one row of a business event.
//
// eventID is the event's own identifier from the event header — stable across
// retries, assigned by the source system.
//
// correlatedEventID is the upstream event-id this row references (e.g. the
// holdEventID for a confirm or void row). Pass 0 for standalone transfers
// with no cross-event reference. Including it in the derivation ensures
// uniqueness across fan-out rows that share the same eventID.
//
// legType must be one of the Leg* constants in this package.
//
// Panics if the derived ID is zero.
func DeriveTransferID(eventID, correlatedEventID uint64, legType string) types.Uint128 {
	buf := make([]byte, 16+len(legType))
	binary.BigEndian.PutUint64(buf[0:8], eventID)
	binary.BigEndian.PutUint64(buf[8:16], correlatedEventID)
	copy(buf[16:], legType)
	digest := blake3.Sum256(buf)
	return toUint128(digest, fmt.Sprintf("DeriveTransferID(%d, %d, %q)", eventID, correlatedEventID, legType))
}

// toUint128 takes the first 16 bytes of a BLAKE3 digest and returns a
// Uint128. Panics if the result is zero — a zero ID is invalid in
// TigerBeetle and indicates a programming error in the caller.
func toUint128(digest [32]byte, context string) types.Uint128 {
	var b [16]byte
	copy(b[:], digest[:16])
	id := types.BytesToUint128(b)
	if id.Bytes() == ([16]byte{}) {
		panic("ids: zero ID derived — " + context)
	}
	return id
}
