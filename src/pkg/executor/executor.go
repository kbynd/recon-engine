package executor

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/flows"
)

const maxKnownAccountsCache = 250_000

// ExecutorStats reports hot-path optimization counters.
type ExecutorStats struct {
	AccountCacheHits   int64 `json:"account_cache_hits"`
	AccountCacheMisses int64 `json:"account_cache_misses"`
}

// ExecutionResult is returned by Executor.Execute on success.
type ExecutionResult struct {
	EventID      uint64 `json:"event_id"`
	Flow         string `json:"flow"`
	TransferCnt  int    `json:"transfer_count"`
	Idempotent   bool   `json:"idempotent,omitempty"`
	ScheduledJob string `json:"scheduled_flow,omitempty"`
}

// Executor coordinates Engine compilation, Repository persistence, and
// LedgerBackend submission. It is safe for concurrent use and supports atomic
// engine hot-swapping for Option B runtime config activation.
type Executor struct {
	eng     atomic.Pointer[engine.Engine]
	backend LedgerBackend
	repo    corestore.Repository
	nowFn   func() time.Time

	knownAccounts    atomic.Pointer[sync.Map] // map[[16]byte]struct{}
	knownCount       atomic.Int64
	accountCacheHits atomic.Int64
	accountCacheMiss atomic.Int64
}

// New creates an Executor wired to eng, backend, and repo.
func New(eng *engine.Engine, backend LedgerBackend, repo corestore.Repository) *Executor {
	ex := &Executor{
		backend: backend,
		repo:    repo,
		nowFn:   func() time.Time { return time.Now().UTC() },
	}
	ex.eng.Store(eng)
	ex.knownAccounts.Store(&sync.Map{})
	return ex
}

// Stats returns live executor cache metrics.
func (e *Executor) Stats() ExecutorStats {
	return ExecutorStats{
		AccountCacheHits:   e.accountCacheHits.Load(),
		AccountCacheMisses: e.accountCacheMiss.Load(),
	}
}

// Engine returns the currently active compiled Engine.
func (e *Executor) Engine() *engine.Engine { return e.eng.Load() }

// SwapEngine atomically replaces the active Engine (Option B live activation).
func (e *Executor) SwapEngine(next *engine.Engine) { e.eng.Store(next) }

// Backend returns the underlying LedgerBackend.
func (e *Executor) Backend() LedgerBackend { return e.backend }

// Repo returns the underlying Repository.
func (e *Executor) Repo() corestore.Repository { return e.repo }

