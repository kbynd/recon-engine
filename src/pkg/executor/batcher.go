package executor

import (
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/flows"
)

// TBMaxBatch is TigerBeetle's safe maximum batch size per RPC (8,190 hard limit;
// 8,188 is divisible by 4 and leaves safety headroom).
const TBMaxBatch = 8188

// BatcherConfig tunes TigerBeetle micro-batching latency vs. throughput.
type BatcherConfig struct {
	// MaxBatchTransfers caps transfers per CreateTransfers RPC (default 4096, max 8188).
	MaxBatchTransfers int
	// MaxBatchAccounts caps accounts per CreateAccounts RPC (default 4096, max 8188).
	MaxBatchAccounts int
	// FlushWindow is the max wait time to coalesce concurrent callers into a
	// batch before flushing (default 1ms). Set 0 for opportunistic drain only.
	FlushWindow time.Duration
	// LookupWindow is the max wait time to coalesce concurrent LookupAccounts
	// calls (default min(FlushWindow, 500µs)).
	LookupWindow time.Duration
	// QueueCapacity is the bounded channel capacity (default 16384).
	QueueCapacity int
}

// DefaultBatcherConfig returns production-ready micro-batching defaults.
func DefaultBatcherConfig() BatcherConfig {
	return BatcherConfig{
		MaxBatchTransfers: 4096,
		MaxBatchAccounts:  4096,
		FlushWindow:       1 * time.Millisecond,
		LookupWindow:      500 * time.Microsecond,
		QueueCapacity:     16384,
	}
}

// BatcherStats exposes live micro-batcher efficiency metrics.
type BatcherStats struct {
	WriteBatches       int64   `json:"write_batches"`
	AccountBatches     int64   `json:"account_batches"`
	PlansCoalesced     int64   `json:"plans_coalesced"`
	AccountsSubmitted  int64   `json:"accounts_submitted"`
	AccountsDeduped    int64   `json:"accounts_deduped"`
	TransfersSubmitted int64   `json:"transfers_submitted"`
	MaxBatchTransfers  int64   `json:"max_batch_transfers"`
	AvgBatchPlans      float64 `json:"avg_batch_plans"`
	AvgBatchTransfers  float64 `json:"avg_batch_transfers"`
	AvgFlushMicros     float64 `json:"avg_flush_micros"`
	LookupBatches      int64   `json:"lookup_batches"`
	LookupsCoalesced   int64   `json:"lookups_coalesced"`
	LookupIDsSubmitted int64   `json:"lookup_ids_submitted"`
	LookupIDsDeduped   int64   `json:"lookup_ids_deduped"`
}

type writeReq struct {
	plan flows.Plan
	done chan error
}

type lookupReq struct {
	ids  []types.Uint128
	done chan lookupResp
}

type lookupResp struct {
	accs []types.Account
	err  error
}

// MicroBatcher wraps any RawBatchBackend (real TigerBeetle or SimBackend) with
// a unified group-commit batcher that maximizes batch fill per TigerBeetle
// consensus fsync while preserving:
//   - Linked-chain atomicity (a caller's plan is never split across batches)
//   - Per-caller error isolation (caller A's ConflictError never aborts caller B)
//   - Idempotent AccountExists / TransferExists / TransferLinkedEventFailed handling
//   - Account deduplication within each write batch and ID deduplication on reads
type MicroBatcher struct {
	raw RawBatchBackend
	cfg BatcherConfig

	writeCh  chan writeReq
	lookupCh chan lookupReq
	stopCh   chan struct{}
	once     sync.Once
	wg       sync.WaitGroup

	writeBatches       atomic.Int64
	accountBatches     atomic.Int64
	plansCoalesced     atomic.Int64
	accountsSubmitted  atomic.Int64
	accountsDeduped    atomic.Int64
	transfersSubmitted atomic.Int64
	maxBatchTransfers  atomic.Int64
	totalFlushNanos    atomic.Int64
	lookupBatches      atomic.Int64
	lookupsCoalesced   atomic.Int64
	lookupIDsSubmitted atomic.Int64
	lookupIDsDeduped   atomic.Int64
}

