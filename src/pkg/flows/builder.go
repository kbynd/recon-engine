package flows

import (
	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/ids"
)

// Builder accumulates accounts and transfers for one business event.
//
// Usage pattern:
//
//	b := NewBuilder(ev.EventID, ev.CorrelatedEventID)
//	src := b.Account("inventory_source", ev.VendorID).Code(101).Ledger(LedgerInventory)
//	dst := b.Account("allotment", ev.VendorID, ev.Date).Code(103).Ledger(LedgerInventory).DebitsMustNotExceedCredits()
//	b.LinkedTransfer(ids.LegAllotmentLoad).Debit(src).Credit(dst).Amount(n).Code(CodeAllotmentLoad)
//	b.Transfer(ids.LegAllotmentLoadAvail).Debit(pool).Credit(inv).Amount(n).Code(CodeAllotmentLoadAvail)
//	return b.Build()
//
// Account() is idempotent by account ID: if the same key parts are declared
// twice (common in batch loops), the second call returns the existing ref
// rather than adding a duplicate account to the plan.
//
// Transfer ledger is inferred from the first Debit() or Credit() call; it may
// be overridden explicitly via TransferRef.Ledger().
//
// For PostPendingTransfer and VoidPendingTransfer, use PostTransfer() and
// VoidTransfer() respectively. Both derive the PendingID from the pendingLeg
// and pendingEventID parameters.
type Builder struct {
	eventID           uint64
	correlatedEventID uint64
	accounts          []*accountDef
	accountByID       map[[16]byte]*AccountRef // dedup: same derived ID → same ref
	transfers         []*transferDef
}

type accountDef struct {
	id       types.Uint128
	name     string
	keyParts []string
	code     uint16
	ledger   uint32
	flags    types.AccountFlags
}

type transferDef struct {
	id        types.Uint128
	debitID   types.Uint128
	creditID  types.Uint128
	amount    types.Uint128
	pendingID types.Uint128
	ledger    uint32
	code      uint16
	flags     types.TransferFlags
	ud        types.Uint128
}

// AccountRef is a typed handle to a declared account.
// Pass directly to TransferRef.Debit() and TransferRef.Credit().
type AccountRef struct {
	def *accountDef
}

// Name sets the logical account type name (e.g. "VendorInventory") for audit
// metadata and tb_account_map tracking.
func (r *AccountRef) Name(n string) *AccountRef { r.def.name = n; return r }

// Code sets the TB account code (type discriminant).
func (r *AccountRef) Code(c uint16) *AccountRef { r.def.code = c; return r }

// Ledger sets the TB ledger for this account.
func (r *AccountRef) Ledger(l uint32) *AccountRef { r.def.ledger = l; return r }

// DebitsMustNotExceedCredits sets the TB account flag. Use on accounts that
// must never go negative (e.g., inventory slots, vendor payable).
func (r *AccountRef) DebitsMustNotExceedCredits() *AccountRef {
	r.def.flags.DebitsMustNotExceedCredits = true
	return r
}

// CreditsMustNotExceedDebits sets the TB account flag. Use on accounts that
// must never overpay (e.g., customer collected, refund gateway).
func (r *AccountRef) CreditsMustNotExceedDebits() *AccountRef {
	r.def.flags.CreditsMustNotExceedDebits = true
	return r
}

// TransferRef is a handle to a declared transfer. Chain Debit/Credit/Amount/Code
// calls to complete the transfer specification.
type TransferRef struct {
	def *transferDef
}

// Debit sets the debit account. Infers ledger from the account if not yet set.
func (r *TransferRef) Debit(a *AccountRef) *TransferRef {
	r.def.debitID = a.def.id
	if r.def.ledger == 0 {
		r.def.ledger = a.def.ledger
	}
	return r
}

// Credit sets the credit account. Infers ledger from the account if not yet set.
func (r *TransferRef) Credit(a *AccountRef) *TransferRef {
	r.def.creditID = a.def.id
	if r.def.ledger == 0 {
		r.def.ledger = a.def.ledger
	}
	return r
}

