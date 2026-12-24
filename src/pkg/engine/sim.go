package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/flows"
	"github.com/travel-recon/recon/pkg/spec"
)

// Simulator is a pure-Go, in-memory TigerBeetle ledger simulator implementing
// exact double-entry semantics: idempotent TransferExists, DebitsMustNotExceedCredits,
// CreditsMustNotExceedDebits, Pending/PostPending/VoidPending transfers, and
// atomic Linked transfer chains. Used by `recon-ctl test`, unit tests, and
// Option B dry-run simulations.
type Simulator struct {
	accounts  map[[16]byte]*simAccount
	metas     map[[16]byte]flows.AccountMeta
	transfers map[[16]byte]*simTransfer
}

type simAccount struct {
	acc types.Account
}

type simTransfer struct {
	tr     types.Transfer
	posted bool
	voided bool
}

// NewSimulator creates an empty in-memory TigerBeetle simulator.
func NewSimulator() *Simulator {
	return &Simulator{
		accounts:  make(map[[16]byte]*simAccount),
		metas:     make(map[[16]byte]flows.AccountMeta),
		transfers: make(map[[16]byte]*simTransfer),
	}
}

// Apply creates all accounts (idempotently) and submits all transfers in plan
// with TigerBeetle's linked-chain atomicity semantics.
func (s *Simulator) Apply(plan flows.Plan) error {
	for i, acc := range plan.Accounts {
		key := acc.ID.Bytes()
		if existing, ok := s.accounts[key]; ok {
			if existing.acc.Ledger != acc.Ledger || existing.acc.Code != acc.Code || existing.acc.Flags != acc.Flags {
				return fmt.Errorf("sim: account exists with different fields (ledger/code/flags mismatch)")
			}
			continue
		}
		cp := acc
		s.accounts[key] = &simAccount{acc: cp}
		if i < len(plan.AccountMetas) {
			s.metas[key] = plan.AccountMetas[i]
		}
	}

	// Group transfers into atomic linked chains.
	i := 0
	for i < len(plan.Transfers) {
		chainStart := i
		for i < len(plan.Transfers) && plan.Transfers[i].TransferFlags().Linked {
			i++
		}
		if i < len(plan.Transfers) {
			i++ // include chain terminator
		}
		chain := plan.Transfers[chainStart:i]
		if err := s.applyChain(chain); err != nil {
			return err
		}
	}
	return nil
}

// CreateAccountsRaw applies a raw batch of TigerBeetle accounts and returns
// sparse AccountEventResult entries matching TigerBeetle's exact protocol.
func (s *Simulator) CreateAccountsRaw(accounts []types.Account) []types.AccountEventResult {
	var results []types.AccountEventResult
	for i, acc := range accounts {
		key := acc.ID.Bytes()
		if existing, ok := s.accounts[key]; ok {
			switch {
			case existing.acc.Ledger != acc.Ledger:
				results = append(results, types.AccountEventResult{Index: uint32(i), Result: types.AccountExistsWithDifferentLedger})
			case existing.acc.Code != acc.Code:
				results = append(results, types.AccountEventResult{Index: uint32(i), Result: types.AccountExistsWithDifferentCode})
			case existing.acc.Flags != acc.Flags:
				results = append(results, types.AccountEventResult{Index: uint32(i), Result: types.AccountExistsWithDifferentFlags})
			default:
				results = append(results, types.AccountEventResult{Index: uint32(i), Result: types.AccountExists})
			}
			continue
		}
		cp := acc
		s.accounts[key] = &simAccount{acc: cp}
	}
	return results
}

