package engine_test

import (
	"strings"
	"testing"
	"time"

	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/spec"
)

const testSpecCUE = `
name: "unit-test-ledger"
version: "1.0.0"

ledgers: {
	inventory: { code: 1000, unit: "rooms" }
	INR:       { code: 700,  unit: "paise" }
}

accounts: {
	InventorySource: {
		code: 101
		prefix: "inventory_source"
		ledger: "inventory"
		key: ["vendor_id"]
	}
	VendorInventory: {
		code: 100
		prefix: "inventory"
		ledger: "inventory"
		key: ["vendor_id", "business_date", "hotel_code", "room_type"]
		flags: ["debits_must_not_exceed_credits"]
		views: {
			available: "credits_posted - debits_posted - debits_pending"
			confirmed: "debits_posted"
			on_hold:   "debits_pending"
		}
	}
	InventoryTransit: {
		code: 102
		prefix: "inventory_transit"
		ledger: "inventory"
		key: []
		views: {
			net_confirmed: "credits_posted - debits_posted"
		}
	}
}

flows: {
	AllotmentLoaded: {
		opcode: 10
		fields: {
			vendor_id:     { type: "string", required: true }
			business_date: { type: "date",   required: true }
			hotel_code:    { type: "string", required: true }
			room_type:     { type: "string", required: true }
			rooms:         { type: "uint",   required: true, min: 1 }
		}
		transfers: [{
			leg: "allotment_load"
			code: 10
			debit: "InventorySource"
			credit: "VendorInventory"
			amount: "rooms"
		}]
	}
	InventoryHeld: {
		opcode: 20
		fields: {
			vendor_id:     { type: "string", required: true }
			business_date: { type: "date",   required: true }
			hotel_code:    { type: "string", required: true }
			room_type:     { type: "string", required: true }
			room_count:    { type: "uint",   required: true, min: 1 }
		}
		transfers: [{
			leg: "inventory_hold"
			code: 20
			mode: "pending"
			debit: "VendorInventory"
			credit: "InventoryTransit"
			amount: "room_count"
		}]
		on_commit: {
			schedule: {
				after: "15m"
				emit: "InventoryVoided"
				payload: {
					hold_event_id: "event.id"
				}
			}
		}
	}
	InventoryConfirmed: {
		opcode: 21
		fields: {
			rows: {
				type: "rows"
				required: true
				row_fields: {
					correlated_event_id: { type: "uint", required: true, min: 1 }
					room_count:          { type: "uint", required: false }
				}
			}
		}
		for_each: "rows"
		correlated_event_id: "row.correlated_event_id"
		transfers: [{
			leg: "inventory_confirm"
			code: 20
			mode: "post_pending"
			ledger: "inventory"
			pending_leg: "inventory_hold"
			pending_event_id: "row.correlated_event_id"
			amount: "row.room_count"
		}]
	}
	InventoryVoided: {
		opcode: 22
		fields: {
			hold_event_id: { type: "uint", required: true, min: 1 }
		}
		correlated_event_id: "hold_event_id"
		transfers: [{
			leg: "inventory_void"
			code: 20
			mode: "void_pending"
			ledger: "inventory"
			pending_leg: "inventory_hold"
			pending_event_id: "hold_event_id"
		}]
	}
}

proofs: {
	P2_inventory_conservation: {
		scope: "reconciliation_session"
		blocking: true
		assertions: [
			{
				name: "source_matches_inventory"
				expr: "sum_view(accounts, 'VendorInventory', 'credits_posted') == sum_view(accounts, 'InventorySource', 'debits_posted')"
			},
			{
				name: "transit_matches_confirmed"
				expr: "sum_view(accounts, 'VendorInventory', 'confirmed') == sum_view(accounts, 'InventoryTransit', 'net_confirmed')"
			},
		]
	}
}

scenarios: {
	hold_confirm_and_overbook: {
		steps: [
			{
				flow: "AllotmentLoaded"
				event_id: 1
				payload: { vendor_id: "v1", business_date: "2026-06-01", hotel_code: "H1", room_type: "STD", rooms: 5 }
			},
			{
				flow: "InventoryHeld"
				event_id: 2
				payload: { vendor_id: "v1", business_date: "2026-06-01", hotel_code: "H1", room_type: "STD", room_count: 3 }
			},
			{
				flow: "InventoryHeld"
				event_id: 3
				payload: { vendor_id: "v1", business_date: "2026-06-01", hotel_code: "H1", room_type: "STD", room_count: 3 }
				expect_error: "TransferExceedsCredits"
			},
			{
				flow: "InventoryConfirmed"
				event_id: 4
				payload: { rows: [{ correlated_event_id: 2, room_count: 3 }] }
			},
		]
		assert_accounts: [
			{
				account: "VendorInventory"
				params: { vendor_id: "v1", business_date: "2026-06-01", hotel_code: "H1", room_type: "STD" }
				credits_posted: 5
				debits_posted: 3
				debits_pending: 0
				views: { available: 2, confirmed: 3, on_hold: 0 }
			},
		]
	}
}
`