// AmountMax is TigerBeetle's sentinel (2^128 - 1) telling PostPendingTransfer
// to post the full pending transfer amount. Passing 0 in real TigerBeetle posts
// zero and releases the pending amount back to available.
var AmountMax = types.Uint128{
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
}

// Amount sets the transfer amount. For PostPendingTransfer, 0 means "post full
// pending amount" and is translated to TigerBeetle's AmountMax sentinel.
func (r *TransferRef) Amount(n uint64) *TransferRef {
	if r.def.flags.PostPendingTransfer && n == 0 {
		r.def.amount = AmountMax
		return r
	}
	r.def.amount = types.ToUint128(n)
	return r
}

// Code sets the TB transfer code (type discriminant).
func (r *TransferRef) Code(c uint16) *TransferRef { r.def.code = c; return r }

// Ledger overrides the transfer ledger (usually inferred from accounts).
func (r *TransferRef) Ledger(l uint32) *TransferRef { r.def.ledger = l; return r }

// SetLinked explicitly sets Flags.Linked on this transfer (works for standard,
// pending, post_pending, and void_pending transfers).
func (r *TransferRef) SetLinked(linked bool) *TransferRef { r.def.flags.Linked = linked; return r }

// NewBuilder creates a Builder for a single event.
// correlatedEventID is the default correlated-event reference used for transfer
// ID derivation and UserData encoding. Pass 0 for standalone events (holds,
// allotment loads). For per-row correlation (settlement, confirm, void), pass
// the row-specific ID as the variadic argument to Transfer/LinkedTransfer.
func NewBuilder(eventID, correlatedEventID uint64) *Builder {
	return &Builder{
		eventID:           eventID,
		correlatedEventID: correlatedEventID,
		accountByID:       make(map[[16]byte]*AccountRef),
	}
}

// Account declares an account by its business key parts and returns an AccountRef.
// Account is idempotent: calling with the same key parts twice returns the same
// ref without duplicating the account in the plan. This is intentional for batch
// events (e.g., settlement rows with the same booking date).
func (b *Builder) Account(keyParts ...string) *AccountRef {
	id := ids.DeriveAccountID(keyParts...)
	key := id.Bytes()
	if ref, ok := b.accountByID[key]; ok {
		return ref
	}
	kp := make([]string, len(keyParts))
	copy(kp, keyParts)
	def := &accountDef{id: id, keyParts: kp}
	ref := &AccountRef{def: def}
	b.accounts = append(b.accounts, def)
	b.accountByID[key] = ref
	return ref
}

// Transfer adds a standard (non-linked, non-pending) transfer.
// corrID overrides the builder's correlatedEventID for this specific transfer;
// omit to use the builder-level default. Useful in batch-event loops where each
// row references a different upstream event.
func (b *Builder) Transfer(legType string, corrID ...uint64) *TransferRef {
	return b.addTransfer(legType, b.resolveCorr(corrID), types.TransferFlags{})
}

// LinkedTransfer adds a transfer with Flags.Linked = true, joining it to the
// next transfer in an atomic chain. The chain is terminated by a plain Transfer()
// or any non-linked method.
func (b *Builder) LinkedTransfer(legType string, corrID ...uint64) *TransferRef {
	return b.addTransfer(legType, b.resolveCorr(corrID), types.TransferFlags{Linked: true})
}

// PendingTransfer adds a pending (hold) transfer. Pass corrID to distinguish
// multiple pending holds emitted by one event (e.g. multi-night atomic holds);
// omit to default to 0.
func (b *Builder) PendingTransfer(legType string, corrID ...uint64) *TransferRef {
	c := uint64(0)
	if len(corrID) > 0 {
		c = corrID[0]
	}
	return b.addTransfer(legType, c, types.TransferFlags{Pending: true})
}