// Execute runs the full invariant-preserving lifecycle for one EventEnvelope:
//  1. Idempotency check against ledger_events (I6: never mutate COMMITTED row)
//  2. Validate payload + pre-checks + build Plan via Engine (I3, I4/P3)
//  3. Persist PENDING ledger_events row (preserving source event_id — I2)
//     and register all accounts in tb_account_map BEFORE TB submission (I1)
//  4. Apply Plan to LedgerBackend (TB / Simulator)
//  5. Evaluate post_checks (e.g. I7 SettlementClearing == 0, Gateway == 0)
//  6. Atomically commit ledger_events -> COMMITTED, insert tb_cdc_outbox rows,
//     enqueue scheduled_actions (I5), and cancel settled pending schedules.
func (e *Executor) Execute(ctx context.Context, env engine.EventEnvelope) (*ExecutionResult, error) {
	eng := e.Engine()
	if env.EventID == 0 {
		return nil, &ValidationError{Err: errors.New("event_id must be non-zero (Invariant I2)")}
	}
	if env.CorrelationID == 0 {
		env.CorrelationID = env.EventID
	}
	if env.EventSource == "" {
		env.EventSource = "core-api"
	}
	if env.Timestamp.IsZero() {
		env.Timestamp = e.nowFn()
	}

	// 1. Idempotency fast-path (preserves I6 immutability) + timestamp pinning
	// so retries of a PENDING event across midnight UTC derive identical TB IDs.
	existing, err := e.repo.GetLedgerEvent(ctx, env.EventID)
	if err != nil {
		return nil, fmt.Errorf("lookup ledger_event %d: %w", env.EventID, err)
	}
	if existing != nil {
		if existing.Status == "COMMITTED" {
			return &ExecutionResult{
				EventID:     env.EventID,
				Flow:        existing.FlowName,
				TransferCnt: len(existing.TBTransferIDs),
				Idempotent:  true,
			}, nil
		}
		if !existing.EventTimestamp.IsZero() {
			env.Timestamp = existing.EventTimestamp
		}
	}

	// 2. Compile & pre-check via rules engine (I3, I4/P3).
	buildRes, err := eng.Build(env)
	if err != nil {
		return nil, &ValidationError{Err: err}
	}

	// 3. Persist PENDING event (I2) + register accounts in tb_account_map BEFORE TB (I1).
	if err := e.repo.UpsertPendingEvent(ctx, corestore.LedgerEvent{
		EventID:        env.EventID,
		CorrelationID:  env.CorrelationID,
		EventSource:    env.EventSource,
		FlowName:       buildRes.FlowName,
		Opcode:         buildRes.Opcode,
		Payload:        env.Payload,
		EventTimestamp: env.Timestamp,
	}); err != nil {
		if errors.Is(err, corestore.ErrImmutableCommittedEvent) {
			return e.idempotentResult(ctx, env.EventID, buildRes)
		}
		return nil, fmt.Errorf("persist pending event %d: %w", env.EventID, err)
	}

	// Filter out accounts already registered in both tb_account_map and TB.
	// Preserves Invariant I1: accounts are only cached AFTER both UpsertAccountMap
	// and ApplyPlan succeed.
	cache := e.knownAccounts.Load()
	unseenMetas := make([]flows.AccountMeta, 0, len(buildRes.Plan.AccountMetas))
	unseenAccounts := make([]types.Account, 0, len(buildRes.Plan.Accounts))
	for _, m := range buildRes.Plan.AccountMetas {
		if _, known := cache.Load(m.ID.Bytes()); known {
			e.accountCacheHits.Add(1)
			continue
		}
		e.accountCacheMiss.Add(1)
		unseenMetas = append(unseenMetas, m)
	}
	for _, a := range buildRes.Plan.Accounts {
		if _, known := cache.Load(a.ID.Bytes()); known {
			continue
		}
		unseenAccounts = append(unseenAccounts, a)
	}

	if len(unseenMetas) > 0 {
		if err := e.repo.UpsertAccountMap(ctx, unseenMetas); err != nil {
			_ = e.repo.FailEvent(ctx, env.EventID, "tb_account_map: "+err.Error())
			return nil, fmt.Errorf("upsert tb_account_map: %w", err)
		}
	}

	// 4. Submit to TigerBeetle / MicroBatcher / Simulator (only unseen accounts + all transfers).
	submitPlan := flows.Plan{
		Accounts:     unseenAccounts,
		AccountMetas: unseenMetas,
		Transfers:    buildRes.Plan.Transfers,
	}
	if err := e.backend.ApplyPlan(submitPlan); err != nil {
		_ = e.repo.FailEvent(ctx, env.EventID, err.Error())
		return nil, err
	}

	// Mark newly registered accounts in cache now that both DB and TB confirmed them.
	if len(unseenAccounts) > 0 {
		if e.knownCount.Load() >= maxKnownAccountsCache {
			fresh := &sync.Map{}
			e.knownAccounts.Store(fresh)
			e.knownCount.Store(0)
			cache = fresh
		}
		for _, a := range unseenAccounts {
			if _, loaded := cache.LoadOrStore(a.ID.Bytes(), struct{}{}); !loaded {
				e.knownCount.Add(1)
			}
		}
	}

	// 5. Evaluate post_checks against fresh balances (I7, P4, gateway clearing).
	if err := e.runPostChecks(eng, buildRes); err != nil {
		_ = e.repo.FailEvent(ctx, env.EventID, err.Error())
		return nil, &PostCheckError{Err: err}
	}

	// 6. Atomically commit event, CDC outbox, durable schedule (I5), and cancel settled timers.
	return e.commitBuildResult(ctx, env, buildRes)
}

