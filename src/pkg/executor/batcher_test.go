package executor_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/spec"
)

func TestMicroBatcher_ConcurrentContentionAndLinkedChainIsolation(t *testing.T) {
	loaded, err := spec.LoadDir("../../../configs/travel")
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	eng, err := engine.CompileForTenant("load-test", loaded.Spec)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	simBackend := executor.NewSimBackend(engine.NewSimulator())
	cfg := executor.DefaultBatcherConfig()
	cfg.FlushWindow = 2 * time.Millisecond
	batcher := executor.NewMicroBatcher(simBackend, cfg)
	defer batcher.Close()

	repo := corestore.NewMemoryStore()
	exec := executor.New(eng, batcher, repo)
	ctx := context.Background()

	// Seed 25 rooms of allotment for a single hot date/hotel/room.
	if _, err := exec.Execute(ctx, engine.EventEnvelope{
		EventID: 1,
		Flow:    "AllotmentLoaded",
		Payload: map[string]any{
			"vendor_id": "V-HOT", "business_date": "2026-08-01", "hotel_code": "HTL-1", "room_type": "DLX", "rooms": 25, "contract_id": "C-HOT-1",
		},
	}); err != nil {
		t.Fatalf("seed allotment: %v", err)
	}

	// Launch 100 concurrent InventoryHeld requests (1 room each) racing on the same 25 rooms,
	// PLUS 40 concurrent 5-leg cross-currency FX BookingPaid commands in the exact same batches!
	var wg sync.WaitGroup
	var holdOK, holdConflict, holdOther atomic.Int64
	var fxOK, fxErr atomic.Int64

	start := make(chan struct{})
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := exec.Execute(ctx, engine.EventEnvelope{
				EventID: uint64(1000 + i),
				Flow:    "InventoryHeld",
				Payload: map[string]any{
					"booking_ref": fmt.Sprintf("BK-HOLD-%d", i), "vendor_id": "V-HOT", "business_date": "2026-08-01", "hotel_code": "HTL-1", "room_type": "DLX", "room_count": 1,
				},
			})
			if err == nil {
				holdOK.Add(1)
				return
			}
			var conflict *executor.ConflictError
			if errors.As(err, &conflict) {
				holdConflict.Add(1)
			} else {
				holdOther.Add(1)
				t.Errorf("unexpected hold err[%d]: %v", i, err)
			}
		}(i)
	}

	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, err := exec.Execute(ctx, engine.EventEnvelope{
				EventID: uint64(5000 + i),
				Flow:    "BookingPaid",
				Payload: map[string]any{
					"booking_ref":         fmt.Sprintf("BK-FX-%d", i),
					"legal_market":        "US",
					"vendor_id":           "V-HOT",
					"vendor_currency":     "INR",
					"correlated_event_id": 5000 + i,
					"gross_collected":     12000,
					"vendor_cost_sell":    10000,
					"markup_amount":       1500,
					"tax_amount":          500,
					"vendor_cost":         830000,
					"booking_date":        "2026-08-01",
				},
			})
			if err != nil {
				fxErr.Add(1)
				t.Errorf("fx BookingPaid[%d] failed: %v", i, err)
			} else {
				fxOK.Add(1)
			}
		}(i)
	}

	close(start)
	wg.Wait()

	// Exact inventory conservation under heavy race: 25 held, 75 cleanly rejected with ConflictError, 0 other errors!
	if holdOK.Load() != 25 || holdConflict.Load() != 75 || holdOther.Load() != 0 {
		t.Fatalf("contention mismatch: ok=%d conflict=%d other=%d (want 25/75/0)",
			holdOK.Load(), holdConflict.Load(), holdOther.Load())
	}
	// None of the 75 failing holds in the same TB batches may abort any of the 40 FX 5-leg linked chains!
	if fxOK.Load() != 40 || fxErr.Load() != 0 {
		t.Fatalf("FX linked-chain isolation failed: ok=%d err=%d (want 40/0)", fxOK.Load(), fxErr.Load())
	}

	// Verify final inventory balance via coalesced QueryAccount.
	_, views, exists, err := exec.QueryAccount("VendorInventory", map[string]string{
		"vendor_id": "V-HOT", "business_date": "2026-08-01", "hotel_code": "HTL-1", "room_type": "DLX",
	})
	if err != nil || !exists {
		t.Fatalf("QueryAccount: err=%v exists=%v", err, exists)
	}
	if views["available"] != 0 || views["on_hold"] != 25 {
		t.Fatalf("expected available=0 on_hold=25, got %v", views)
	}

	st := batcher.Stats()
	t.Logf("MicroBatcher stats: write_batches=%d plans=%d transfers=%d avg_plans=%.1f max_transfers=%d accs_deduped=%d",
		st.WriteBatches, st.PlansCoalesced, st.TransfersSubmitted, st.AvgBatchPlans, st.MaxBatchTransfers, st.AccountsDeduped)
	if st.PlansCoalesced != 141 {
		t.Fatalf("expected 141 coalesced plans, got %d", st.PlansCoalesced)
	}
	if st.WriteBatches >= 141 {
		t.Fatalf("expected batching to coalesce multiple plans per TB RPC, got %d batches for 141 plans", st.WriteBatches)
	}
}