// PostTransfer adds a post_pending_transfer that settles a previously held transfer.
//
//   - legType is the leg string for this confirm transfer's own ID.
//   - pendingLeg is the leg string used when the original hold was created.
//   - pendingEventID is the event ID of the event that created the hold.
//   - pendingCorrID (optional, defaults to 0) is the correlatedEventID used when
//     creating the pending transfer (e.g. night index for multi-night holds).
//
// The Code on the returned TransferRef MUST match the pending transfer's code
// (TB enforces TransferPendingTransferHasDifferentCode).
func (b *Builder) PostTransfer(legType, pendingLeg string, pendingEventID uint64, pendingCorrID ...uint64) *TransferRef {
	pCorr := uint64(0)
	if len(pendingCorrID) > 0 {
		pCorr = pendingCorrID[0]
	}
	// Derive a unique transfer ID even when confirming multiple sub-holds from the same holdEventID.
	ownCorr := pendingEventID
	if pCorr != 0 {
		ownCorr = pendingEventID*1000 + pCorr
	}
	def := &transferDef{
		id:        ids.DeriveTransferID(b.eventID, ownCorr, legType),
		pendingID: ids.DeriveTransferID(pendingEventID, pCorr, pendingLeg),
		amount:    AmountMax,
		flags:     types.TransferFlags{PostPendingTransfer: true},
		ud:        userData(b.eventID, pendingEventID),
	}
	b.transfers = append(b.transfers, def)
	return &TransferRef{def: def}
}

// VoidTransfer adds a void_pending_transfer that cancels a held transfer.
// Same conventions as PostTransfer. Amount defaults to 0 (void full pending).
func (b *Builder) VoidTransfer(legType, pendingLeg string, pendingEventID uint64, pendingCorrID ...uint64) *TransferRef {
	pCorr := uint64(0)
	if len(pendingCorrID) > 0 {
		pCorr = pendingCorrID[0]
	}
	ownCorr := pendingEventID
	if pCorr != 0 {
		ownCorr = pendingEventID*1000 + pCorr
	}
	def := &transferDef{
		id:        ids.DeriveTransferID(b.eventID, ownCorr, legType),
		pendingID: ids.DeriveTransferID(pendingEventID, pCorr, pendingLeg),
		flags:     types.TransferFlags{VoidPendingTransfer: true},
		ud:        userData(b.eventID, pendingEventID),
	}
	b.transfers = append(b.transfers, def)
	return &TransferRef{def: def}
}

// Build assembles the accumulated accounts and transfers into a Plan.
func (b *Builder) Build() Plan {
	accs := make([]types.Account, len(b.accounts))
	metas := make([]AccountMeta, len(b.accounts))
	for i, d := range b.accounts {
		accs[i] = types.Account{
			ID:     d.id,
			Ledger: d.ledger,
			Code:   d.code,
			Flags:  d.flags.ToUint16(),
		}
		metas[i] = AccountMeta{
			ID:       d.id,
			Name:     d.name,
			Code:     d.code,
			Ledger:   d.ledger,
			KeyParts: d.keyParts,
		}
	}
	trs := make([]types.Transfer, len(b.transfers))
	for i, d := range b.transfers {
		trs[i] = types.Transfer{
			ID:              d.id,
			DebitAccountID:  d.debitID,
			CreditAccountID: d.creditID,
			Amount:          d.amount,
			PendingID:       d.pendingID,
			Ledger:          d.ledger,
			Code:            d.code,
			Flags:           d.flags.ToUint16(),
			UserData128:     d.ud,
		}
	}
	return Plan{Accounts: accs, AccountMetas: metas, Transfers: trs}
}

func (b *Builder) resolveCorr(corrID []uint64) uint64 {
	if len(corrID) > 0 {
		return corrID[0]
	}
	return b.correlatedEventID
}

func (b *Builder) addTransfer(legType string, corrID uint64, flags types.TransferFlags) *TransferRef {
	def := &transferDef{
		id:    ids.DeriveTransferID(b.eventID, corrID, legType),
		flags: flags,
		ud:    userData(b.eventID, corrID),
	}
	b.transfers = append(b.transfers, def)
	return &TransferRef{def: def}
}