func (e *Executor) commitBuildResult(ctx context.Context, env engine.EventEnvelope, buildRes *engine.BuildResult) (*ExecutionResult, error) {
	transferIDs := make([][]byte, 0, len(buildRes.Plan.Transfers))
	outbox := make([]corestore.OutboxEntry, 0, len(buildRes.Plan.Transfers))
	var cancelSources []uint64

	for _, tr := range buildRes.Plan.Transfers {
		tid := tr.ID.Bytes()
		did := tr.DebitAccountID.Bytes()
		cid := tr.CreditAccountID.Bytes()
		ud := tr.UserData128.Bytes()

		transferIDs = append(transferIDs, tid[:])
		outbox = append(outbox, corestore.OutboxEntry{
			EventID:         env.EventID,
			FlowName:        buildRes.FlowName,
			TBTransferID:    tid[:],
			Ledger:          tr.Ledger,
			Amount:          u128Lo(tr.Amount),
			DebitAccountID:  did[:],
			CreditAccountID: cid[:],
			TransferCode:    tr.Code,
			UserData128:     ud[:],
			Payload:         env.Payload,
		})

		// If this transfer posts or voids a pending hold, cancel the hold's scheduled auto-void.
		tf := tr.TransferFlags()
		if tf.PostPendingTransfer || tf.VoidPendingTransfer {
			if srcID := binary.LittleEndian.Uint64(ud[8:16]); srcID != 0 {
				cancelSources = append(cancelSources, srcID)
			}
		}
	}

	var schedRow *corestore.ScheduledActionRow
	schedFlow := ""
	if buildRes.Scheduled != nil {
		schedFlow = buildRes.Scheduled.Flow
		baseTime := env.Timestamp
		if baseTime.IsZero() {
			baseTime = e.nowFn()
		}
		schedRow = &corestore.ScheduledActionRow{
			SourceEventID: env.EventID,
			TargetFlow:    buildRes.Scheduled.Flow,
			Payload:       buildRes.Scheduled.Payload,
			FireAt:        baseTime.Add(buildRes.Scheduled.After),
		}
	}

	if err := e.repo.CommitEvent(ctx, env.EventID, transferIDs, outbox, schedRow, cancelSources); err != nil {
		if errors.Is(err, corestore.ErrImmutableCommittedEvent) {
			return e.idempotentResult(ctx, env.EventID, buildRes)
		}
		return nil, fmt.Errorf("commit event %d: %w", env.EventID, err)
	}

	return &ExecutionResult{
		EventID:      env.EventID,
		Flow:         buildRes.FlowName,
		TransferCnt:  len(buildRes.Plan.Transfers),
		ScheduledJob: schedFlow,
	}, nil
}

func (e *Executor) idempotentResult(ctx context.Context, eventID uint64, buildRes *engine.BuildResult) (*ExecutionResult, error) {
	existing, err := e.repo.GetLedgerEvent(ctx, eventID)
	if err == nil && existing != nil && existing.Status == "COMMITTED" {
		return &ExecutionResult{
			EventID:     eventID,
			Flow:        existing.FlowName,
			TransferCnt: len(existing.TBTransferIDs),
			Idempotent:  true,
		}, nil
	}
	return &ExecutionResult{
		EventID:     eventID,
		Flow:        buildRes.FlowName,
		TransferCnt: len(buildRes.Plan.Transfers),
		Idempotent:  true,
	}, nil
}

