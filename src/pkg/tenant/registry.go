// Package tenant manages multiple isolated domain/tenant ledger runtimes
// inside one recon-engine process. Every tenant loads its own CUE domain pack,
// gets cryptographically isolated TigerBeetle account & transfer namespaces,
// tenant-scoped persistence, durable TTL scheduling, reconciliation, Option B
// live config hot-swapping, and an auto-generated Business Command REST API +
// OpenAPI 3.1 specification.
package tenant

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/travel-recon/recon/pkg/admin"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/recon"
	"github.com/travel-recon/recon/pkg/spec"
)

var tenantIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// Runtime holds all isolated components for a single tenant.
type Runtime struct {
	ID    string
	Exec  *executor.Executor
	Recon *recon.Runner
	Admin *admin.Service
	Sched *executor.Scheduler
}

// Summary is a lightweight overview returned by GET /v1/tenants.
type Summary struct {
	TenantID     string `json:"tenant_id"`
	SpecName     string `json:"spec_name"`
	SpecVersion  string `json:"spec_version"`
	ContentHash  string `json:"content_hash"`
	CommandCount int    `json:"command_count"`
	AccountCount int    `json:"account_count"`
	TableCount   int    `json:"table_count"`
	ProofCount   int    `json:"proof_count"`
}

// Registry stores and manages live tenant runtimes.
type Registry struct {
	backendFactory func(tenantID string) executor.LedgerBackend
	repoFactory    func(tenantID string) corestore.Repository
	schedPoll      time.Duration

	mu            sync.RWMutex
	tenants       map[string]*Runtime
	defaultTenant string
}

// NewRegistry creates a multi-tenant Registry.
// backendFactory and repoFactory may share a single TigerBeetle cluster and
// Postgres pool across tenants because Engine.CompileForTenant cryptographically
// isolates every TB ID and PostgresStore.ForTenant scopes every SQL query.
func NewRegistry(
	backendFactory func(tenantID string) executor.LedgerBackend,
	repoFactory func(tenantID string) corestore.Repository,
	schedPoll time.Duration,
) *Registry {
	if schedPoll <= 0 {
		schedPoll = 5 * time.Second
	}
	return &Registry{
		backendFactory: backendFactory,
		repoFactory:    repoFactory,
		schedPoll:      schedPoll,
		tenants:        make(map[string]*Runtime),
	}
}

// RegisterDir loads a CUE directory pack and registers it under tenantID.
func (r *Registry) RegisterDir(ctx context.Context, tenantID, dir string) (*Runtime, error) {
	cueSrc, err := spec.ReadDirSource(dir)
	if err != nil {
		return nil, err
	}
	return r.Register(ctx, tenantID, cueSrc)
}

// Register compiles cueSource into a tenant-scoped Engine and registers the
// tenant live (zero restart required).
func (r *Registry) Register(ctx context.Context, tenantID, cueSource string) (*Runtime, error) {
	if !tenantIDRe.MatchString(tenantID) {
		return nil, fmt.Errorf("invalid tenant_id %q (must match ^[a-z0-9][a-z0-9_-]{0,62}$)", tenantID)
	}

	loaded, err := spec.LoadString(cueSource)
	if err != nil {
		return nil, err
	}
	eng, err := engine.CompileForTenant(tenantID, loaded.Spec)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	if _, exists := r.tenants[tenantID]; exists {
		r.mu.Unlock()
		return nil, fmt.Errorf("tenant %q already registered (use /admin/configs/activate to update its config)", tenantID)
	}
	r.mu.Unlock()

	repo := r.repoFactory(tenantID)
	backend := r.backendFactory(tenantID)
	exec := executor.New(eng, backend, repo)
	reconRunner := recon.NewRunner(exec)
	adminSvc := admin.NewService(exec)
	if err := adminSvc.Bootstrap(ctx, cueSource, loaded); err != nil {
		return nil, fmt.Errorf("bootstrap tenant %q: %w", tenantID, err)
	}
	sched := executor.NewScheduler(exec, r.schedPoll)

	rt := &Runtime{
		ID:    tenantID,
		Exec:  exec,
		Recon: reconRunner,
		Admin: adminSvc,
		Sched: sched,
	}

	r.mu.Lock()
	r.tenants[tenantID] = rt
	if r.defaultTenant == "" {
		r.defaultTenant = tenantID
	}
	r.mu.Unlock()

	return rt, nil
}

// Get looks up a tenant Runtime by ID.
func (r *Registry) Get(tenantID string) (*Runtime, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rt, ok := r.tenants[tenantID]
	return rt, ok
}

// Default returns the default tenant (the first registered tenant).
func (r *Registry) Default() (*Runtime, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.defaultTenant == "" {
		return nil, false
	}
	rt, ok := r.tenants[r.defaultTenant]
	return rt, ok
}

// List returns sorted Summary entries for all registered tenants.
func (r *Registry) List() []Summary {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.tenants))
	for id := range r.tenants {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Summary, 0, len(ids))
	for _, id := range ids {
		rt := r.tenants[id]
		active := rt.Admin.GetActive()
		sp := active.Spec
		out = append(out, Summary{
			TenantID:     id,
			SpecName:     sp.Name,
			SpecVersion:  sp.Version,
			ContentHash:  active.ContentHash,
			CommandCount: len(sp.Flows),
			AccountCount: len(sp.Accounts),
			TableCount:   len(sp.Tables),
			ProofCount:   len(sp.Proofs),
		})
	}
	return out
}

// RunSchedulers polls all registered tenants' durable TTL schedulers until ctx
// is cancelled (Invariant I5 across all tenants, including newly onboarded ones).
func (r *Registry) RunSchedulers(ctx context.Context) {
	ticker := time.NewTicker(r.schedPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = r.ProcessAllDueSchedules(ctx, time.Now().UTC())
		}
	}
}

// ProcessAllDueSchedules runs ProcessDue on every registered tenant.
func (r *Registry) ProcessAllDueSchedules(ctx context.Context, now time.Time) (int, error) {
	r.mu.RLock()
	rts := make([]*Runtime, 0, len(r.tenants))
	for _, rt := range r.tenants {
		rts = append(rts, rt)
	}
	r.mu.RUnlock()

	total := 0
	for _, rt := range rts {
		n, err := rt.Sched.ProcessDue(ctx, now)
		if err != nil {
			return total, fmt.Errorf("tenant %q scheduler: %w", rt.ID, err)
		}
		total += n
	}
	return total, nil
}
