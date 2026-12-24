package executor_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/spec"
)

func setupTravelExecutor(t *testing.T) (*executor.Executor, *corestore.MemoryStore) {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "configs", "travel")
	loaded, err := spec.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	eng, err := engine.Compile(loaded.Spec)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	repo := corestore.NewMemoryStore()
	backend := executor.NewSimBackend(engine.NewSimulator())
	return executor.New(eng, backend, repo), repo
}

// TestInvariants_I1_I2_I3_I4_I6_Outbox verifies:
//   - I1: every TB account registered in tb_account_map with key_parts
//   - I2/I3: source event_id preserved untouched in ledger_events & correlations
//   - I4/P3: invalid P3 rejected before DB/TB writes
//   - I6: COMMITTED ledger_events row is immutable & idempotent replay is safe
//   - Outbox: every committed TB transfer leg emits a tb_cdc_outbox row
func TestInvariants_I1_I2_I3_I4_I6_Outbox(t *testing.T) {
	ctx := context.Background()
	exec, repo := setupTravelExecutor(t)

	// I4/P3 rejection before DB write.
	_, err := exec.Execute(ctx, engine.EventEnvelope{
		EventID: 1,
		Flow:    "BookingPaid",
		Payload: map[string]any{
			"booking_ref": "BK-BAD", "legal_market": "IN", "vendor_id": "v1",
			"correlated_event_id": 10, "gross_collected": 10000, "vendor_cost": 8000,
			"markup_amount": 1000, "tax_amount": 305, "booking_date": "2026-06-01",
		},
	})
	var valErr *executor.ValidationError
	if !errors.As(err, &valErr) {
		t.Fatalf("expected ValidationError for P3 violation, got %v", err)
	}
	if ev, _ := repo.GetLedgerEvent(ctx, 1); ev != nil {
		t.Fatalf("I4 failed event must not create ledger_events row, got %+v", ev)
	}

	// Valid cross-currency BookingPaid (DE/EUR guest -> INR vendor): 5 linked legs.
	res, err := exec.Execute(ctx, engine.EventEnvelope{
		EventID: 100,
		Flow:    "BookingPaid",
		Payload: map[string]any{
			"booking_ref": "BK-FX-100", "legal_market": "DE", "vendor_id": "v-taj",
			"vendor_currency": "INR", "correlated_event_id": 50,
			"gross_collected": 10000, "vendor_cost_sell": 8000, "vendor_cost": 720000,
			"markup_amount": 1681, "tax_amount": 319, "booking_date": "2026-06-10",
		},
	})
	if err != nil {
		t.Fatalf("Execute BookingPaid: %v", err)
	}
	if res.TransferCnt != 5 {
		t.Fatalf("TransferCnt=%d, want 5 (cross-currency linked chain)", res.TransferCnt)
	}

	// I1: all 7 accounts involved must exist in tb_account_map with key_parts.
	accMap, err := repo.ListAccountMap(ctx)
	if err != nil {
		t.Fatalf("ListAccountMap: %v", err)
	}
	if len(accMap) != 7 {
		t.Fatalf("tb_account_map len=%d, want 7", len(accMap))
	}
	for _, m := range accMap {
		if len(m.KeyParts) == 0 || m.Name == "" {
			t.Errorf("I1 violation: incomplete account_map entry: %+v", m)
		}
	}

	// I2: ledger_events stores original source event_id=100 in COMMITTED state.
	evRow, err := repo.GetLedgerEvent(ctx, 100)
	if err != nil || evRow == nil || evRow.Status != "COMMITTED" || len(evRow.TBTransferIDs) != 5 {
		t.Fatalf("unexpected ledger_event row: %+v err=%v", evRow, err)
	}

	// CDC Outbox: 5 transfer legs emitted.
	outbox, err := repo.ListUnpublishedOutbox(ctx, 100)
	if err != nil {
		t.Fatalf("ListUnpublishedOutbox: %v", err)
	}
	if len(outbox) != 5 {
		t.Fatalf("outbox len=%d, want 5", len(outbox))
	}

	// I6: direct mutation of COMMITTED row is blocked.
	if err := repo.FailEvent(ctx, 100, "attempt mutate"); !errors.Is(err, corestore.ErrImmutableCommittedEvent) {
		t.Fatalf("I6 violation: expected ErrImmutableCommittedEvent, got %v", err)
	}

	// Idempotent replay of event_id=100 returns Idempotent=true and does not double-count.
	replay, err := exec.Execute(ctx, engine.EventEnvelope{
		EventID: 100,
		Flow:    "BookingPaid",
		Payload: map[string]any{
			"booking_ref": "BK-FX-100", "legal_market": "DE", "vendor_id": "v-taj",
			"vendor_currency": "INR", "correlated_event_id": 50,
			"gross_collected": 10000, "vendor_cost_sell": 8000, "vendor_cost": 720000,
			"markup_amount": 1681, "tax_amount": 319, "booking_date": "2026-06-10",
		},
	})
	if err != nil || !replay.Idempotent {
		t.Fatalf("expected idempotent replay, got res=%+v err=%v", replay, err)
	}
	_, views, exists, err := exec.QueryAccount("VendorPayable", map[string]string{
		"vendor_id": "v-taj", "booking_date": "2026-06-10", "vendor_currency": "INR",
	})
	if err != nil || !exists || views["net_balance"] != 720000 {
		t.Fatalf("VendorPayable after replay: exists=%v views=%v err=%v", exists, views, err)
	}
}