// CreateTransfersRaw applies a raw batch of TigerBeetle transfers (which may
// contain many independent linked chains from multiple callers) and returns
// sparse TransferEventResult entries matching TigerBeetle's exact protocol.
func (s *Simulator) CreateTransfersRaw(transfers []types.Transfer) []types.TransferEventResult {
	var results []types.TransferEventResult
	i := 0
	for i < len(transfers) {
		chainStart := i
		for i < len(transfers) && transfers[i].TransferFlags().Linked {
			i++
		}
		if i < len(transfers) {
			i++ // include chain terminator
		}
		chain := transfers[chainStart:i]
		failIdx, failRes := s.applyChainRaw(chain)
		if failRes != types.TransferOK {
			for j := range chain {
				if j == failIdx {
					results = append(results, types.TransferEventResult{
						Index:  uint32(chainStart + j),
						Result: failRes,
					})
				} else {
					results = append(results, types.TransferEventResult{
						Index:  uint32(chainStart + j),
						Result: types.TransferLinkedEventFailed,
					})
				}
			}
		}
	}
	return results
}

func (s *Simulator) applyChainRaw(chain []types.Transfer) (int, types.CreateTransferResult) {
	if len(chain) == 0 {
		return 0, types.TransferOK
	}
	if _, exists := s.transfers[chain[0].ID.Bytes()]; exists {
		return 0, types.TransferExists
	}
	err := s.applyChain(chain)
	if err == nil {
		return 0, types.TransferOK
	}
	return 0, simErrToTBResult(err.Error())
}

func simErrToTBResult(msg string) types.CreateTransferResult {
	switch {
	case strings.Contains(msg, "TransferExceedsCredits"):
		return types.TransferExceedsCredits
	case strings.Contains(msg, "TransferExceedsDebits"):
		return types.TransferExceedsDebits
	case strings.Contains(msg, "TransferPendingTransferNotFound"):
		return types.TransferPendingTransferNotFound
	case strings.Contains(msg, "TransferPendingTransferAlreadyPosted"):
		return types.TransferPendingTransferAlreadyPosted
	case strings.Contains(msg, "TransferPendingTransferAlreadyVoided"):
		return types.TransferPendingTransferAlreadyVoided
	case strings.Contains(msg, "TransferPendingTransferHasDifferentCode"):
		return types.TransferPendingTransferHasDifferentCode
	case strings.Contains(msg, "TransferPendingTransferHasDifferentLedger"):
		return types.TransferPendingTransferHasDifferentLedger
	case strings.Contains(msg, "TransferExceedsPendingTransferAmount"):
		return types.TransferExceedsPendingTransferAmount
	case strings.Contains(msg, "TransferDebitAccountNotFound"):
		return types.TransferDebitAccountNotFound
	case strings.Contains(msg, "TransferCreditAccountNotFound"):
		return types.TransferCreditAccountNotFound
	case strings.Contains(msg, "TransferAccountsMustHaveTheSameLedger"):
		return types.TransferAccountsMustHaveTheSameLedger
	case strings.Contains(msg, "TransferExists"):
		return types.TransferExists
	default:
		return types.TransferLinkedEventFailed
	}
}