// ExecuteBatch orders envelopes into dependency-safe passes (standard loads ->
// pending holds -> post/void pending) and executes each pass concurrently
// (with strict pass-to-pass barriers) so MicroBatcher coalesces entire NATS /
// batch waves into single TigerBeetle RPCs while preserving invariants I1–I7.
func (e *Executor) ExecuteBatch(ctx context.Context, envs []engine.EventEnvelope) []error {
	type indexed struct {
		idx  int
		env  engine.EventEnvelope
		pass int
	}
	eng := e.Engine()
	var buckets [4][]indexed
	for i, env := range envs {
		p := classifyPass(eng, env.Flow)
		buckets[p] = append(buckets[p], indexed{idx: i, env: env, pass: p})
	}
	errs := make([]error, len(envs))
	const maxConcurrency = 256
	for pass := 1; pass <= 3; pass++ {
		items := buckets[pass]
		if len(items) == 0 {
			continue
		}
		if len(items) == 1 {
			_, errs[items[0].idx] = e.Execute(ctx, items[0].env)
			continue
		}
		sem := make(chan struct{}, maxConcurrency)
		var wg sync.WaitGroup
		for _, item := range items {
			wg.Add(1)
			sem <- struct{}{}
			go func(it indexed) {
				defer wg.Done()
				defer func() { <-sem }()
				_, errs[it.idx] = e.Execute(ctx, it.env)
			}(item)
		}
		wg.Wait()
	}
	return errs
}

// QueryAccount derives the TB account ID from accountName + params, fetches
// its live balance from LedgerBackend, and evaluates all CUE-defined views.
func (e *Executor) QueryAccount(accountName string, params map[string]string) (flows.AccountMeta, map[string]int64, bool, error) {
	eng := e.Engine()
	meta, err := eng.DeriveAccount(accountName, params)
	if err != nil {
		return flows.AccountMeta{}, nil, false, &ValidationError{Err: err}
	}
	accs, err := e.backend.LookupAccounts([]types.Uint128{meta.ID})
	if err != nil {
		return meta, nil, false, err
	}
	if len(accs) == 0 {
		// Account not yet created in TB: return zeroed views.
		views, vErr := eng.EvaluateViews(accountName, types.Account{})
		return meta, views, false, vErr
	}
	views, err := eng.EvaluateViews(accountName, accs[0])
	return meta, views, true, err
}

func (e *Executor) runPostChecks(eng *engine.Engine, res *engine.BuildResult) error {
	fd, ok := eng.Spec().Flows[res.FlowName]
	if !ok || len(fd.PostChecks) == 0 {
		return nil
	}
	if len(res.Plan.AccountMetas) == 0 {
		return eng.EvaluatePostChecks(res, map[string][]map[string]int64{})
	}
	needed := eng.PostCheckAccounts(res.FlowName)
	ids := make([]types.Uint128, 0, len(res.Plan.AccountMetas))
	metaByID := make(map[[16]byte]flows.AccountMeta, len(res.Plan.AccountMetas))
	for _, m := range res.Plan.AccountMetas {
		if needed != nil {
			if _, want := needed[m.Name]; !want {
				continue
			}
		}
		k := m.ID.Bytes()
		if _, seen := metaByID[k]; !seen {
			metaByID[k] = m
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return eng.EvaluatePostChecks(res, map[string][]map[string]int64{})
	}
	accs, err := e.backend.LookupAccounts(ids)
	if err != nil {
		return fmt.Errorf("post_check lookup accounts: %w", err)
	}
	balances := make(map[string][]map[string]int64, len(accs))
	for _, acc := range accs {
		meta, ok := metaByID[acc.ID.Bytes()]
		if !ok || meta.Name == "" {
			continue
		}
		views, err := eng.EvaluateViews(meta.Name, acc)
		if err != nil {
			return err
		}
		balances[meta.Name] = append(balances[meta.Name], views)
	}
	return eng.EvaluatePostChecks(res, balances)
}

func classifyPass(eng *engine.Engine, flowName string) int {
	fd, ok := eng.Spec().Flows[flowName]
	if !ok {
		return 1
	}
	for _, tr := range fd.Transfers {
		switch tr.EffectiveMode() {
		case "post_pending", "void_pending":
			return 3
		case "pending":
			return 2
		}
	}
	return 1
}

func u128Lo(v types.Uint128) uint64 {
	b := v.Bytes()
	return binary.LittleEndian.Uint64(b[0:8])
}
