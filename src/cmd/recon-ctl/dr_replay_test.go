package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/tenant"
)

func TestDRReplay_RebuildsIdenticalLedgerStateAndIdempotentRerun(t *testing.T) {
	b2bDir := filepath.Clean(filepath.Join("..", "..", "..", "configs", "b2b_travel"))
	ctx := context.Background()

	// Build a realistic causal sequence of committed events (Allotment -> Wallet -> Hold -> Confirm -> Pay -> FXSettle).
	baseTS := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	events := []ReplayEvent{
		{
			EventID: 7001, CorrelationID: 7001, EventType: "AllotmentLoaded", EventTimestamp: baseTS,
			Payload: map[string]any{
				"supplier_id": "sup-marriott", "hotel_code": "MAR-PAR", "room_type": "DELUXE",
				"business_date": "2027-01-20", "rooms": 10, "contract_id": "CTR-MAR-2026",
			},
		},
		{
			EventID: 7002, CorrelationID: 7002, EventType: "AgentWalletFunded", EventTimestamp: baseTS.Add(time.Second),
			Payload: map[string]any{
				"agent_id": "agt-thomascook", "legal_market": "GB", "amount": 500000, "funding_ref": "DR-WIRE-1",
			},
		},
		{
			EventID: 7003, CorrelationID: 7003, EventType: "InventoryHeld", EventTimestamp: baseTS.Add(2 * time.Second),
			Payload: map[string]any{
				"booking_ref": "BKG-DR-1", "agent_id": "agt-thomascook", "supplier_id": "sup-marriott",
				"hotel_code": "MAR-PAR", "room_type": "DELUXE", "business_date": "2027-01-20", "room_count": 2,
			},
		},
		{
			EventID: 7004, CorrelationID: 7003, EventType: "InventoryConfirmed", EventTimestamp: baseTS.Add(3 * time.Second),
			Payload: map[string]any{
				"rows": []map[string]any{{"correlated_event_id": 7003}},
			},
		},
		{
			EventID: 7005, CorrelationID: 7003, EventType: "BookingPaid", EventTimestamp: baseTS.Add(4 * time.Second),
			Payload: map[string]any{
				"booking_ref": "BKG-DR-1", "agent_id": "agt-thomascook", "supplier_id": "sup-marriott",
				"legal_market": "GB", "supplier_currency": "EUR", "payment_mode": "wallet",
				"correlated_event_id": 7003, "gross_charged": 24400, "supplier_cost": 20000,
				"supplier_cost_sell": 17500, "agent_commission": 2500, "platform_markup": 3500,
				"tax_amount": 900, "booking_date": "2026-12-24",
			},
		},
	}

	// Write as JSONL dump and verify loadReplayEventsFromJSONL round-trip.
	jsonlPath := filepath.Join(t.TempDir(), "dr_events.jsonl")
	f, err := os.Create(jsonlPath)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, ev := range events {
		if err := enc.Encode(ev); err != nil {
			t.Fatal(err)
		}
	}
	_ = f.Close()

	loadedEvents, err := loadReplayEventsFromJSONL(jsonlPath)
	if err != nil {
		t.Fatalf("loadReplayEventsFromJSONL: %v", err)
	}
	if len(loadedEvents) != len(events) {
		t.Fatalf("expected %d events, got %d", len(events), len(loadedEvents))
	}

	// Stand up a clean DR recon-engine in-process.
	drSim := executor.NewSimBackend(engine.NewSimulator())
	drPlatform := corestore.NewMemoryPlatformStore()
	drReg := tenant.NewRegistry(
		func(string) executor.LedgerBackend { return drSim },
		func(tid string) corestore.Repository { return drPlatform.ForTenant(tid) },
		time.Minute,
	)
	if _, err := drReg.RegisterDir(ctx, "acme-dr", b2bDir); err != nil {
		t.Fatalf("register DR tenant: %v", err)
	}
	drClient := &http.Client{Transport: handlerRoundTripper{h: tenant.NewServerWithOptions(drReg, tenant.ServerOptions{Platform: drPlatform})}}

	// Pass 1: rebuild DR ledger from scratch + verify P2/P4/P5 proofs.
	if err := runDRReplay(ctx, drClient, "http://dr-engine", "acme-dr", "", false, loadedEvents); err != nil {
		t.Fatalf("DR replay pass 1 failed: %v", err)
	}

	// Pass 2: idempotent catch-up re-run (simulates overlapping DR window) MUST NOT double-apply!
	if err := runDRReplay(ctx, drClient, "http://dr-engine", "acme-dr", "", false, loadedEvents); err != nil {
		t.Fatalf("DR replay pass 2 (idempotent) failed: %v", err)
	}

	// Verify exact balance parity in DR ledger!
	status, raw, err := httpJSON(ctx, drClient, http.MethodGet,
		"http://dr-engine/v1/tenants/acme-dr/accounts/AgentWallet?agent_id=agt-thomascook&legal_market=GB&sell_currency=GBP", "", nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("query DR AgentWallet failed (%d): %v %s", status, err, string(raw))
	}
	var av struct {
		Views map[string]int64 `json:"views"`
	}
	_ = json.Unmarshal(raw, &av)
	if av.Views["available_balance"] != 500000-24400 {
		t.Fatalf("expected DR AgentWallet available_balance=%d, got %d", 500000-24400, av.Views["available_balance"])
	}
}
