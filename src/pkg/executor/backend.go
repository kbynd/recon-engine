// Package executor orchestrates end-to-end event execution across the compiled
// rules engine, LedgerBackend (TigerBeetle or Simulator), and corestore
// Repository while enforcing invariants I1–I7, CDC outbox emission, and
// durable TTL scheduling.
package executor

import (
	"sync"

	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/flows"
)

// LedgerBackend abstracts TigerBeetle so the Core Engine can execute against
// a real TigerBeetle cluster (pkg/tbbackend), a micro-batched backend
// (MicroBatcher), or the in-memory simulator (SimBackend).
type LedgerBackend interface {
	ApplyPlan(plan flows.Plan) error
	LookupAccounts(ids []types.Uint128) ([]types.Account, error)
	LookupTransfers(ids []types.Uint128) ([]types.Transfer, error)
}

// RawBatchBackend exposes TigerBeetle's native batch RPC primitives so
// MicroBatcher can coalesce concurrent callers' plans and lookups into single
// high-throughput TigerBeetle RPCs (up to 8,188 items/batch).
type RawBatchBackend interface {
	CreateAccountsRaw(accounts []types.Account) ([]types.AccountEventResult, error)
	CreateTransfersRaw(transfers []types.Transfer) ([]types.TransferEventResult, error)
	LookupAccountsRaw(ids []types.Uint128) ([]types.Account, error)
	LookupTransfersRaw(ids []types.Uint128) ([]types.Transfer, error)
}

// ValidationError indicates a permanent client/schema/pre-check rejection (HTTP 400 / NATS Term).
type ValidationError struct{ Err error }

func (e *ValidationError) Error() string { return e.Err.Error() }
func (e *ValidationError) Unwrap() error { return e.Err }

// ConflictError indicates a permanent TigerBeetle business-rule rejection
// (e.g., overbooking, over-refund, already posted/voided — HTTP 409 / NATS Term).
type ConflictError struct{ Err error }

func (e *ConflictError) Error() string { return e.Err.Error() }
func (e *ConflictError) Unwrap() error { return e.Err }

// PostCheckError indicates a post-execution invariant failed (e.g. I7 clearing non-zero).
type PostCheckError struct{ Err error }

func (e *PostCheckError) Error() string { return e.Err.Error() }
func (e *PostCheckError) Unwrap() error { return e.Err }

// SimBackend wraps engine.Simulator as a concurrency-safe LedgerBackend and
// RawBatchBackend.
type SimBackend struct {
	mu  sync.RWMutex
	sim *engine.Simulator
}

// NewSimBackend creates a concurrency-safe LedgerBackend backed by an in-memory TB Simulator.
func NewSimBackend(sim *engine.Simulator) *SimBackend {
	if sim == nil {
		sim = engine.NewSimulator()
	}
	return &SimBackend{sim: sim}
}

// Simulator returns the underlying simulator (for inspection in single-threaded tests).
func (b *SimBackend) Simulator() *engine.Simulator { return b.sim }

func (b *SimBackend) ApplyPlan(plan flows.Plan) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.sim.Apply(plan); err != nil {
		if IsTBBusinessError(err.Error()) {
			return &ConflictError{Err: err}
		}
		return err
	}
	return nil
}

func (b *SimBackend) LookupAccounts(ids []types.Uint128) ([]types.Account, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]types.Account, 0, len(ids))
	for _, id := range ids {
		if acc, ok := b.sim.Lookup(id); ok {
			out = append(out, acc)
		}
	}
	return out, nil
}

func (b *SimBackend) CreateAccountsRaw(accounts []types.Account) ([]types.AccountEventResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sim.CreateAccountsRaw(accounts), nil
}

func (b *SimBackend) CreateTransfersRaw(transfers []types.Transfer) ([]types.TransferEventResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sim.CreateTransfersRaw(transfers), nil
}

func (b *SimBackend) LookupAccountsRaw(ids []types.Uint128) ([]types.Account, error) {
	return b.LookupAccounts(ids)
}

func (b *SimBackend) LookupTransfers(ids []types.Uint128) ([]types.Transfer, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]types.Transfer, 0, len(ids))
	for _, id := range ids {
		if tr, ok := b.sim.LookupTransfer(id); ok {
			out = append(out, tr)
		}
	}
	return out, nil
}

func (b *SimBackend) LookupTransfersRaw(ids []types.Uint128) ([]types.Transfer, error) {
	return b.LookupTransfers(ids)
}

// IsTBBusinessError reports whether a TigerBeetle result string represents a
// permanent business-rule violation that will not succeed on retry.
func IsTBBusinessError(r string) bool {
	switch r {
	case "TransferExceedsCredits",
		"TransferExceedsDebits",
		"TransferPendingTransferNotFound",
		"TransferPendingTransferAlreadyPosted",
		"TransferPendingTransferAlreadyVoided",
		"TransferPendingTransferExpired",
		"TransferExceedsPendingTransferAmount",
		"TransferDebitAccountNotFound",
		"TransferCreditAccountNotFound":
		return true
	}
	return false
}
