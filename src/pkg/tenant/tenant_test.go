package tenant_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/tenant"
)

const freightEscrowCUE = `
name: "freight-escrow"
version: "1.0.0"
description: "Freight shipment escrow ledger"

ledgers: {
	USD: { code: 840, unit: "cents" }
}

accounts: {
	ShipperWallet: {
		code: 100
		prefix: "shipper_wallet"
		ledger: "USD"
		key: ["shipper_id"]
	}
	ShipmentEscrow: {
		code: 101
		prefix: "shipment_escrow"
		ledger: "USD"
		key: ["shipment_id"]
		flags: ["debits_must_not_exceed_credits"]
		views: {
			locked: "credits_posted - debits_posted"
		}
	}
}

flows: {
	LockEscrow: {
		opcode: 10
		description: "Locks freight funds from shipper into shipment escrow"
		fields: {
			shipper_id:  { type: "string", required: true }
			shipment_id: { type: "string", required: true }
			amount:      { type: "uint",   required: true, min: 1 }
		}
		transfers: [{
			leg: "lock_escrow"
			code: 10
			debit: "ShipperWallet"
			credit: "ShipmentEscrow"
			amount: "amount"
		}]
	}
}
`

func doReq(t *testing.T, srv http.Handler, method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("marshal: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestMultiTenant_HardIsolation_Commands_OpenAPI_And_LiveOnboarding(t *testing.T) {
	// Deliberately share ONE Simulator across ALL tenants to prove cryptographic
	// TigerBeetle account & transfer isolation!
	sharedBackend := executor.NewSimBackend(engine.NewSimulator())
	reg := tenant.NewRegistry(
		func(string) executor.LedgerBackend { return sharedBackend },
		func(string) corestore.Repository { return corestore.NewMemoryStore() },
		time.Second,
	)

	travelDir := filepath.Join("..", "..", "..", "configs", "travel")
	if _, err := reg.RegisterDir(context.Background(), "tenant-a", travelDir); err != nil {
		t.Fatalf("RegisterDir tenant-a: %v", err)
	}
	if _, err := reg.RegisterDir(context.Background(), "tenant-b", travelDir); err != nil {
		t.Fatalf("RegisterDir tenant-b: %v", err)
	}

	srv := tenant.NewServer(reg)

	// 1. Both tenants submit IDENTICAL event_id=1 and vendor/hotel/date/room using flat command JSON + X-Event-Id,
	//    with DIFFERENT room counts (10 vs 3) -> MUST NOT collide or leak in shared TB!
	rA := doReq(t, srv, http.MethodPost, "/v1/tenants/tenant-a/commands/AllotmentLoaded", map[string]any{
		"vendor_id": "v1", "hotel_code": "H1", "room_type": "STD",
		"business_date": "2026-06-01", "rooms": 10, "contract_id": "C1",
	}, map[string]string{"X-Event-Id": "1"})
	if rA.Code != http.StatusOK {
		t.Fatalf("tenant-a AllotmentLoaded: %d %s", rA.Code, rA.Body.String())
	}

	rB := doReq(t, srv, http.MethodPost, "/v1/tenants/tenant-b/commands/AllotmentLoaded", map[string]any{
		"vendor_id": "v1", "hotel_code": "H1", "room_type": "STD",
		"business_date": "2026-06-01", "rooms": 3, "contract_id": "C1",
	}, map[string]string{"X-Event-Id": "1"})
	if rB.Code != http.StatusOK {
		t.Fatalf("tenant-b AllotmentLoaded: %d %s", rB.Code, rB.Body.String())
	}

	// Verify completely isolated balances.
	qA := doReq(t, srv, http.MethodGet, "/v1/tenants/tenant-a/accounts/VendorInventory?vendor_id=v1&business_date=2026-06-01&hotel_code=H1&room_type=STD", nil, nil)
	qB := doReq(t, srv, http.MethodGet, "/v1/tenants/tenant-b/accounts/VendorInventory?vendor_id=v1&business_date=2026-06-01&hotel_code=H1&room_type=STD", nil, nil)
	var accA, accB struct {
		TBAccountID string           `json:"tb_account_id"`
		Views       map[string]int64 `json:"views"`
	}
	_ = json.Unmarshal(qA.Body.Bytes(), &accA)
	_ = json.Unmarshal(qB.Body.Bytes(), &accB)
	if accA.TBAccountID == accB.TBAccountID {
		t.Fatalf("ISOLATION FAILURE: tenant-a and tenant-b derived identical TB account ID %s", accA.TBAccountID)
	}
	if accA.Views["available"] != 10 || accB.Views["available"] != 3 {
		t.Fatalf("ISOLATION FAILURE: tenant-a avail=%d (want 10), tenant-b avail=%d (want 3)", accA.Views["available"], accB.Views["available"])
	}

	// 2. Auto-generated Command Catalog & OpenAPI 3.1 spec expose all 21 travel commands.
	cmdRec := doReq(t, srv, http.MethodGet, "/v1/tenants/tenant-a/commands", nil, nil)
	if cmdRec.Code != http.StatusOK {
		t.Fatalf("GET commands: %d", cmdRec.Code)
	}
	var cmdBody struct {
		Commands []engine.CommandDescriptor `json:"commands"`
	}
	_ = json.Unmarshal(cmdRec.Body.Bytes(), &cmdBody)
	if len(cmdBody.Commands) != 21 {
		t.Fatalf("expected 21 commands for travel pack, got %d", len(cmdBody.Commands))
	}

	oaRec := doReq(t, srv, http.MethodGet, "/v1/tenants/tenant-a/openapi.json", nil, nil)
	if oaRec.Code != http.StatusOK {
		t.Fatalf("GET openapi.json: %d", oaRec.Code)
	}
	var oa map[string]any
	_ = json.Unmarshal(oaRec.Body.Bytes(), &oa)
	if oa["openapi"] != "3.1.0" {
		t.Fatalf("openapi=%v, want 3.1.0", oa["openapi"])
	}
	paths := oa["paths"].(map[string]any)
	for _, wantPath := range []string{
		"/v1/tenants/tenant-a/commands/BookingPaid",
		"/v1/tenants/tenant-a/commands/MultiNightHeld",
		"/v1/tenants/tenant-a/commands/FXRefundSettled",
		"/v1/tenants/tenant-a/commands/DisputeLost",
		"/v1/tenants/tenant-a/accounts/VendorInventory",
	} {
		if _, ok := paths[wantPath]; !ok {
			t.Errorf("OpenAPI spec missing expected path %q", wantPath)
		}
	}

	// 3. Live Tenant Onboarding (zero restart): onboard a completely different domain ("freight")!
	onb := doReq(t, srv, http.MethodPost, "/v1/admin/tenants/freight", map[string]any{
		"cue_source": freightEscrowCUE,
	}, nil)
	if onb.Code != http.StatusCreated {
		t.Fatalf("onboard freight tenant: %d %s", onb.Code, onb.Body.String())
	}

	// Immediately invoke freight's business command POST /v1/tenants/freight/commands/LockEscrow!
	lockRec := doReq(t, srv, http.MethodPost, "/v1/tenants/freight/commands/LockEscrow", map[string]any{
		"shipper_id": "SHP-1", "shipment_id": "LOAD-99", "amount": 250000,
	}, map[string]string{"X-Event-Id": "1"})
	if lockRec.Code != http.StatusOK {
		t.Fatalf("freight LockEscrow: %d %s", lockRec.Code, lockRec.Body.String())
	}

	qEsc := doReq(t, srv, http.MethodGet, "/v1/tenants/freight/accounts/ShipmentEscrow?shipment_id=LOAD-99", nil, nil)
	var escAcc struct {
		Views map[string]int64 `json:"views"`
	}
	_ = json.Unmarshal(qEsc.Body.Bytes(), &escAcc)
	if escAcc.Views["locked"] != 250000 {
		t.Fatalf("ShipmentEscrow locked=%d, want 250000", escAcc.Views["locked"])
	}

	// 4. Independent hot-swap: add ES market to tenant-a ONLY -> tenant-a accepts ES, tenant-b rejects ES!
	actRec := doReq(t, srv, http.MethodGet, "/v1/tenants/tenant-a/admin/configs/active", nil, nil)
	var activeResp struct {
		CUESource string `json:"cue_source"`
	}
	_ = json.Unmarshal(actRec.Body.Bytes(), &activeResp)
	esCUE := strings.Replace(activeResp.CUESource,
		`GB: { currency: "GBP", tax_tier: "2000", tax_type: "VAT" }`,
		"GB: { currency: \"GBP\", tax_tier: \"2000\", tax_type: \"VAT\" }\n\t\tES: { currency: \"EUR\", tax_tier: \"2100\", tax_type: \"VAT\" }",
		1)
	sw := doReq(t, srv, http.MethodPost, "/v1/tenants/tenant-a/admin/configs/activate", map[string]any{"cue_source": esCUE}, nil)
	if sw.Code != http.StatusOK {
		t.Fatalf("activate ES on tenant-a: %d %s", sw.Code, sw.Body.String())
	}

	esPayload := map[string]any{
		"booking_ref": "BK-ES", "legal_market": "ES", "vendor_id": "v1",
		"correlated_event_id": 1, "gross_collected": 10000, "vendor_cost": 8000,
		"markup_amount": 1653, "tax_amount": 347, "booking_date": "2026-06-20",
	}
	if r := doReq(t, srv, http.MethodPost, "/v1/tenants/tenant-a/commands/BookingPaid", esPayload, map[string]string{"X-Event-Id": "50"}); r.Code != http.StatusOK {
		t.Fatalf("tenant-a should accept ES after activation, got %d %s", r.Code, r.Body.String())
	}
	if r := doReq(t, srv, http.MethodPost, "/v1/tenants/tenant-b/commands/BookingPaid", esPayload, map[string]string{"X-Event-Id": "50"}); r.Code != http.StatusBadRequest {
		t.Fatalf("tenant-b must still reject ES (isolated config), got %d %s", r.Code, r.Body.String())
	}
}
