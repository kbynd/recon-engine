// Package flows provides the domain-agnostic TigerBeetle Plan IR and fluent
// Builder used by pkg/engine to emit accounts (with audit KeyParts metadata)
// and transfers from declarative CUE/CEL ledger specifications.
package flows

import (
	"encoding/binary"

	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
)

// AccountMeta records the canonical key parts used to derive a TB account ID.
// Used by the Core Engine executor to register accounts in tb_account_map
// (Invariant I1) before any transfer references them.
type AccountMeta struct {
	ID       types.Uint128
	Name     string   // logical account type name from CUE spec (e.g. "VendorInventory")
	Code     uint16
	Ledger   uint32
	KeyParts []string // exact args passed to ids.DeriveAccountID
}

// Plan holds the TB accounts, audit metadata, and transfers produced for one
// event. Accounts must be created in TigerBeetle before submitting Transfers.
type Plan struct {
	Accounts     []types.Account
	AccountMetas []AccountMeta
	Transfers    []types.Transfer
}

// userData encodes eventID and correlatedEventID into a TB Uint128.
// Bytes [0:8] = eventID (little-endian), bytes [8:16] = correlatedEventID (little-endian).
func userData(eventID, correlatedID uint64) types.Uint128 {
	var b [16]byte
	binary.LittleEndian.PutUint64(b[0:8], eventID)
	binary.LittleEndian.PutUint64(b[8:16], correlatedID)
	return types.BytesToUint128(b)
}