// TestInvariant_I5_DurableTTLScheduler verifies:
//   - Hold 1 expires after 15m -> durable Scheduler auto-voids it & restores availability.
//   - Hold 2 is confirmed before 15m -> its scheduled auto-void is CANCELLED.
func TestInvariant_I5_DurableTTLScheduler(t *testing.T) {
	ctx := context.Background()
	exec, repo := setupTravelExecutor(t)
	sched := executor.NewScheduler(exec, time.Second)

	// Load 5 rooms.
	if _, err := exec.Execute(ctx, engine.EventEnvelope{
		EventID: 10,
		Flow:    "AllotmentLoaded",
		Payload: map[string]any{
			"vendor_id": "v1", "hotel_code": "H1", "room_type": "STD",
			"business_date": "2026-06-01", "rooms": 5, "contract_id": "C1",
		},
	}); err != nil {
		t.Fatalf("AllotmentLoaded: %v", err)
	}

	// Hold 1 (2 rooms) — will expire without confirm.
	res1, err := exec.Execute(ctx, engine.EventEnvelope{
		EventID: 11,
		Flow:    "InventoryHeld",
		Payload: map[string]any{
			"booking_ref": "BK-EXP", "vendor_id": "v1", "hotel_code": "H1",
			"room_type": "STD", "business_date": "2026-06-01", "room_count": 2,
		},
	})
	if err != nil || res1.ScheduledJob != "InventoryVoided" {
		t.Fatalf("Hold 1: res=%+v err=%v", res1, err)
	}

	// Hold 2 (1 room) — will be confirmed before TTL.
	if _, err := exec.Execute(ctx, engine.EventEnvelope{
		EventID: 12,
		Flow:    "InventoryHeld",
		Payload: map[string]any{
			"booking_ref": "BK-CONF", "vendor_id": "v1", "hotel_code": "H1",
			"room_type": "STD", "business_date": "2026-06-01", "room_count": 1,
		},
	}); err != nil {
		t.Fatalf("Hold 2: %v", err)
	}

	// Confirm Hold 2 -> cancels scheduled_action for source_event_id=12.
	if _, err := exec.Execute(ctx, engine.EventEnvelope{
		EventID: 13,
		Flow:    "InventoryConfirmed",
		Payload: map[string]any{
			"rows": []map[string]any{{"correlated_event_id": 12, "room_count": 1}},
		},
	}); err != nil {
		t.Fatalf("Confirm Hold 2: %v", err)
	}

	// Advance clock past 15m TTL and run durable Scheduler.
	n, err := sched.ProcessDue(ctx, time.Now().UTC().Add(16*time.Minute))
	if err != nil {
		t.Fatalf("ProcessDue: %v", err)
	}
	if n != 1 {
		t.Fatalf("ProcessDue processed=%d, want 1 (only expired Hold 1)", n)
	}

	// Verify final inventory: 5 loaded - 1 confirmed (Hold 2) - 0 on_hold (Hold 1 auto-voided) = 4 available!
	_, views, _, err := exec.QueryAccount("VendorInventory", map[string]string{
		"vendor_id": "v1", "business_date": "2026-06-01", "hotel_code": "H1", "room_type": "STD",
	})
	if err != nil {
		t.Fatalf("QueryAccount: %v", err)
	}
	if views["available"] != 4 || views["confirmed"] != 1 || views["on_hold"] != 0 {
		t.Fatalf("unexpected views after auto-void: %+v", views)
	}

	// Verify scheduled_actions states: Hold 1 = FIRED, Hold 2 = CANCELLED.
	rows, _ := repo.ListScheduledActions(ctx)
	statusBySrc := make(map[uint64]string)
	for _, r := range rows {
		statusBySrc[r.SourceEventID] = r.Status
	}
	if statusBySrc[11] != "FIRED" || statusBySrc[12] != "CANCELLED" {
		t.Fatalf("unexpected scheduled_actions statuses: %+v", statusBySrc)
	}
}