func TestEngine_CompileBuildScheduleAndProof(t *testing.T) {
	loaded, err := spec.LoadString(testSpecCUE)
	if err != nil {
		t.Fatalf("LoadString: %v", err)
	}
	eng, err := engine.Compile(loaded.Spec)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	// Verify I1 AccountMetas and I5 ScheduledAction on InventoryHeld.
	res, err := eng.Build(engine.EventEnvelope{
		EventID:   42,
		Flow:      "InventoryHeld",
		Timestamp: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC),
		Payload: map[string]any{
			"vendor_id":     "v1",
			"business_date": "2026-06-01",
			"hotel_code":    "H1",
			"room_type":     "STD",
			"room_count":    2,
		},
	})
	if err != nil {
		t.Fatalf("Build InventoryHeld: %v", err)
	}
	if len(res.Plan.AccountMetas) != 2 {
		t.Fatalf("AccountMetas=%d, want 2", len(res.Plan.AccountMetas))
	}
	if res.Plan.AccountMetas[0].Name != "VendorInventory" {
		t.Errorf("AccountMetas[0].Name=%q, want VendorInventory", res.Plan.AccountMetas[0].Name)
	}
	if res.Scheduled == nil || res.Scheduled.After != 15*time.Minute || res.Scheduled.Flow != "InventoryVoided" {
		t.Fatalf("unexpected ScheduledAction: %+v", res.Scheduled)
	}
	if res.Scheduled.Payload["hold_event_id"] != int64(42) {
		t.Errorf("scheduled hold_event_id=%v, want 42", res.Scheduled.Payload["hold_event_id"])
	}

	// Run declarative scenario + P2 proof.
	sim, err := engine.RunScenario(eng, "hold_confirm_and_overbook", loaded.Spec.Scenarios["hold_confirm_and_overbook"])
	if err != nil {
		t.Fatalf("RunScenario: %v", err)
	}

	bals, err := sim.AllBalancesByAccount(eng)
	if err != nil {
		t.Fatalf("AllBalancesByAccount: %v", err)
	}
	pr, err := eng.EvaluateProof("P2_inventory_conservation", bals)
	if err != nil {
		t.Fatalf("EvaluateProof: %v", err)
	}
	if !pr.Passed {
		t.Fatalf("P2 proof failed: %+v", pr.Failures)
	}
}

func TestEngine_CatchesMissingKeyFieldAtCompileTime(t *testing.T) {
	bad := strings.Replace(testSpecCUE, `hotel_code:    { type: "string", required: true }`, "", 1)
	loaded, err := spec.LoadString(bad)
	if err != nil {
		t.Fatalf("LoadString: %v", err)
	}
	_, err = engine.Compile(loaded.Spec)
	if err == nil || !strings.Contains(err.Error(), "hotel_code") {
		t.Fatalf("expected compile error for missing hotel_code key field, got: %v", err)
	}
}
