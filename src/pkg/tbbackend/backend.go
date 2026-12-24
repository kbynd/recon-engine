// Package tbbackend wraps the CGO TigerBeetle Go client as an
// executor.LedgerBackend. Keeping it in its own package allows pkg/executor,
// pkg/recon, pkg/coreapi, and pkg/coreworker to remain 100% pure Go (no CGO).
package tbbackend

import (
	"fmt"

	tigerbeetle_go "github.com/tigerbeetle/tigerbeetle-go"
	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/flows"
)

const tbMaxBatch = 8188 // multiple of 4, safely under TB's 8190 hard limit

// Backend wraps a real tigerbeetle_go.Client as executor.LedgerBackend.
type Backend struct {
	client tigerbeetle_go.Client
}

// New wraps client as an executor.LedgerBackend (and executor.RawBatchBackend).
func New(client tigerbeetle_go.Client) *Backend {
	return &Backend{client: client}
}

// CreateAccountsRaw implements executor.RawBatchBackend.
func (b *Backend) CreateAccountsRaw(accounts []types.Account) ([]types.AccountEventResult, error) {
	return b.client.CreateAccounts(accounts)
}

// CreateTransfersRaw implements executor.RawBatchBackend.
func (b *Backend) CreateTransfersRaw(transfers []types.Transfer) ([]types.TransferEventResult, error) {
	return b.client.CreateTransfers(transfers)
}

// LookupAccountsRaw implements executor.RawBatchBackend.
func (b *Backend) LookupAccountsRaw(ids []types.Uint128) ([]types.Account, error) {
	return b.client.LookupAccounts(ids)
}

// LookupTransfersRaw implements executor.RawBatchBackend.
func (b *Backend) LookupTransfersRaw(ids []types.Uint128) ([]types.Transfer, error) {
	return b.client.LookupTransfers(ids)
}

func (b *Backend) ApplyPlan(plan flows.Plan) error {
	for i := 0; i < len(plan.Accounts); i += tbMaxBatch {
		end := min(i+tbMaxBatch, len(plan.Accounts))
		errs, err := b.client.CreateAccounts(plan.Accounts[i:end])
		if err != nil {
			return fmt.Errorf("tb CreateAccounts: %w", err)
		}
		for _, r := range errs {
			if r.Result != types.AccountExists {
				return fmt.Errorf("tb CreateAccount[%d]: %s", r.Index, r.Result)
			}
		}
	}
	for i := 0; i < len(plan.Transfers); i += tbMaxBatch {
		end := min(i+tbMaxBatch, len(plan.Transfers))
		errs, err := b.client.CreateTransfers(plan.Transfers[i:end])
		if err != nil {
			return fmt.Errorf("tb CreateTransfers: %w", err)
		}
		for _, r := range errs {
			switch r.Result {
			case types.TransferExists, types.TransferLinkedEventFailed:
				continue
			default:
				msg := fmt.Errorf("tb CreateTransfer[%d]: %s", r.Index, r.Result)
				if executor.IsTBBusinessError(r.Result.String()) {
					return &executor.ConflictError{Err: msg}
				}
				return msg
			}
		}
	}
	return nil
}

func (b *Backend) LookupAccounts(ids []types.Uint128) ([]types.Account, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]types.Account, 0, len(ids))
	for i := 0; i < len(ids); i += tbMaxBatch {
		end := min(i+tbMaxBatch, len(ids))
		chunk, err := b.client.LookupAccounts(ids[i:end])
		if err != nil {
			return nil, fmt.Errorf("tb LookupAccounts: %w", err)
		}
		out = append(out, chunk...)
	}
	return out, nil
}

func (b *Backend) LookupTransfers(ids []types.Uint128) ([]types.Transfer, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]types.Transfer, 0, len(ids))
	for i := 0; i < len(ids); i += tbMaxBatch {
		end := min(i+tbMaxBatch, len(ids))
		chunk, err := b.client.LookupTransfers(ids[i:end])
		if err != nil {
			return nil, fmt.Errorf("tb LookupTransfers: %w", err)
		}
		out = append(out, chunk...)
	}
	return out, nil
}