// TestExecuteBatch_DependencyOrdering verifies out-of-order batches (confirm
// arriving in same batch as hold and allotment) succeed without losing correlations.
func TestExecuteBatch_DependencyOrdering(t *testing.T) {
	ctx := context.Background()
	exec, _ := setupTravelExecutor(t)

	// Deliberately reversed order: Confirm -> Hold -> AllotmentLoaded.
	errs := exec.ExecuteBatch(ctx, []engine.EventEnvelope{
		{
			EventID: 303, Flow: "InventoryConfirmed",
			Payload: map[string]any{"rows": []map[string]any{{"correlated_event_id": 302, "room_count": 2}}},
		},
		{
			EventID: 302, Flow: "InventoryHeld",
			Payload: map[string]any{
				"booking_ref": "BK-B1", "vendor_id": "v-b", "hotel_code": "HB",
				"room_type": "STD", "business_date": "2026-06-01", "room_count": 2,
			},
		},
		{
			EventID: 301, Flow: "AllotmentLoaded",
			Payload: map[string]any{
				"vendor_id": "v-b", "hotel_code": "HB", "room_type": "STD",
				"business_date": "2026-06-01", "rooms": 5, "contract_id": "CB",
			},
		},
	})
	for i, err := range errs {
		if err != nil {
			t.Fatalf("ExecuteBatch[%d] unexpected error: %v", i, err)
		}
	}
	_, views, _, _ := exec.QueryAccount("VendorInventory", map[string]string{
		"vendor_id": "v-b", "business_date": "2026-06-01", "hotel_code": "HB", "room_type": "STD",
	})
	if views["available"] != 3 || views["confirmed"] != 2 || views["on_hold"] != 0 {
		t.Fatalf("unexpected views after batch: %+v", views)
	}
}

// TestHoldTTLRaceCondition verifies that if a scheduled auto-void fires right
// after a hold was confirmed (e.g. scheduler read due row before cancel), TB
// rejects the void with TransferPendingTransferAlreadyPosted and the scheduler
// gracefully marks the action CANCELLED with zero double-release.
func TestHoldTTLRaceCondition(t *testing.T) {
	ctx := context.Background()
	exec, repo := setupTravelExecutor(t)
	sched := executor.NewScheduler(exec, time.Second)

	_, _ = exec.Execute(ctx, engine.EventEnvelope{
		EventID: 400, Flow: "AllotmentLoaded",
		Payload: map[string]any{
			"vendor_id": "v-race", "hotel_code": "HR", "room_type": "STD",
			"business_date": "2026-06-01", "rooms": 5, "contract_id": "CR",
		},
	})
	_, _ = exec.Execute(ctx, engine.EventEnvelope{
		EventID: 401, Flow: "InventoryHeld",
		Payload: map[string]any{
			"booking_ref": "BK-RACE", "vendor_id": "v-race", "hotel_code": "HR",
			"room_type": "STD", "business_date": "2026-06-01", "room_count": 2,
		},
	})

	// Simulate race: hold is confirmed right as scheduler runs ProcessDue.
	_, _ = exec.Execute(ctx, engine.EventEnvelope{
		EventID: 402, Flow: "InventoryConfirmed",
		Payload: map[string]any{"rows": []map[string]any{{"correlated_event_id": 401, "room_count": 2}}},
	})
	// Force scheduled_action back to PENDING to simulate an in-flight race read.
	rows, _ := repo.ListScheduledActions(ctx)
	_ = repo.MarkScheduledAction(ctx, rows[0].ID, "PENDING", "")

	n, err := sched.ProcessDue(ctx, time.Now().UTC().Add(16*time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("ProcessDue race: n=%d err=%v", n, err)
	}
	rows, _ = repo.ListScheduledActions(ctx)
	if rows[0].Status != "CANCELLED" {
		t.Fatalf("expected CANCELLED on already-posted hold race, got %s", rows[0].Status)
	}
	_, views, _, _ := exec.QueryAccount("VendorInventory", map[string]string{
		"vendor_id": "v-race", "business_date": "2026-06-01", "hotel_code": "HR", "room_type": "STD",
	})
	if views["available"] != 3 || views["confirmed"] != 2 || views["on_hold"] != 0 {
		t.Fatalf("inventory corrupted by TTL race: %+v", views)
	}
}
