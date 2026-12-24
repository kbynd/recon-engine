package recon_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/flows"
	"github.com/travel-recon/recon/pkg/ids"
	"github.com/travel-recon/recon/pkg/recon"
	"github.com/travel-recon/recon/pkg/spec"
)

func setupRecon(t *testing.T) (*executor.Executor, *recon.Runner, *executor.SimBackend) {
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
	simBackend := executor.NewSimBackend(engine.NewSimulator())
	exec := executor.New(eng, simBackend, repo)
	return exec, recon.NewRunner(exec), simBackend
}

// TestRecon_P1_P2_And_T7Resolution verifies:
//   - P1 detects mismatch between vendor report and TB balances
//   - P2 proofs pass -> session marked COMPLETED
//   - Resolving exception via T7 InventoryCorrection fixes TB without mutating old rows (I6)
//   - Re-running reconciliation now produces 0 exceptions and passes all proofs
func TestRecon_P1_P2_And_T7Resolution(t *testing.T) {
	ctx := context.Background()
	exec, runner, _ := setupRecon(t)

	// Load 10 rooms, hold & confirm 3 rooms -> TB has net_allotment=10, available=7, confirmed=3.
	steps := []engine.EventEnvelope{
		{
			EventID: 1, Flow: "AllotmentLoaded",
			Payload: map[string]any{
				"vendor_id": "v1", "hotel_code": "H1", "room_type": "STD",
				"business_date": "2026-06-01", "rooms": 10, "contract_id": "C1",
			},
		},
		{
			EventID: 2, Flow: "InventoryHeld",
			Payload: map[string]any{
				"booking_ref": "BK-1", "vendor_id": "v1", "hotel_code": "H1",
				"room_type": "STD", "business_date": "2026-06-01", "room_count": 3,
			},
		},
		{
			EventID: 3, Flow: "InventoryConfirmed",
			Payload: map[string]any{"rows": []map[string]any{{"correlated_event_id": 2, "room_count": 3}}},
		},
	}
	for _, st := range steps {
		if _, err := exec.Execute(ctx, st); err != nil {
			t.Fatalf("setup step %d: %v", st.EventID, err)
		}
	}

	// Vendor reports only 2 confirmed (TB over-counted by 1; available should be 8).
	outcome, err := runner.RunSession(ctx, recon.SessionRequest{
		SessionRef:  "RECON-2026-06-01-A",
		Scope:       "all",
		TriggeredBy: "ops-test",
		Records: []recon.ExternalRecord{
			{
				Account: "VendorAllotment",
				Params:  map[string]string{"vendor_id": "v1", "business_date": "2026-06-01", "hotel_code": "H1", "room_type": "STD"},
				Expected: map[string]int64{
					"net_allotment": 10, // matches!
				},
			},
			{
				Account: "VendorInventory",
				Params:  map[string]string{"vendor_id": "v1", "business_date": "2026-06-01", "hotel_code": "H1", "room_type": "STD"},
				Expected: map[string]int64{
					"available": 8, // TB has 7 -> delta = -1
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if outcome.Session.Status != "COMPLETED" || !outcome.Session.BlockingProofsOK {
		t.Fatalf("expected COMPLETED with blocking_proofs_ok=true, got %+v", outcome.Session)
	}
	if outcome.Session.Matched != 1 || len(outcome.Exceptions) != 1 {
		t.Fatalf("expected 1 matched + 1 exception, got matched=%d exc=%d", outcome.Session.Matched, len(outcome.Exceptions))
	}
	exc := outcome.Exceptions[0]
	if exc.Deltas["available"] != -1 {
		t.Fatalf("expected available delta -1, got %+v", exc.Deltas)
	}

	// Resolve exception with forward T7 InventoryCorrection (over_counted_bookings, delta=1).
	if err := runner.ResolveException(ctx, exc.ID, recon.ResolutionRequest{
		Status: "CORRECTED",
		Notes:  "Confirmed vendor ground truth; issuing T7 correction",
		CorrectionEvent: &engine.EventEnvelope{
			EventID: 4,
			Flow:    "InventoryCorrection",
			Payload: map[string]any{
				"correction_type": "over_counted_bookings",
				"vendor_id":       "v1", "hotel_code": "H1", "room_type": "STD",
				"business_date": "2026-06-01", "delta": 1, "session_id": outcome.Session.ID,
			},
		},
	}); err != nil {
		t.Fatalf("ResolveException: %v", err)
	}

	// Re-run reconciliation: 0 exceptions and all proofs still pass!
	outcome2, err := runner.RunSession(ctx, recon.SessionRequest{
		SessionRef:  "RECON-2026-06-01-B",
		Scope:       "all",
		TriggeredBy: "ops-test",
		Records: []recon.ExternalRecord{
			{
				Account:  "VendorInventory",
				Params:   map[string]string{"vendor_id": "v1", "business_date": "2026-06-01", "hotel_code": "H1", "room_type": "STD"},
				Expected: map[string]int64{"available": 8},
			},
		},
	})
	if err != nil {
		t.Fatalf("RunSession after correction: %v", err)
	}
	if outcome2.Session.Exceptions != 0 || outcome2.Session.Matched != 1 {
		t.Fatalf("expected 0 exceptions after T7 fix, got %+v", outcome2.Session)
	}
}

// TestInvariant_I8_BlocksCompletedOnP2Failure verifies that if a rogue transfer
// outside the taxonomy breaks P2 double-entry conservation, RunSession MUST NOT
// mark the session COMPLETED — it marks FAILED and returns ErrBlockingProofFailed.
func TestInvariant_I8_BlocksCompletedOnP2Failure(t *testing.T) {
	ctx := context.Background()
	exec, runner, simBackend := setupRecon(t)

	// Valid allotment load first so accounts exist in tb_account_map.
	if _, err := exec.Execute(ctx, engine.EventEnvelope{
		EventID: 10, Flow: "AllotmentLoaded",
		Payload: map[string]any{
			"vendor_id": "v-rogue", "hotel_code": "HR", "room_type": "STD",
			"business_date": "2026-06-01", "rooms": 5, "contract_id": "CR",
		},
	}); err != nil {
		t.Fatalf("AllotmentLoaded: %v", err)
	}

	// Inject a rogue transfer directly into TB bypassing the taxonomy:
	// credits VendorAllotment from InventoryPool (violating VendorAllotment == InventorySource!).
	allotID := ids.DeriveAccountID("allotment", "v-rogue", "2026-06-01", "HR", "STD")
	poolID := ids.DeriveAccountID("inventory_pool", "v-rogue")
	if err := simBackend.ApplyPlan(flows.Plan{
		Transfers: []types.Transfer{{
			ID:              ids.DeriveTransferID(9999, 0, "rogue_bypass"),
			DebitAccountID:  poolID,
			CreditAccountID: allotID,
			Amount:          types.ToUint128(2),
			Ledger:          1000,
			Code:            999,
		}},
	}); err != nil {
		t.Fatalf("inject rogue transfer: %v", err)
	}

	outcome, err := runner.RunSession(ctx, recon.SessionRequest{
		SessionRef:  "RECON-ROGUE",
		Scope:       "reconciliation_session",
		TriggeredBy: "audit",
	})
	if !errors.Is(err, corestore.ErrBlockingProofFailed) {
		t.Fatalf("I8 violation: expected ErrBlockingProofFailed, got err=%v", err)
	}
	if outcome == nil || outcome.Session == nil {
		t.Fatal("expected non-nil outcome even on I8 failure")
	}
	if outcome.Session.Status != "FAILED" || outcome.Session.BlockingProofsOK {
		t.Fatalf("I8 violation: session must be FAILED with blocking_proofs_ok=false, got %+v", outcome.Session)
	}
}

// TestRecon_MixedSession_Matched_Corrected_And_VendorError verifies a realistic
// reconciliation session with 3 external records: 1 matched, 1 resolved via
// forward T7 correction, and 1 rejected as VENDOR_ERROR (leaving TB untouched).
func TestRecon_MixedSession_Matched_Corrected_And_VendorError(t *testing.T) {
	ctx := context.Background()
	exec, runner, _ := setupRecon(t)

	for i, d := range []string{"2026-07-01", "2026-07-02", "2026-07-03"} {
		_, err := exec.Execute(ctx, engine.EventEnvelope{
			EventID: uint64(100 + i), Flow: "AllotmentLoaded",
			Payload: map[string]any{
				"vendor_id": "v-mix", "hotel_code": "HM", "room_type": "STD",
				"business_date": d, "rooms": 10, "contract_id": "CM",
			},
		})
		if err != nil {
			t.Fatalf("load %s: %v", d, err)
		}
	}

	outcome, err := runner.RunSession(ctx, recon.SessionRequest{
		SessionRef:  "RECON-MIXED-1",
		Scope:       "all",
		TriggeredBy: "ops",
		Records: []recon.ExternalRecord{
			// Day 1: matches TB (10 == 10)
			{
				Account:  "VendorAllotment",
				Params:   map[string]string{"vendor_id": "v-mix", "business_date": "2026-07-01", "hotel_code": "HM", "room_type": "STD"},
				Expected: map[string]int64{"net_allotment": 10},
			},
			// Day 2: vendor gave 12 rooms, we missed 2 -> TB error -> CORRECTED via T7
			{
				Account:  "VendorAllotment",
				Params:   map[string]string{"vendor_id": "v-mix", "business_date": "2026-07-02", "hotel_code": "HM", "room_type": "STD"},
				Expected: map[string]int64{"net_allotment": 12},
			},
			// Day 3: vendor file erroneously reports 8, transfer log proves 10 -> VENDOR_ERROR
			{
				Account:  "VendorAllotment",
				Params:   map[string]string{"vendor_id": "v-mix", "business_date": "2026-07-03", "hotel_code": "HM", "room_type": "STD"},
				Expected: map[string]int64{"net_allotment": 8},
			},
		},
	})
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if outcome.Session.Matched != 1 || len(outcome.Exceptions) != 2 {
		t.Fatalf("expected 1 matched + 2 exceptions, got matched=%d exc=%d", outcome.Session.Matched, len(outcome.Exceptions))
	}

	// Resolve Day 2 as CORRECTED (T7 under_counted_allotment +2) and Day 3 as VENDOR_ERROR.
	for _, exc := range outcome.Exceptions {
		if exc.Deltas["net_allotment"] == -2 {
			if err := runner.ResolveException(ctx, exc.ID, recon.ResolutionRequest{
				Status: "CORRECTED",
				Notes:  "Missed amendment of +2 rooms",
				CorrectionEvent: &engine.EventEnvelope{
					EventID: 200, Flow: "InventoryCorrection",
					Payload: map[string]any{
						"correction_type": "under_counted_allotment",
						"vendor_id":       "v-mix", "hotel_code": "HM", "room_type": "STD",
						"business_date": "2026-07-02", "delta": 2, "session_id": outcome.Session.ID,
					},
				},
			}); err != nil {
				t.Fatalf("resolve Day 2: %v", err)
			}
		} else {
			if err := runner.ResolveException(ctx, exc.ID, recon.ResolutionRequest{
				Status: "VENDOR_ERROR",
				Notes:  "Signed contract & TB transfer log prove 10 rooms allotted",
			}); err != nil {
				t.Fatalf("resolve Day 3: %v", err)
			}
		}
	}

	// Verify Day 2 is now 12, Day 3 remains untouched at 10, and P2 conservation holds!
	_, v2, _, _ := exec.QueryAccount("VendorAllotment", map[string]string{"vendor_id": "v-mix", "business_date": "2026-07-02", "hotel_code": "HM", "room_type": "STD"})
	_, v3, _, _ := exec.QueryAccount("VendorAllotment", map[string]string{"vendor_id": "v-mix", "business_date": "2026-07-03", "hotel_code": "HM", "room_type": "STD"})
	if v2["net_allotment"] != 12 || v3["net_allotment"] != 10 {
		t.Fatalf("unexpected final allotments: day2=%v day3=%v", v2, v3)
	}
	if _, err := runner.RunSession(ctx, recon.SessionRequest{SessionRef: "RECON-MIXED-POST", Scope: "reconciliation_session", TriggeredBy: "audit"}); err != nil {
		t.Fatalf("post-resolution P2 proof failed: %v", err)
	}
}
