// Package recon implements the domain-agnostic Reconciliation & Proof Runner
// (P1 external comparison, P2/P4/P5 structural proofs, Invariant I8 blocking
// gate, and forward exception resolution preserving Invariant I6).
package recon

import (
	"context"
	"fmt"
	"sort"

	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/flows"
)

// ExternalRecord represents one external counterparty ground-truth record
// (e.g., vendor allotment/booking count, bank statement wire total) to compare
// against live TigerBeetle account views (Proof P1).
type ExternalRecord struct {
	Account  string            `json:"account"`
	Params   map[string]string `json:"params"`
	Expected map[string]int64  `json:"expected"` // view/field name -> expected value
}

// SessionRequest triggers a reconciliation session.
type SessionRequest struct {
	SessionRef  string           `json:"session_ref"`
	Scope       string           `json:"scope"` // "reconciliation_session" | "settlement" | "period_close" | "all"
	TriggeredBy string           `json:"triggered_by"`
	Records     []ExternalRecord `json:"records,omitempty"`
}

// SessionOutcome summarizes the completed (or blocked) reconciliation session.
type SessionOutcome struct {
	Session    *corestore.ReconciliationSession   `json:"session"`
	Proofs     []*engine.ProofResult              `json:"proofs"`
	Exceptions []corestore.ReconciliationException `json:"exceptions"`
}

// ResolutionRequest resolves an OPEN reconciliation exception.
type ResolutionRequest struct {
	Status          string                `json:"status"` // CORRECTED | VENDOR_ERROR | WRITTEN_OFF
	Notes           string                `json:"notes,omitempty"`
	CorrectionEvent *engine.EventEnvelope `json:"correction_event,omitempty"` // required when Status == "CORRECTED"
}

// Runner executes reconciliation sessions and exception resolutions.
type Runner struct {
	exec *executor.Executor
}

// NewRunner creates a Reconciliation Runner backed by exec.
func NewRunner(exec *executor.Executor) *Runner {
	return &Runner{exec: exec}
}