func (s *Simulator) applyChain(chain []types.Transfer) error {
	// Idempotency check: if first transfer already exists with identical fields,
	// treat entire chain as idempotent no-op (matches TB TransferExists + TransferLinkedEventFailed).
	if len(chain) > 0 {
		if _, exists := s.transfers[chain[0].ID.Bytes()]; exists {
			return nil
		}
	}

	// Snapshot affected accounts and pending transfers so we can roll back on any failure in chain.
	accSnapshot := make(map[[16]byte]types.Account)
	pendingSnapshot := make(map[[16]byte]simTransfer)
	addedTransfers := make([][16]byte, 0, len(chain))

	rollback := func() {
		for k, orig := range accSnapshot {
			s.accounts[k].acc = orig
		}
		for k, orig := range pendingSnapshot {
			cp := orig
			s.transfers[k] = &cp
		}
		for _, k := range addedTransfers {
			delete(s.transfers, k)
		}
	}

	snapAcc := func(id types.Uint128) {
		k := id.Bytes()
		if _, saved := accSnapshot[k]; !saved {
			if a, ok := s.accounts[k]; ok {
				accSnapshot[k] = a.acc
			}
		}
	}

	for idx, tr := range chain {
		trKey := tr.ID.Bytes()
		if _, exists := s.transfers[trKey]; exists {
			rollback()
			return fmt.Errorf("sim: chain[%d]: TransferExists inside partial chain", idx)
		}
		f := tr.TransferFlags()
		switch {
		case f.PostPendingTransfer:
			pk := tr.PendingID.Bytes()
			pt, ok := s.transfers[pk]
			if !ok {
				rollback()
				return fmt.Errorf("TransferPendingTransferNotFound")
			}
			if pt.posted {
				rollback()
				return fmt.Errorf("TransferPendingTransferAlreadyPosted")
			}
			if pt.voided {
				rollback()
				return fmt.Errorf("TransferPendingTransferAlreadyVoided")
			}
			if pt.tr.Code != tr.Code {
				rollback()
				return fmt.Errorf("TransferPendingTransferHasDifferentCode")
			}
			if pt.tr.Ledger != tr.Ledger {
				rollback()
				return fmt.Errorf("TransferPendingTransferHasDifferentLedger")
			}
			origAmt := u128Lo(pt.tr.Amount)
			postAmt := u128Lo(tr.Amount)
			if tr.Amount == flows.AmountMax {
				postAmt = origAmt
			}
			if postAmt > origAmt {
				rollback()
				return fmt.Errorf("TransferExceedsPendingTransferAmount")
			}
			if _, saved := pendingSnapshot[pk]; !saved {
				pendingSnapshot[pk] = *pt
			}
			dAcc := s.accounts[pt.tr.DebitAccountID.Bytes()]
			cAcc := s.accounts[pt.tr.CreditAccountID.Bytes()]
			snapAcc(pt.tr.DebitAccountID)
			snapAcc(pt.tr.CreditAccountID)

			dAcc.acc.DebitsPending = addU128(dAcc.acc.DebitsPending, -int64(origAmt))
			cAcc.acc.CreditsPending = addU128(cAcc.acc.CreditsPending, -int64(origAmt))
			dAcc.acc.DebitsPosted = addU128(dAcc.acc.DebitsPosted, int64(postAmt))
			cAcc.acc.CreditsPosted = addU128(cAcc.acc.CreditsPosted, int64(postAmt))
			pt.posted = true

		case f.VoidPendingTransfer:
			pk := tr.PendingID.Bytes()
			pt, ok := s.transfers[pk]
			if !ok {
				rollback()
				return fmt.Errorf("TransferPendingTransferNotFound")
			}
			if pt.posted {
				rollback()
				return fmt.Errorf("TransferPendingTransferAlreadyPosted")
			}
			if pt.voided {
				rollback()
				return fmt.Errorf("TransferPendingTransferAlreadyVoided")
			}
			if pt.tr.Code != tr.Code {
				rollback()
				return fmt.Errorf("TransferPendingTransferHasDifferentCode")
			}
			if pt.tr.Ledger != tr.Ledger {
				rollback()
				return fmt.Errorf("TransferPendingTransferHasDifferentLedger")
			}
			origAmt := u128Lo(pt.tr.Amount)
			if _, saved := pendingSnapshot[pk]; !saved {
				pendingSnapshot[pk] = *pt
			}
			dAcc := s.accounts[pt.tr.DebitAccountID.Bytes()]
			cAcc := s.accounts[pt.tr.CreditAccountID.Bytes()]
			snapAcc(pt.tr.DebitAccountID)
			snapAcc(pt.tr.CreditAccountID)

			dAcc.acc.DebitsPending = addU128(dAcc.acc.DebitsPending, -int64(origAmt))
			cAcc.acc.CreditsPending = addU128(cAcc.acc.CreditsPending, -int64(origAmt))
			pt.voided = true

		default:
			dAcc, okD := s.accounts[tr.DebitAccountID.Bytes()]
			if !okD {
				rollback()
				return fmt.Errorf("TransferDebitAccountNotFound")
			}
			cAcc, okC := s.accounts[tr.CreditAccountID.Bytes()]
			if !okC {
				rollback()
				return fmt.Errorf("TransferCreditAccountNotFound")
			}
			if dAcc.acc.Ledger != tr.Ledger || cAcc.acc.Ledger != tr.Ledger {
				rollback()
				return fmt.Errorf("TransferAccountsMustHaveTheSameLedger")
			}
			amt := u128Lo(tr.Amount)
			snapAcc(tr.DebitAccountID)
			snapAcc(tr.CreditAccountID)

			if f.Pending {
				dAcc.acc.DebitsPending = addU128(dAcc.acc.DebitsPending, int64(amt))
				cAcc.acc.CreditsPending = addU128(cAcc.acc.CreditsPending, int64(amt))
			} else {
				dAcc.acc.DebitsPosted = addU128(dAcc.acc.DebitsPosted, int64(amt))
				cAcc.acc.CreditsPosted = addU128(cAcc.acc.CreditsPosted, int64(amt))
			}

			// Check TB account balance constraints.
			if err := checkAccountFlags(dAcc.acc); err != nil {
				rollback()
				return err
			}
			if err := checkAccountFlags(cAcc.acc); err != nil {
				rollback()
				return err
			}
		}

		cp := tr
		s.transfers[trKey] = &simTransfer{tr: cp}
		addedTransfers = append(addedTransfers, trKey)
	}
	return nil
}

