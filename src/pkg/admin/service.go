// Package admin implements the Phase 5 (Option B) Runtime Configurator:
// versioned CUE spec validation, backward-compatibility diffing against the
// active ledger config, ephemeral TigerBeetle dry-run simulation, atomic live
// activation (Executor.SwapEngine), and an embedded Configurator UI.
package admin

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/spec"
)

// ErrBreakingConfigChange is returned when attempting to activate a config
// that mutates immutable TigerBeetle identifiers without explicit override.
var ErrBreakingConfigChange = errors.New("admin: breaking config changes detected — activation blocked")

// ValidateResponse is returned by Validate and SaveDraft.
type ValidateResponse struct {
	Valid       bool             `json:"valid"`
	Error       string           `json:"error,omitempty"`
	ContentHash string           `json:"content_hash,omitempty"`
	Spec        *spec.LedgerSpec `json:"spec,omitempty"`
	Diff        *spec.DiffReport `json:"diff,omitempty"`
	HasBreaking bool             `json:"has_breaking"`
}

// ScenarioOutcome reports the result of one simulated scenario.
type ScenarioOutcome struct {
	Name   string                `json:"name"`
	Passed bool                  `json:"passed"`
	Error  string                `json:"error,omitempty"`
	Steps  int                   `json:"steps"`
	Proofs []*engine.ProofResult `json:"proofs,omitempty"`
}

// SimulateResponse is returned by Simulate.
type SimulateResponse struct {
	Valid       bool              `json:"valid"`
	Error       string            `json:"error,omitempty"`
	ContentHash string            `json:"content_hash,omitempty"`
	Passed      int               `json:"passed"`
	Failed      int               `json:"failed"`
	Scenarios   []ScenarioOutcome `json:"scenarios,omitempty"`
}

// ActiveConfigResponse is returned by GetActive.
type ActiveConfigResponse struct {
	ContentHash string           `json:"content_hash"`
	CUESource   string           `json:"cue_source"`
	Spec        *spec.LedgerSpec `json:"spec"`
}

// Service manages versioned CUE ledger configurations for a live Executor.
type Service struct {
	tenantID string
	exec     *executor.Executor

	mu         sync.RWMutex
	activeHash string
	activeCUE  string
}

// NewService creates a Runtime Configurator service bound to exec.
func NewService(exec *executor.Executor) *Service {
	return &Service{tenantID: exec.Engine().TenantID(), exec: exec}
}

// Bootstrap records the startup CUE config as ACTIVE in corestore.Repository
// so version history, diffing, and the CUE Editor start from a real snapshot.
func (s *Service) Bootstrap(ctx context.Context, cueSource string, loaded *spec.LoadResult) error {
	cv := corestore.ConfigVersion{
		SpecName:      loaded.Spec.Name,
		Version:       loaded.Spec.Version,
		ContentHash:   loaded.ContentHash,
		CUESource:     cueSource,
		CanonicalJSON: loaded.CanonicalJSON,
		Status:        "DRAFT",
	}
	if _, err := s.exec.Repo().SaveConfigVersion(ctx, cv); err != nil {
		return fmt.Errorf("admin bootstrap save: %w", err)
	}
	if err := s.exec.Repo().ActivateConfigVersion(ctx, loaded.ContentHash); err != nil {
		return fmt.Errorf("admin bootstrap activate: %w", err)
	}
	s.mu.Lock()
	s.activeHash = loaded.ContentHash
	s.activeCUE = cueSource
	s.mu.Unlock()
	return nil
}

// GetActive returns the currently active compiled Spec, hash, and CUE source.
func (s *Service) GetActive() ActiveConfigResponse {
	s.mu.RLock()
	hash := s.activeHash
	cueSrc := s.activeCUE
	s.mu.RUnlock()
	return ActiveConfigResponse{
		ContentHash: hash,
		CUESource:   cueSrc,
		Spec:        s.exec.Engine().Spec(),
	}
}