// RunSession runs P1 external comparisons and all matching CUE proofs.
// Invariant I8: if ANY blocking proof fails, the session is marked FAILED
// (never COMPLETED) and an error is returned alongside the SessionOutcome.
func (r *Runner) RunSession(ctx context.Context, req SessionRequest) (*SessionOutcome, error) {
	if req.SessionRef == "" {
		return nil, fmt.Errorf("recon: session_ref is required")
	}
	if req.Scope == "" {
		req.Scope = "all"
	}
	if req.TriggeredBy == "" {
		req.TriggeredBy = "system"
	}

	repo := r.exec.Repo()
	eng := r.exec.Engine()

	sessID, err := repo.CreateReconciliationSession(ctx, corestore.ReconciliationSession{
		SessionRef:  req.SessionRef,
		Scope:       req.Scope,
		TriggeredBy: req.TriggeredBy,
	})
	if err != nil {
		return nil, fmt.Errorf("recon: create session: %w", err)
	}

	// 1. Load ONLY the account types referenced by scoped proofs (avoiding scanning
	// high-cardinality per-booking accounts like CustomerCollected), plus any
	// specific accounts requested by external P1 records.
	type filteredAccountStore interface {
		ListAccountMapByNames(ctx context.Context, names []string) ([]flows.AccountMeta, error)
	}
	proofAccNames := eng.ProofAccounts(req.Scope)
	var metas []flows.AccountMeta
	if proofAccNames == nil {
		metas, err = repo.ListAccountMap(ctx)
	} else if len(proofAccNames) > 0 {
		if fs, ok := repo.(filteredAccountStore); ok {
			metas, err = fs.ListAccountMapByNames(ctx, proofAccNames)
		} else {
			all, lErr := repo.ListAccountMap(ctx)
			err = lErr
			if err == nil {
				want := make(map[string]struct{}, len(proofAccNames))
				for _, n := range proofAccNames {
					want[n] = struct{}{}
				}
				for _, m := range all {
					if _, ok := want[m.Name]; ok {
						metas = append(metas, m)
					}
				}
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("recon: list tb_account_map: %w", err)
	}

	ids := make([]types.Uint128, 0, len(metas)+len(req.Records))
	metaByID := make(map[[16]byte]flows.AccountMeta, len(metas)+len(req.Records))
	for _, m := range metas {
		k := m.ID.Bytes()
		if _, seen := metaByID[k]; !seen {
			ids = append(ids, m.ID)
			metaByID[k] = m
		}
	}
	// Ensure every external P1 record's target TB account is also fetched even if
	// its account type wasn't referenced by a proof.
	extMetas := make([]flows.AccountMeta, len(req.Records))
	for i, rec := range req.Records {
		meta, dErr := eng.DeriveAccount(rec.Account, rec.Params)
		if dErr != nil {
			return nil, fmt.Errorf("recon: external record %s: %w", rec.Account, dErr)
		}
		extMetas[i] = meta
		k := meta.ID.Bytes()
		if _, seen := metaByID[k]; !seen {
			ids = append(ids, meta.ID)
			metaByID[k] = meta
		}
	}

	accs, err := r.exec.Backend().LookupAccounts(ids)
	if err != nil {
		return nil, fmt.Errorf("recon: lookup TB accounts: %w", err)
	}

	accByID := make(map[[16]byte]types.Account, len(accs))
	balancesByName := make(map[string][]map[string]int64)
	for _, acc := range accs {
		k := acc.ID.Bytes()
		accByID[k] = acc
		meta, ok := metaByID[k]
		if !ok || meta.Name == "" {
			continue
		}
		views, err := eng.EvaluateViews(meta.Name, acc)
		if err != nil {
			return nil, fmt.Errorf("recon: evaluate views for %s: %w", meta.Name, err)
		}
		balancesByName[meta.Name] = append(balancesByName[meta.Name], views)
	}

	// 2. P1: Compare external records against live TB views.
	matched := 0
	var createdExceptions []corestore.ReconciliationException
	for i, rec := range req.Records {
		meta := extMetas[i]
		tbAcc := accByID[meta.ID.Bytes()] // zero Account if not yet created
		actual, err := eng.EvaluateViews(rec.Account, tbAcc)
		if err != nil {
			return nil, fmt.Errorf("recon: evaluate external record %s: %w", rec.Account, err)
		}

		deltas := make(map[string]int64)
		actualSubset := make(map[string]int64, len(rec.Expected))
		for field, expVal := range rec.Expected {
			actVal := actual[field]
			actualSubset[field] = actVal
			if d := actVal - expVal; d != 0 {
				deltas[field] = d
			}
		}

		if len(deltas) == 0 {
			matched++
			continue
		}

		rawID := meta.ID.Bytes()
		exc := corestore.ReconciliationException{
			SessionID:      sessID,
			AccountName:    rec.Account,
			TBAccountID:    rawID[:],
			KeyParts:       meta.KeyParts,
			ExpectedValues: rec.Expected,
			ActualValues:   actualSubset,
			Deltas:         deltas,
		}
		excID, err := repo.InsertReconciliationException(ctx, exc)
		if err != nil {
			return nil, fmt.Errorf("recon: insert exception: %w", err)
		}
		exc.ID = excID
		exc.ResolutionStatus = "OPEN"
		createdExceptions = append(createdExceptions, exc)
	}

	// 3. Evaluate all CUE proofs matching Scope (P2, P4, P5, ...).
	proofNames := make([]string, 0, len(eng.Spec().Proofs))
	for name, pdef := range eng.Spec().Proofs {
		if req.Scope == "all" || pdef.Scope == req.Scope {
			proofNames = append(proofNames, name)
		}
	}
	sort.Strings(proofNames)

	var proofResults []*engine.ProofResult
	proofMap := make(map[string]any, len(proofNames))
	blockingOK := true

	for _, pn := range proofNames {
		pr, err := eng.EvaluateProof(pn, balancesByName)
		if err != nil {
			return nil, fmt.Errorf("recon: evaluate proof %s: %w", pn, err)
		}
		proofResults = append(proofResults, pr)
		proofMap[pn] = pr
		if pr.Blocking && !pr.Passed {
			blockingOK = false
		}
	}

	// 4. Invariant I8: blocking proof failure prevents COMPLETED status.
	status := "COMPLETED"
	if !blockingOK {
		status = "FAILED"
	}

	finalSess := corestore.ReconciliationSession{
		ID:               sessID,
		SessionRef:       req.SessionRef,
		Scope:            req.Scope,
		TriggeredBy:      req.TriggeredBy,
		Status:           status,
		TotalAccounts:    len(req.Records),
		Matched:          matched,
		Exceptions:       len(createdExceptions),
		ProofResults:     proofMap,
		BlockingProofsOK: blockingOK,
	}
	if err := repo.FinishReconciliationSession(ctx, finalSess); err != nil {
		return nil, fmt.Errorf("recon: finish session: %w", err)
	}
	stored, _ := repo.GetReconciliationSession(ctx, sessID)
	outcome := &SessionOutcome{
		Session:    stored,
		Proofs:     proofResults,
		Exceptions: createdExceptions,
	}
	if !blockingOK {
		return outcome, corestore.ErrBlockingProofFailed
	}
	return outcome, nil
}

// ResolveException resolves an OPEN reconciliation exception. When Status is
// "CORRECTED", it submits the caller's forward correcting event (e.g. T7
// InventoryCorrection) through the Executor — preserving Invariant I6.
func (r *Runner) ResolveException(ctx context.Context, exceptionID int64, req ResolutionRequest) error {
	switch req.Status {
	case "CORRECTED", "VENDOR_ERROR", "WRITTEN_OFF":
	default:
		return fmt.Errorf("recon: invalid resolution status %q", req.Status)
	}

	exc, err := r.exec.Repo().GetReconciliationException(ctx, exceptionID)
	if err != nil {
		return err
	}
	if exc == nil {
		return corestore.ErrNotFound
	}
	if exc.ResolutionStatus != "OPEN" {
		return fmt.Errorf("recon: exception %d is already %s", exceptionID, exc.ResolutionStatus)
	}

	var correctingID *uint64
	if req.Status == "CORRECTED" {
		if req.CorrectionEvent == nil {
			return fmt.Errorf("recon: correction_event is required when status is CORRECTED")
		}
		res, err := r.exec.Execute(ctx, *req.CorrectionEvent)
		if err != nil {
			return fmt.Errorf("recon: execute correction event: %w", err)
		}
		id := res.EventID
		correctingID = &id
	}

	return r.exec.Repo().ResolveReconciliationException(ctx, exceptionID, req.Status, correctingID, req.Notes)
}