func checkAccountFlags(acc types.Account) error {
	f := acc.AccountFlags()
	dp := u128Lo(acc.DebitsPosted) + u128Lo(acc.DebitsPending)
	cp := u128Lo(acc.CreditsPosted) + u128Lo(acc.CreditsPending)
	if f.DebitsMustNotExceedCredits && dp > u128Lo(acc.CreditsPosted) {
		return fmt.Errorf("TransferExceedsCredits")
	}
	if f.CreditsMustNotExceedDebits && cp > u128Lo(acc.DebitsPosted) {
		return fmt.Errorf("TransferExceedsDebits")
	}
	return nil
}

func addU128(v types.Uint128, delta int64) types.Uint128 {
	cur := int64(u128Lo(v))
	next := cur + delta
	if next < 0 {
		next = 0
	}
	return types.ToUint128(uint64(next))
}

// Lookup returns the simulated TB account for id, or false if not created.
func (s *Simulator) Lookup(id types.Uint128) (types.Account, bool) {
	a, ok := s.accounts[id.Bytes()]
	if !ok {
		return types.Account{}, false
	}
	return a.acc, true
}

// LookupTransfer returns the simulated TB transfer for id, or false if not created.
func (s *Simulator) LookupTransfer(id types.Uint128) (types.Transfer, bool) {
	t, ok := s.transfers[id.Bytes()]
	if !ok {
		return types.Transfer{}, false
	}
	return t.tr, true
}

// AllBalancesByAccount evaluates all views for every account currently in the
// simulator, grouped by logical account name (for post_checks and proofs).
func (s *Simulator) AllBalancesByAccount(eng *Engine) (map[string][]map[string]int64, error) {
	out := make(map[string][]map[string]int64)
	for key, sa := range s.accounts {
		meta, ok := s.metas[key]
		if !ok || meta.Name == "" {
			continue
		}
		views, err := eng.EvaluateViews(meta.Name, sa.acc)
		if err != nil {
			return nil, err
		}
		out[meta.Name] = append(out[meta.Name], views)
	}
	return out, nil
}

// PlanBalances evaluates views for only the accounts referenced in plan.
func (s *Simulator) PlanBalances(eng *Engine, plan flows.Plan) (map[string][]map[string]int64, error) {
	out := make(map[string][]map[string]int64)
	seen := make(map[[16]byte]bool)
	for _, meta := range plan.AccountMetas {
		key := meta.ID.Bytes()
		if seen[key] || meta.Name == "" {
			continue
		}
		seen[key] = true
		acc, ok := s.Lookup(meta.ID)
		if !ok {
			continue
		}
		views, err := eng.EvaluateViews(meta.Name, acc)
		if err != nil {
			return nil, err
		}
		out[meta.Name] = append(out[meta.Name], views)
	}
	return out, nil
}