// NewMicroBatcher starts a background group-commit micro-batcher wrapping raw.
// Call Close() during shutdown to flush any in-flight batches cleanly.
func NewMicroBatcher(raw RawBatchBackend, cfg BatcherConfig) *MicroBatcher {
	if cfg.MaxBatchTransfers <= 0 || cfg.MaxBatchTransfers > TBMaxBatch {
		cfg.MaxBatchTransfers = 4096
	}
	if cfg.MaxBatchAccounts <= 0 || cfg.MaxBatchAccounts > TBMaxBatch {
		cfg.MaxBatchAccounts = 4096
	}
	if cfg.FlushWindow < 0 {
		cfg.FlushWindow = 1 * time.Millisecond
	}
	if cfg.LookupWindow < 0 {
		cfg.LookupWindow = cfg.FlushWindow
	}
	if cfg.LookupWindow > cfg.FlushWindow && cfg.FlushWindow > 0 {
		cfg.LookupWindow = cfg.FlushWindow
	}
	if cfg.QueueCapacity <= 0 {
		cfg.QueueCapacity = 16384
	}

	b := &MicroBatcher{
		raw:      raw,
		cfg:      cfg,
		writeCh:  make(chan writeReq, cfg.QueueCapacity),
		lookupCh: make(chan lookupReq, cfg.QueueCapacity),
		stopCh:   make(chan struct{}),
	}
	b.wg.Add(2)
	go b.writeLoop()
	go b.lookupLoop()
	return b
}

// Close stops background workers after draining pending work.
func (b *MicroBatcher) Close() {
	b.once.Do(func() {
		close(b.stopCh)
	})
	b.wg.Wait()
}

// Stats returns a point-in-time snapshot of micro-batcher throughput & coalescing metrics.
func (b *MicroBatcher) Stats() BatcherStats {
	wb := b.writeBatches.Load()
	pc := b.plansCoalesced.Load()
	ts := b.transfersSubmitted.Load()
	fn := b.totalFlushNanos.Load()
	st := BatcherStats{
		WriteBatches:       wb,
		AccountBatches:     b.accountBatches.Load(),
		PlansCoalesced:     pc,
		AccountsSubmitted:  b.accountsSubmitted.Load(),
		AccountsDeduped:    b.accountsDeduped.Load(),
		TransfersSubmitted: ts,
		MaxBatchTransfers:  b.maxBatchTransfers.Load(),
		LookupBatches:      b.lookupBatches.Load(),
		LookupsCoalesced:   b.lookupsCoalesced.Load(),
		LookupIDsSubmitted: b.lookupIDsSubmitted.Load(),
		LookupIDsDeduped:   b.lookupIDsDeduped.Load(),
	}
	if wb > 0 {
		st.AvgBatchPlans = float64(pc) / float64(wb)
		st.AvgBatchTransfers = float64(ts) / float64(wb)
		st.AvgFlushMicros = float64(fn) / float64(wb) / 1000.0
	}
	return st
}

// ApplyPlan implements LedgerBackend by coalescing concurrent callers into
// group-committed TigerBeetle batches.
func (b *MicroBatcher) ApplyPlan(plan flows.Plan) error {
	if len(plan.Accounts) == 0 && len(plan.Transfers) == 0 {
		return nil
	}
	if len(plan.Accounts) > b.cfg.MaxBatchAccounts || len(plan.Transfers) > b.cfg.MaxBatchTransfers {
		return b.applyOversized(plan)
	}
	req := writeReq{
		plan: plan,
		done: make(chan error, 1),
	}
	select {
	case b.writeCh <- req:
	case <-b.stopCh:
		return fmt.Errorf("micro-batcher closed")
	}
	return <-req.done
}

// LookupAccounts implements LedgerBackend by coalescing concurrent account reads.
func (b *MicroBatcher) LookupAccounts(ids []types.Uint128) ([]types.Account, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > TBMaxBatch {
		return b.lookupOversized(ids)
	}
	req := lookupReq{
		ids:  ids,
		done: make(chan lookupResp, 1),
	}
	select {
	case b.lookupCh <- req:
	case <-b.stopCh:
		return nil, fmt.Errorf("micro-batcher closed")
	}
	resp := <-req.done
	return resp.accs, resp.err
}