// ListVersions returns all stored ConfigVersions for the active spec name.
func (s *Service) ListVersions(ctx context.Context) ([]corestore.ConfigVersion, error) {
	specName := s.exec.Engine().Spec().Name
	versions, err := s.exec.Repo().ListConfigVersions(ctx, specName)
	if err != nil {
		return nil, err
	}
	sort.Slice(versions, func(i, j int) bool { return versions[i].ID > versions[j].ID })
	return versions, nil
}

// Validate parses, statically verifies, compiles CEL rules, and diffs cueSource
// against the currently active spec without mutating any state.
func (s *Service) Validate(cueSource string) ValidateResponse {
	loaded, _, err := loadAndCompileString(s.tenantID, cueSource)
	if err != nil {
		return ValidateResponse{Valid: false, Error: err.Error()}
	}
	diff := spec.Diff(s.exec.Engine().Spec(), loaded.Spec)
	return ValidateResponse{
		Valid:       true,
		ContentHash: loaded.ContentHash,
		Spec:        loaded.Spec,
		Diff:        &diff,
		HasBreaking: diff.HasBreaking(),
	}
}

// Simulate compiles cueSource and executes all bundled scenarios + proofs
// against an isolated ephemeral TigerBeetle simulator (never touches live ledger).
func (s *Service) Simulate(cueSource string) SimulateResponse {
	loaded, eng, err := loadAndCompileString(s.tenantID, cueSource)
	if err != nil {
		return SimulateResponse{Valid: false, Error: err.Error()}
	}

	scNames := make([]string, 0, len(loaded.Spec.Scenarios))
	for name := range loaded.Spec.Scenarios {
		scNames = append(scNames, name)
	}
	sort.Strings(scNames)

	proofNames := make([]string, 0, len(loaded.Spec.Proofs))
	for name := range loaded.Spec.Proofs {
		proofNames = append(proofNames, name)
	}
	sort.Strings(proofNames)

	resp := SimulateResponse{
		Valid:       true,
		ContentHash: loaded.ContentHash,
		Scenarios:   make([]ScenarioOutcome, 0, len(scNames)),
	}

	for _, name := range scNames {
		sc := loaded.Spec.Scenarios[name]
		out := ScenarioOutcome{Name: name, Steps: len(sc.Steps), Passed: true}
		sim, err := engine.RunScenario(eng, name, sc)
		if err != nil {
			out.Passed = false
			out.Error = err.Error()
			resp.Failed++
			resp.Scenarios = append(resp.Scenarios, out)
			continue
		}
		bals, err := sim.AllBalancesByAccount(eng)
		if err != nil {
			out.Passed = false
			out.Error = err.Error()
			resp.Failed++
			resp.Scenarios = append(resp.Scenarios, out)
			continue
		}
		for _, pn := range proofNames {
			pr, err := eng.EvaluateProof(pn, bals)
			if err != nil {
				out.Passed = false
				out.Error = fmt.Sprintf("proof %s: %v", pn, err)
				break
			}
			out.Proofs = append(out.Proofs, pr)
			if !pr.Passed {
				out.Passed = false
				out.Error = fmt.Sprintf("proof %s failed", pn)
			}
		}
		if out.Passed {
			resp.Passed++
		} else {
			resp.Failed++
		}
		resp.Scenarios = append(resp.Scenarios, out)
	}

	return resp
}