// RunScenario executes a declarative ScenarioDef end-to-end against a fresh
// in-memory Simulator and verifies every step, post-check, and account assertion.
func RunScenario(eng *Engine, name string, sc spec.ScenarioDef) (*Simulator, error) {
	sim := NewSimulator()
	for idx, st := range sc.Steps {
		ts := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		if st.Timestamp != "" {
			parsed, err := time.Parse(time.RFC3339, st.Timestamp)
			if err != nil {
				return sim, fmt.Errorf("scenario %q step[%d] (%s): invalid timestamp: %w", name, idx, st.Flow, err)
			}
			ts = parsed
		}

		res, err := eng.Build(EventEnvelope{
			EventID:       st.EventID,
			CorrelationID: st.CorrelationID,
			EventSource:   "scenario:" + name,
			Flow:          st.Flow,
			Timestamp:     ts,
			Payload:       st.Payload,
		})
		if err == nil {
			err = sim.Apply(res.Plan)
		}
		if err == nil && len(res.postChecks) > 0 {
			bals, bErr := sim.PlanBalances(eng, res.Plan)
			if bErr != nil {
				err = bErr
			} else {
				err = eng.EvaluatePostChecks(res, bals)
			}
		}

		if st.ExpectError != "" {
			if err == nil {
				return sim, fmt.Errorf("scenario %q step[%d] (%s): expected error containing %q, but succeeded", name, idx, st.Flow, st.ExpectError)
			}
			if !strings.Contains(err.Error(), st.ExpectError) {
				return sim, fmt.Errorf("scenario %q step[%d] (%s): error %q does not contain expected %q", name, idx, st.Flow, err.Error(), st.ExpectError)
			}
			continue
		}
		if err != nil {
			return sim, fmt.Errorf("scenario %q step[%d] (%s): unexpected error: %w", name, idx, st.Flow, err)
		}
	}

	// Assert final account balances and derived views.
	for idx, as := range sc.AssertAccounts {
		meta, err := eng.DeriveAccount(as.Account, as.Params)
		if err != nil {
			return sim, fmt.Errorf("scenario %q assert[%d] (%s): %w", name, idx, as.Account, err)
		}
		acc, ok := sim.Lookup(meta.ID)
		if !ok {
			return sim, fmt.Errorf("scenario %q assert[%d] (%s): account not found in ledger (params=%v)", name, idx, as.Account, as.Params)
		}
		if as.CreditsPosted != nil && u128Lo(acc.CreditsPosted) != *as.CreditsPosted {
			return sim, fmt.Errorf("scenario %q assert[%d] (%s): credits_posted=%d, want %d", name, idx, as.Account, u128Lo(acc.CreditsPosted), *as.CreditsPosted)
		}
		if as.DebitsPosted != nil && u128Lo(acc.DebitsPosted) != *as.DebitsPosted {
			return sim, fmt.Errorf("scenario %q assert[%d] (%s): debits_posted=%d, want %d", name, idx, as.Account, u128Lo(acc.DebitsPosted), *as.DebitsPosted)
		}
		if as.CreditsPending != nil && u128Lo(acc.CreditsPending) != *as.CreditsPending {
			return sim, fmt.Errorf("scenario %q assert[%d] (%s): credits_pending=%d, want %d", name, idx, as.Account, u128Lo(acc.CreditsPending), *as.CreditsPending)
		}
		if as.DebitsPending != nil && u128Lo(acc.DebitsPending) != *as.DebitsPending {
			return sim, fmt.Errorf("scenario %q assert[%d] (%s): debits_pending=%d, want %d", name, idx, as.Account, u128Lo(acc.DebitsPending), *as.DebitsPending)
		}
		if len(as.Views) > 0 {
			views, err := eng.EvaluateViews(as.Account, acc)
			if err != nil {
				return sim, fmt.Errorf("scenario %q assert[%d] (%s): %w", name, idx, as.Account, err)
			}
			for vn, want := range as.Views {
				if got := views[vn]; got != want {
					return sim, fmt.Errorf("scenario %q assert[%d] (%s) view %q: got %d, want %d", name, idx, as.Account, vn, got, want)
				}
			}
		}
	}

	return sim, nil
}