// LookupTransfers implements LedgerBackend (used by PendingSweeper to check
// whether a stranded PENDING event already committed in TigerBeetle).
func (b *MicroBatcher) LookupTransfers(ids []types.Uint128) ([]types.Transfer, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]types.Transfer, 0, len(ids))
	for i := 0; i < len(ids); i += TBMaxBatch {
		end := min(i+TBMaxBatch, len(ids))
		chunk, err := b.raw.LookupTransfersRaw(ids[i:end])
		if err != nil {
			return nil, fmt.Errorf("tb LookupTransfers: %w", err)
		}
		out = append(out, chunk...)
	}
	return out, nil
}

func (b *MicroBatcher) writeLoop() {
	defer b.wg.Done()

	var pending []writeReq
	var carry *writeReq
	var timer *time.Timer
	var timerC <-chan time.Time

	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerC = nil
		}
	}

	for {
		var first writeReq
		if carry != nil {
			first = *carry
			carry = nil
		} else {
			select {
			case req := <-b.writeCh:
				first = req
			case <-b.stopCh:
				b.drainAndFlushWritesOnClose()
				return
			}
		}

		pending = append(pending[:0], first)
		accCount := len(first.plan.Accounts)
		trCount := len(first.plan.Transfers)

	drainNow:
		for accCount < b.cfg.MaxBatchAccounts && trCount < b.cfg.MaxBatchTransfers {
			select {
			case req := <-b.writeCh:
				if accCount+len(req.plan.Accounts) > b.cfg.MaxBatchAccounts ||
					trCount+len(req.plan.Transfers) > b.cfg.MaxBatchTransfers {
					cp := req
					carry = &cp
					break drainNow
				}
				pending = append(pending, req)
				accCount += len(req.plan.Accounts)
				trCount += len(req.plan.Transfers)
			default:
				break drainNow
			}
		}

		if carry == nil && b.cfg.FlushWindow > 0 &&
			accCount < b.cfg.MaxBatchAccounts && trCount < b.cfg.MaxBatchTransfers {
			timer = time.NewTimer(b.cfg.FlushWindow)
			timerC = timer.C
		waitWindow:
			for accCount < b.cfg.MaxBatchAccounts && trCount < b.cfg.MaxBatchTransfers {
				select {
				case req := <-b.writeCh:
					if accCount+len(req.plan.Accounts) > b.cfg.MaxBatchAccounts ||
						trCount+len(req.plan.Transfers) > b.cfg.MaxBatchTransfers {
						cp := req
						carry = &cp
						break waitWindow
					}
					pending = append(pending, req)
					accCount += len(req.plan.Accounts)
					trCount += len(req.plan.Transfers)
				case <-timerC:
					break waitWindow
				case <-b.stopCh:
					break waitWindow
				}
			}
			stopTimer()
		}

		b.flushWriteBatch(pending)
	}
}

func (b *MicroBatcher) drainAndFlushWritesOnClose() {
	var pending []writeReq
	accCount, trCount := 0, 0
	for {
		select {
		case req := <-b.writeCh:
			if len(pending) > 0 && (accCount+len(req.plan.Accounts) > b.cfg.MaxBatchAccounts ||
				trCount+len(req.plan.Transfers) > b.cfg.MaxBatchTransfers) {
				b.flushWriteBatch(pending)
				pending = pending[:0]
				accCount, trCount = 0, 0
			}
			pending = append(pending, req)
			accCount += len(req.plan.Accounts)
			trCount += len(req.plan.Transfers)
		default:
			if len(pending) > 0 {
				b.flushWriteBatch(pending)
			}
			return
		}
	}
}

