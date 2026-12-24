package executor_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/spec"
)

// faultRepo wraps a Repository and injects failures at CommitEvent or UpsertAccountMap
// to deterministically simulate crashes in Crash Window A and Crash Window B.
type faultRepo struct {
	corestore.Repository
	failCommitOnce atomic.Bool
	failCommitErr  error
}

func (f *faultRepo) CommitEvent(ctx context.Context, eventID uint64, transferIDs [][]byte, outbox []corestore.OutboxEntry, sched *corestore.ScheduledActionRow, cancelSourceEventIDs []uint64) error {
	if f.failCommitOnce.CompareAndSwap(true, false) {
		return f.failCommitErr
	}
	return f.Repository.CommitEvent(ctx, eventID, transferIDs, outbox, sched, cancelSourceEventIDs)
}

func newRecoveryHarness(t *testing.T) (*executor.Executor, *faultRepo, *executor.SimBackend) {
	t.Helper()
	loaded, err := spec.LoadDir("../../../configs/travel")
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	eng, err := engine.CompileForTenant("recovery-test", loaded.Spec)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	sim := executor.NewSimBackend(engine.NewSimulator())
	repo := &faultRepo{
		Repository:    corestore.NewMemoryStore(),
		failCommitErr: errors.New("simulated Postgres connection lost after TB commit"),
	}
	exec := executor.New(eng, sim, repo)

	// Seed 10 rooms of allotment.
	if _, err := exec.Execute(context.Background(), engine.EventEnvelope{
		EventID: 1,
		Flow:    "AllotmentLoaded",
		Payload: map[string]any{
			"vendor_id": "V1", "business_date": "2026-10-01", "hotel_code": "H1", "room_type": "DLX", "rooms": 10, "contract_id": "C1",
		},
	}); err != nil {
		t.Fatalf("seed allotment: %v", err)
	}
	return exec, repo, sim
}

// TestCrashWindowB_CallerRetryHealsWithoutDoublePosting proves that if Postgres
// fails AFTER TigerBeetle commits, retrying with the same event_id hits
// TransferExists in TB (no double-charge) and commits 1x outbox + 1x schedule.
func TestCrashWindowB_CallerRetryHealsWithoutDoublePosting(t *testing.T) {
	exec, repo, _ := newRecoveryHarness(t)
	ctx := context.Background()

	repo.failCommitOnce.Store(true)
	env := engine.EventEnvelope{
		EventID:   100,
		Flow:      "BookingPaid",
		Timestamp: time.Date(2026, 10, 1, 23, 59, 55, 0, time.UTC),
		Payload: map[string]any{
			"booking_ref": "BK-WINB-1", "legal_market": "US", "vendor_id": "V1", "vendor_currency": "INR",
			"correlated_event_id": 100,
			"gross_collected": 12000, "vendor_cost_sell": 10000, "markup_amount": 1500, "tax_amount": 500,
			"vendor_cost": 830000,
			// Intentionally omit booking_date so it derives from env.Timestamp (2026-10-01)!
		},
	}

	// Attempt 1: TB commits all 5 FX legs, then Postgres CommitEvent fails!
	if _, err := exec.Execute(ctx, env); err == nil {
		t.Fatalf("expected simulated CommitEvent error")
	}

	ev, _ := repo.GetLedgerEvent(ctx, 100)
	if ev == nil || ev.Status != "PENDING" {
		t.Fatalf("expected PENDING row after Window B crash, got %+v", ev)
	}
	outboxBefore, _ := repo.ListUnpublishedOutbox(ctx, 100)
	// Only event 1 (AllotmentLoaded, 2 transfers) should be in outbox so far.
	if len(outboxBefore) != 2 {
		t.Fatalf("expected 2 outbox rows before recovery, got %d", len(outboxBefore))
	}

	// Attempt 2: Retry crosses midnight UTC (2026-10-02 00:00:05Z)!
	// Timestamp pinning must reuse 2026-10-01 so deterministic TB IDs match identically!
	retryEnv := env
	retryEnv.Timestamp = time.Date(2026, 10, 2, 0, 0, 5, 0, time.UTC)
	res, err := exec.Execute(ctx, retryEnv)
	if err != nil {
		t.Fatalf("retry after Window B crash failed: %v", err)
	}
	if res.TransferCnt != 5 {
		t.Fatalf("expected 5 transfers, got %d", res.TransferCnt)
	}

	ev, _ = repo.GetLedgerEvent(ctx, 100)
	if ev.Status != "COMMITTED" {
		t.Fatalf("expected COMMITTED after retry, got %s", ev.Status)
	}

	// Verify exact 1x posting in TB (not 2x!) and exact 1x outbox (2 + 5 = 7 rows).
	_, views, exists, err := exec.QueryAccount("VendorPayable", map[string]string{
		"vendor_id": "V1", "vendor_currency": "INR", "booking_date": "2026-10-01",
	})
	if err != nil || !exists {
		t.Fatalf("QueryAccount VendorPayable: err=%v exists=%v", err, exists)
	}
	if views["net_balance"] != 830000 {
		t.Fatalf("DOUBLE-POSTING BUG: expected VendorPayable net_balance=830000, got %v", views)
	}
	outboxAfter, _ := repo.ListUnpublishedOutbox(ctx, 100)
	if len(outboxAfter) != 7 {
		t.Fatalf("expected exactly 7 outbox rows (2 seed + 5 FX), got %d", len(outboxAfter))
	}
}

