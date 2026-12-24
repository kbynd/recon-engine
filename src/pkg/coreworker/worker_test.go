package coreworker_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/coreworker"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/spec"
)

func TestWorker_ProcessMessages_PreservesEventIDAndOrdering(t *testing.T) {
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
	exec := executor.New(eng, executor.NewSimBackend(engine.NewSimulator()), repo)
	w := coreworker.New(nil, exec)

	mkMsg := func(env engine.EventEnvelope) *nats.Msg {
		b, err := json.Marshal(env)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return &nats.Msg{Data: b}
	}

	// Out-of-order batch + one malformed message (dead-lettered without blocking valid events).
	msgs := []*nats.Msg{
		{Data: []byte("{bad json")},
		mkMsg(engine.EventEnvelope{
			EventID: 503, Flow: "InventoryConfirmed",
			Payload: map[string]any{"rows": []map[string]any{{"correlated_event_id": 502, "room_count": 1}}},
		}),
		mkMsg(engine.EventEnvelope{
			EventID: 502, Flow: "InventoryHeld",
			Payload: map[string]any{
				"booking_ref": "BK-W1", "vendor_id": "v-w", "hotel_code": "HW",
				"room_type": "STD", "business_date": "2026-06-01", "room_count": 1,
			},
		}),
		mkMsg(engine.EventEnvelope{
			EventID: 501, Flow: "AllotmentLoaded",
			Payload: map[string]any{
				"vendor_id": "v-w", "hotel_code": "HW", "room_type": "STD",
				"business_date": "2026-06-01", "rooms": 4, "contract_id": "CW",
			},
		}),
	}

	w.ProcessMessages(context.Background(), msgs)

	// Verify all 3 valid events committed with original event_ids intact (I2/I3).
	for _, id := range []uint64{501, 502, 503} {
		row, err := repo.GetLedgerEvent(context.Background(), id)
		if err != nil || row == nil || row.Status != "COMMITTED" {
			t.Fatalf("event_id=%d expected COMMITTED, got row=%+v err=%v", id, row, err)
		}
	}

	_, views, _, err := exec.QueryAccount("VendorInventory", map[string]string{
		"vendor_id": "v-w", "business_date": "2026-06-01", "hotel_code": "HW", "room_type": "STD",
	})
	if err != nil {
		t.Fatalf("QueryAccount: %v", err)
	}
	if views["available"] != 3 || views["confirmed"] != 1 || views["on_hold"] != 0 {
		t.Fatalf("unexpected views: %+v", views)
	}
}