func (b *MicroBatcher) flushWriteBatch(reqs []writeReq) {
	start := time.Now()
	n := len(reqs)
	errs := make([]error, n)

	// Phase A: Deduplicate & create unseen accounts across the entire batch.
	accIdxByID := make(map[[16]byte]int, n*2)
	var mergedAccounts []types.Account
	var accWaiters [][]int
	totalRawAccs := 0

	for reqIdx, req := range reqs {
		for _, acc := range req.plan.Accounts {
			totalRawAccs++
			k := acc.ID.Bytes()
			if idx, seen := accIdxByID[k]; seen {
				accWaiters[idx] = append(accWaiters[idx], reqIdx)
				continue
			}
			idx := len(mergedAccounts)
			accIdxByID[k] = idx
			mergedAccounts = append(mergedAccounts, acc)
			accWaiters = append(accWaiters, []int{reqIdx})
		}
	}

	if len(mergedAccounts) > 0 {
		b.accountBatches.Add(1)
		accResults, err := b.raw.CreateAccountsRaw(mergedAccounts)
		if err != nil {
			wrapped := fmt.Errorf("tb CreateAccounts: %w", err)
			for i := range reqs {
				if len(reqs[i].plan.Accounts) > 0 {
					errs[i] = wrapped
				}
			}
		} else {
			for _, r := range accResults {
				if r.Result == types.AccountExists || r.Result == types.AccountOK {
					continue
				}
				idx := int(r.Index)
				if idx < 0 || idx >= len(accWaiters) {
					continue
				}
				accErr := fmt.Errorf("tb CreateAccount[%d]: %s", idx, r.Result)
				for _, reqIdx := range accWaiters[idx] {
					if errs[reqIdx] == nil {
						errs[reqIdx] = accErr
					}
				}
			}
		}
	}

	// Phase B: Merge & submit transfers for all callers whose accounts succeeded.
	type callerSlice struct {
		reqIdx int
		start  int
		end    int
	}
	slices := make([]callerSlice, 0, n)
	totalTrs := 0
	for i, req := range reqs {
		if errs[i] != nil || len(req.plan.Transfers) == 0 {
			continue
		}
		totalTrs += len(req.plan.Transfers)
	}
	mergedTransfers := make([]types.Transfer, 0, totalTrs)
	for i, req := range reqs {
		if errs[i] != nil || len(req.plan.Transfers) == 0 {
			continue
		}
		st := len(mergedTransfers)
		mergedTransfers = append(mergedTransfers, req.plan.Transfers...)
		slices = append(slices, callerSlice{
			reqIdx: i,
			start:  st,
			end:    len(mergedTransfers),
		})
	}

	if len(mergedTransfers) > 0 {
		trResults, err := b.raw.CreateTransfersRaw(mergedTransfers)
		if err != nil {
			wrapped := fmt.Errorf("tb CreateTransfers: %w", err)
			for _, cs := range slices {
				errs[cs.reqIdx] = wrapped
			}
		} else if len(trResults) > 0 {
			for _, r := range trResults {
				if r.Result == types.TransferOK ||
					r.Result == types.TransferExists ||
					r.Result == types.TransferLinkedEventFailed {
					continue
				}
				trIdx := int(r.Index)
				pos := sort.Search(len(slices), func(k int) bool {
					return slices[k].end > trIdx
				})
				if pos >= len(slices) {
					continue
				}
				cs := slices[pos]
				if errs[cs.reqIdx] != nil {
					continue
				}
				localIdx := trIdx - cs.start
				msg := fmt.Errorf("tb CreateTransfer[%d]: %s", localIdx, r.Result)
				if IsTBBusinessError(r.Result.String()) {
					errs[cs.reqIdx] = &ConflictError{Err: msg}
				} else {
					errs[cs.reqIdx] = msg
				}
			}
		}
	}

	for i, req := range reqs {
		req.done <- errs[i]
	}

	elapsed := time.Since(start).Nanoseconds()
	b.writeBatches.Add(1)
	b.plansCoalesced.Add(int64(n))
	b.accountsSubmitted.Add(int64(len(mergedAccounts)))
	b.accountsDeduped.Add(int64(totalRawAccs - len(mergedAccounts)))
	b.transfersSubmitted.Add(int64(len(mergedTransfers)))
	b.totalFlushNanos.Add(elapsed)
	updateMax(&b.maxBatchTransfers, int64(len(mergedTransfers)))
}

func (b *MicroBatcher) lookupLoop() {
	defer b.wg.Done()

	var pending []lookupReq
	var carry *lookupReq
	var timer *time.Timer
	var timerC <-chan time.Time

	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerC = nil
		}
	}

	for {
		var first lookupReq
		if carry != nil {
			first = *carry
			carry = nil
		} else {
			select {
			case req := <-b.lookupCh:
				first = req
			case <-b.stopCh:
				return
			}
		}

		pending = append(pending[:0], first)
		idCount := len(first.ids)

	drainNow:
		for idCount < TBMaxBatch {
			select {
			case req := <-b.lookupCh:
				if idCount+len(req.ids) > TBMaxBatch {
					cp := req
					carry = &cp
					break drainNow
				}
				pending = append(pending, req)
				idCount += len(req.ids)
			default:
				break drainNow
			}
		}

		if carry == nil && b.cfg.LookupWindow > 0 && idCount < TBMaxBatch {
			timer = time.NewTimer(b.cfg.LookupWindow)
			timerC = timer.C
		waitWindow:
			for idCount < TBMaxBatch {
				select {
				case req := <-b.lookupCh:
					if idCount+len(req.ids) > TBMaxBatch {
						cp := req
						carry = &cp
						break waitWindow
					}
					pending = append(pending, req)
					idCount += len(req.ids)
				case <-timerC:
					break waitWindow
				case <-b.stopCh:
					break waitWindow
				}
			}
			stopTimer()
		}

		b.flushLookupBatch(pending)
	}
}