// TestCrashWindowB_PendingSweeperAutoHealsHoldAndRestoresTTL proves that even if
// the caller NEVER retries after a Window B crash on InventoryHeld, PendingSweeper
// detects the committed TB transfer, heals Postgres to COMMITTED + 1x outbox +
// 1x scheduled_actions, and Scheduler later auto-voids the expired hold!
func TestCrashWindowB_PendingSweeperAutoHealsHoldAndRestoresTTL(t *testing.T) {
	exec, repo, _ := newRecoveryHarness(t)
	ctx := context.Background()

	repo.failCommitOnce.Store(true)
	holdTime := time.Now().UTC().Add(-20 * time.Minute) // already past 15m TTL once healed
	_, err := exec.Execute(ctx, engine.EventEnvelope{
		EventID:   200,
		Flow:      "InventoryHeld",
		Timestamp: holdTime,
		Payload: map[string]any{
			"booking_ref": "BK-SWEEP-1", "vendor_id": "V1", "business_date": "2026-10-01",
			"hotel_code": "H1", "room_type": "DLX", "room_count": 3,
		},
	})
	if err == nil {
		t.Fatalf("expected simulated CommitEvent crash")
	}

	// Verify rooms are held in TB (available=7, on_hold=3) while Postgres has NO schedule!
	_, views, _, _ := exec.QueryAccount("VendorInventory", map[string]string{
		"vendor_id": "V1", "business_date": "2026-10-01", "hotel_code": "H1", "room_type": "DLX",
	})
	if views["available"] != 7 || views["on_hold"] != 3 {
		t.Fatalf("expected available=7 on_hold=3 in TB, got %v", views)
	}
	schedsBefore, _ := repo.ListScheduledActions(ctx)
	if len(schedsBefore) != 0 {
		t.Fatalf("expected 0 scheduled actions before sweeper, got %d", len(schedsBefore))
	}

	// Run PendingSweeper (caller NEVER retried!).
	sweeper := executor.NewPendingSweeper(exec, time.Second, 0)
	st, err := sweeper.Sweep(ctx, time.Now().UTC().Add(time.Minute))
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if st.Healed != 1 || st.Failed != 0 || st.Errors != 0 {
		t.Fatalf("expected healed=1 failed=0 errors=0, got %+v", st)
	}

	// Postgres row is now COMMITTED, outbox has the hold transfer, and TTL schedule is restored!
	ev, _ := repo.GetLedgerEvent(ctx, 200)
	if ev.Status != "COMMITTED" {
		t.Fatalf("expected COMMITTED after sweep, got %s", ev.Status)
	}
	schedsAfter, _ := repo.ListScheduledActions(ctx)
	if len(schedsAfter) != 1 || schedsAfter[0].Status != "PENDING" {
		t.Fatalf("expected 1 PENDING scheduled action restored, got %+v", schedsAfter)
	}

	// Now Scheduler fires the restored 15m TTL auto-void -> rooms return to available=10!
	sched := executor.NewScheduler(exec, time.Second)
	n, err := sched.ProcessDue(ctx, time.Now().UTC())
	if err != nil || n != 1 {
		t.Fatalf("ProcessDue: n=%d err=%v", n, err)
	}
	_, viewsAfter, _, _ := exec.QueryAccount("VendorInventory", map[string]string{
		"vendor_id": "V1", "business_date": "2026-10-01", "hotel_code": "H1", "room_type": "DLX",
	})
	if viewsAfter["available"] != 10 || viewsAfter["on_hold"] != 0 {
		t.Fatalf("expected rooms auto-voided back to available=10 on_hold=0, got %v", viewsAfter)
	}
}