// SaveDraft validates and saves cueSource as a DRAFT config version.
func (s *Service) SaveDraft(ctx context.Context, cueSource string) (corestore.ConfigVersion, ValidateResponse, error) {
	loaded, _, err := loadAndCompileString(s.tenantID, cueSource)
	if err != nil {
		return corestore.ConfigVersion{}, ValidateResponse{Valid: false, Error: err.Error()}, err
	}
	diff := spec.Diff(s.exec.Engine().Spec(), loaded.Spec)
	cv := corestore.ConfigVersion{
		SpecName:      loaded.Spec.Name,
		Version:       loaded.Spec.Version,
		ContentHash:   loaded.ContentHash,
		CUESource:     cueSource,
		CanonicalJSON: loaded.CanonicalJSON,
		Status:        "DRAFT",
	}
	id, err := s.exec.Repo().SaveConfigVersion(ctx, cv)
	if err != nil {
		return corestore.ConfigVersion{}, ValidateResponse{}, err
	}
	cv.ID = id
	return cv, ValidateResponse{
		Valid:       true,
		ContentHash: loaded.ContentHash,
		Spec:        loaded.Spec,
		Diff:        &diff,
		HasBreaking: diff.HasBreaking(),
	}, nil
}

// Activate validates, checks backward compatibility against the currently active
// spec, persists the config version, marks it ACTIVE, and atomically swaps the
// live Executor engine via SwapEngine.
func (s *Service) Activate(ctx context.Context, cueSource string, allowBreaking bool) (ValidateResponse, error) {
	loaded, eng, err := loadAndCompileString(s.tenantID, cueSource)
	if err != nil {
		return ValidateResponse{Valid: false, Error: err.Error()}, err
	}
	diff := spec.Diff(s.exec.Engine().Spec(), loaded.Spec)
	vr := ValidateResponse{
		Valid:       true,
		ContentHash: loaded.ContentHash,
		Spec:        loaded.Spec,
		Diff:        &diff,
		HasBreaking: diff.HasBreaking(),
	}
	if diff.HasBreaking() && !allowBreaking {
		vr.Error = ErrBreakingConfigChange.Error()
		return vr, ErrBreakingConfigChange
	}

	cv := corestore.ConfigVersion{
		SpecName:      loaded.Spec.Name,
		Version:       loaded.Spec.Version,
		ContentHash:   loaded.ContentHash,
		CUESource:     cueSource,
		CanonicalJSON: loaded.CanonicalJSON,
		Status:        "DRAFT",
	}
	if _, err := s.exec.Repo().SaveConfigVersion(ctx, cv); err != nil {
		return vr, err
	}
	if err := s.exec.Repo().ActivateConfigVersion(ctx, loaded.ContentHash); err != nil {
		return vr, err
	}

	// Atomically hot-swap the live compiled Engine!
	s.exec.SwapEngine(eng)
	s.mu.Lock()
	s.activeHash = loaded.ContentHash
	s.activeCUE = cueSource
	s.mu.Unlock()
	return vr, nil
}

// ActiveHash returns the content hash of the currently active config in memory.
func (s *Service) ActiveHash() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.activeHash
}

// SyncActive checks whether contentHash differs from the in-memory active config
// and, if so, compiles cueSource and atomically hot-swaps the Executor without
// rewriting Postgres. Used by Registry.SyncFromStore for multi-pod HA convergence.
func (s *Service) SyncActive(contentHash, cueSource string) (bool, error) {
	s.mu.RLock()
	if s.activeHash == contentHash {
		s.mu.RUnlock()
		return false, nil
	}
	s.mu.RUnlock()

	loaded, eng, err := loadAndCompileString(s.tenantID, cueSource)
	if err != nil {
		return false, err
	}
	s.exec.SwapEngine(eng)
	s.mu.Lock()
	s.activeHash = loaded.ContentHash
	s.activeCUE = cueSource
	s.mu.Unlock()
	return true, nil
}

func loadAndCompileString(tenantID, cueSource string) (*spec.LoadResult, *engine.Engine, error) {
	loaded, err := spec.LoadString(cueSource)
	if err != nil {
		return nil, nil, err
	}
	eng, err := engine.CompileForTenant(tenantID, loaded.Spec)
	if err != nil {
		return nil, nil, err
	}
	return loaded, eng, nil
}