func (b *MicroBatcher) flushLookupBatch(reqs []lookupReq) {
	seen := make(map[[16]byte]struct{}, len(reqs)*2)
	uniqueIDs := make([]types.Uint128, 0, len(reqs)*2)
	totalRaw := 0
	for _, req := range reqs {
		for _, id := range req.ids {
			totalRaw++
			k := id.Bytes()
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				uniqueIDs = append(uniqueIDs, id)
			}
		}
	}

	accs, err := b.raw.LookupAccountsRaw(uniqueIDs)
	if err != nil {
		wrapped := fmt.Errorf("tb LookupAccounts: %w", err)
		for _, req := range reqs {
			req.done <- lookupResp{err: wrapped}
		}
		return
	}

	byID := make(map[[16]byte]types.Account, len(accs))
	for _, a := range accs {
		byID[a.ID.Bytes()] = a
	}

	for _, req := range reqs {
		out := make([]types.Account, 0, len(req.ids))
		for _, id := range req.ids {
			if a, ok := byID[id.Bytes()]; ok {
				out = append(out, a)
			}
		}
		req.done <- lookupResp{accs: out}
	}

	b.lookupBatches.Add(1)
	b.lookupsCoalesced.Add(int64(len(reqs)))
	b.lookupIDsSubmitted.Add(int64(len(uniqueIDs)))
	b.lookupIDsDeduped.Add(int64(totalRaw - len(uniqueIDs)))
}

func (b *MicroBatcher) applyOversized(plan flows.Plan) error {
	for i := 0; i < len(plan.Accounts); i += TBMaxBatch {
		end := min(i+TBMaxBatch, len(plan.Accounts))
		errs, err := b.raw.CreateAccountsRaw(plan.Accounts[i:end])
		if err != nil {
			return fmt.Errorf("tb CreateAccounts: %w", err)
		}
		for _, r := range errs {
			if r.Result != types.AccountExists && r.Result != types.AccountOK {
				return fmt.Errorf("tb CreateAccount[%d]: %s", r.Index, r.Result)
			}
		}
	}
	for i := 0; i < len(plan.Transfers); i += TBMaxBatch {
		end := min(i+TBMaxBatch, len(plan.Transfers))
		errs, err := b.raw.CreateTransfersRaw(plan.Transfers[i:end])
		if err != nil {
			return fmt.Errorf("tb CreateTransfers: %w", err)
		}
		for _, r := range errs {
			if r.Result == types.TransferOK || r.Result == types.TransferExists || r.Result == types.TransferLinkedEventFailed {
				continue
			}
			msg := fmt.Errorf("tb CreateTransfer[%d]: %s", r.Index, r.Result)
			if IsTBBusinessError(r.Result.String()) {
				return &ConflictError{Err: msg}
			}
			return msg
		}
	}
	return nil
}

func (b *MicroBatcher) lookupOversized(ids []types.Uint128) ([]types.Account, error) {
	out := make([]types.Account, 0, len(ids))
	for i := 0; i < len(ids); i += TBMaxBatch {
		end := min(i+TBMaxBatch, len(ids))
		chunk, err := b.raw.LookupAccountsRaw(ids[i:end])
		if err != nil {
			return nil, fmt.Errorf("tb LookupAccounts: %w", err)
		}
		out = append(out, chunk...)
	}
	return out, nil
}

func updateMax(target *atomic.Int64, val int64) {
	for {
		cur := target.Load()
		if val <= cur {
			return
		}
		if target.CompareAndSwap(cur, val) {
			return
		}
	}
}