// TestCrashWindowA_PendingSweeperMarksAbandonedFailed verifies that a PENDING row
// that crashed BEFORE reaching TigerBeetle is cleanly marked FAILED by PendingSweeper.
func TestCrashWindowA_PendingSweeperMarksAbandonedFailed(t *testing.T) {
	exec, repo, _ := newRecoveryHarness(t)
	ctx := context.Background()

	// Insert a PENDING row directly (simulating crash right after UpsertPendingEvent, before TB).
	if err := repo.UpsertPendingEvent(ctx, corestore.LedgerEvent{
		EventID:        300,
		CorrelationID:  300,
		EventSource:    "crash-a",
		FlowName:       "InventoryHeld",
		Opcode:         20,
		EventTimestamp: time.Now().UTC(),
		Payload: map[string]any{
			"booking_ref": "BK-WINA-1", "vendor_id": "V1", "business_date": "2026-10-01",
			"hotel_code": "H1", "room_type": "DLX", "room_count": 2,
		},
	}); err != nil {
		t.Fatalf("UpsertPendingEvent: %v", err)
	}

	sweeper := executor.NewPendingSweeper(exec, time.Second, 0)
	st, err := sweeper.Sweep(ctx, time.Now().UTC().Add(time.Minute))
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if st.Failed != 1 || st.Healed != 0 {
		t.Fatalf("expected failed=1 healed=0, got %+v", st)
	}
	ev, _ := repo.GetLedgerEvent(ctx, 300)
	if ev.Status != "FAILED" {
		t.Fatalf("expected FAILED status, got %s", ev.Status)
	}
}

// TestConcurrentDuplicateEventIDRace launches 20 goroutines submitting the exact
// same event_id simultaneously and verifies:
//   - All 20 succeed (0 errors, idempotent 200 OK semantics)
//   - TigerBeetle posts the transfer EXACTLY ONCE
//   - tb_cdc_outbox receives EXACTLY 1x transfer rows (zero duplicates)
func TestConcurrentDuplicateEventIDRace(t *testing.T) {
	exec, repo, _ := newRecoveryHarness(t)
	ctx := context.Background()

	env := engine.EventEnvelope{
		EventID: 400,
		Flow:    "BookingPaid",
		Payload: map[string]any{
			"booking_ref": "BK-RACE-400", "legal_market": "IN", "vendor_id": "V1", "vendor_currency": "INR",
			"correlated_event_id": 400,
			"gross_collected": 118000, "vendor_cost_sell": 80000, "markup_amount": 20000, "tax_amount": 18000,
			"vendor_cost": 80000, "booking_date": "2026-10-01",
		},
	}

	const N = 20
	var wg sync.WaitGroup
	start := make(chan struct{})
	var errCnt atomic.Int64

	for i := 0; i < N; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := exec.Execute(ctx, env); err != nil {
				errCnt.Add(1)
				t.Errorf("concurrent duplicate Execute returned error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if errCnt.Load() != 0 {
		t.Fatalf("expected 0 errors across %d concurrent duplicate requests, got %d", N, errCnt.Load())
	}

	// Verify VendorPayable credited EXACTLY once (80,000, not 20 * 80,000).
	_, views, _, _ := exec.QueryAccount("VendorPayable", map[string]string{
		"vendor_id": "V1", "vendor_currency": "INR", "booking_date": "2026-10-01",
	})
	if views["net_balance"] != 80000 {
		t.Fatalf("expected net_balance=80000 (1x), got %v", views)
	}

	// Verify outbox has EXACTLY 2 (seed) + 4 (same-currency BookingPaid) = 6 rows!
	outbox, _ := repo.ListUnpublishedOutbox(ctx, 100)
	if len(outbox) != 6 {
		t.Fatalf("DUPLICATE OUTBOX BUG: expected exactly 6 outbox rows, got %d", len(outbox))
	}
}
