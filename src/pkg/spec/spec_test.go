package spec_test

import (
	"strings"
	"testing"

	"github.com/travel-recon/recon/pkg/spec"
)

const minimalValidCUE = `
name: "test-ledger"
version: "1.0.0"

ledgers: {
	inventory: { code: 1000, unit: "rooms" }
	INR:       { code: 700,  unit: "paise" }
}

accounts: {
	Source: {
		code: 101
		prefix: "inv_source"
		ledger: "inventory"
		key: ["vendor_id"]
	}
	Pool: {
		code: 100
		prefix: "inv_pool"
		ledger: "inventory"
		key: ["vendor_id", "date"]
		flags: ["debits_must_not_exceed_credits"]
		views: {
			available: "credits_posted - debits_posted - debits_pending"
		}
	}
	Transit: {
		code: 102
		prefix: "inv_transit"
		ledger: "inventory"
		key: []
	}
	Payable: {
		code: 300
		prefix: "payable"
		ledger_from: "currency_code"
		key: ["vendor_id", "currency_code"]
	}
}

flows: {
	Load: {
		opcode: 10
		fields: {
			vendor_id: { type: "string", required: true }
			date:      { type: "date",   required: true }
			rooms:     { type: "uint",   required: true, min: 1 }
		}
		transfers: [{
			leg: "load"
			code: 10
			debit: "Source"
			credit: "Pool"
			amount: "rooms"
		}]
	}
	Hold: {
		opcode: 20
		fields: {
			vendor_id: { type: "string", required: true }
			date:      { type: "date",   required: true }
			rooms:     { type: "uint",   required: true, min: 1 }
		}
		transfers: [{
			leg: "hold"
			code: 20
			mode: "pending"
			debit: "Pool"
			credit: "Transit"
			amount: "rooms"
		}]
		on_commit: {
			schedule: {
				after: "15m"
				emit: "Void"
				payload: {
					hold_id: "string(event.id)"
				}
			}
		}
	}
	Void: {
		opcode: 22
		fields: {
			hold_id: { type: "uint", required: true, min: 1 }
		}
		transfers: [{
			leg: "void"
			code: 20
			mode: "void_pending"
			ledger: "inventory"
			pending_leg: "hold"
			pending_event_id: "hold_id"
		}]
	}
}
`

func TestLoadString_ValidSpec(t *testing.T) {
	res, err := spec.LoadString(minimalValidCUE)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Spec.Name != "test-ledger" {
		t.Errorf("name=%q, want test-ledger", res.Spec.Name)
	}
	if res.ContentHash == "" {
		t.Error("expected non-empty ContentHash")
	}
	// Deterministic hash across loads.
	res2, err := spec.LoadString(minimalValidCUE)
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if res.ContentHash != res2.ContentHash {
		t.Errorf("ContentHash not deterministic: %s != %s", res.ContentHash, res2.ContentHash)
	}
}

func TestVerify_CatchesLedgerMixing(t *testing.T) {
	bad := `
name: "bad"
version: "1.0.0"
ledgers: {
	inventory: { code: 1000, unit: "rooms" }
	INR:       { code: 700,  unit: "paise" }
}
accounts: {
	A: { code: 100, prefix: "a", ledger: "inventory", key: [] }
	B: { code: 200, prefix: "b", ledger: "INR",       key: [] }
}
flows: {
	Mix: {
		opcode: 10
		fields: { amt: { type: "uint", required: true } }
		transfers: [{ leg: "mix", code: 10, debit: "A", credit: "B", amount: "amt" }]
	}
}
`
	_, err := spec.LoadString(bad)
	if err == nil || !strings.Contains(err.Error(), "ledger mismatch") {
		t.Fatalf("expected ledger mismatch error, got: %v", err)
	}
}

func TestVerify_CatchesPendingCodeMismatch(t *testing.T) {
	bad := `
name: "bad-pending"
version: "1.0.0"
ledgers: { inventory: { code: 1000, unit: "rooms" } }
accounts: {
	A: { code: 100, prefix: "a", ledger: "inventory", key: [] }
	B: { code: 101, prefix: "b", ledger: "inventory", key: [] }
}
flows: {
	Hold: {
		opcode: 20
		fields: { n: { type: "uint", required: true } }
		transfers: [{ leg: "hold", code: 20, mode: "pending", debit: "A", credit: "B", amount: "n" }]
	}
	Confirm: {
		opcode: 21
		fields: { h: { type: "uint", required: true } }
		transfers: [{ leg: "confirm", code: 21, mode: "post_pending", ledger: "inventory", pending_leg: "hold", pending_event_id: "h" }]
	}
}
`
	_, err := spec.LoadString(bad)
	if err == nil || !strings.Contains(err.Error(), "TransferPendingTransferHasDifferentCode") {
		t.Fatalf("expected pending code mismatch error, got: %v", err)
	}
}

func TestDiff_SafeVsBreaking(t *testing.T) {
	baseRes, err := spec.LoadString(minimalValidCUE)
	if err != nil {
		t.Fatalf("base load: %v", err)
	}

	// Safe change: add a new ledger.
	safeCUE := minimalValidCUE + "\nledgers: USD: { code: 840, unit: \"cents\" }\n"
	safeRes, err := spec.LoadString(safeCUE)
	if err != nil {
		t.Fatalf("safe load: %v", err)
	}
	report := spec.Diff(baseRes.Spec, safeRes.Spec)
	if report.HasBreaking() {
		t.Errorf("expected no breaking changes, got:\n%s", report.String())
	}
	if len(report.Changes) == 0 {
		t.Error("expected at least 1 SAFE change")
	}

	// Breaking change: mutate Pool key layout.
	breaking := strings.Replace(minimalValidCUE, `key: ["vendor_id", "date"]`, `key: ["vendor_id", "date", "extra"]`, 1)
	breakRes, err := spec.LoadString(breaking)
	if err != nil {
		t.Fatalf("breaking load: %v", err)
	}
	report2 := spec.Diff(baseRes.Spec, breakRes.Spec)
	if !report2.HasBreaking() {
		t.Errorf("expected BREAKING change for key mutation, got:\n%s", report2.String())
	}
}
