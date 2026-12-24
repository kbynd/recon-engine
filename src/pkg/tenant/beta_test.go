package tenant_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/travel-recon/recon/pkg/auth"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/metrics"
	"github.com/travel-recon/recon/pkg/spec"
	"github.com/travel-recon/recon/pkg/tenant"
)

func doAuthReq(t *testing.T, srv http.Handler, method, path, token string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestBeta_AuthTenantIsolationAuditAndOutboxAck(t *testing.T) {
	ctx := context.Background()
	sharedSim := executor.NewSimBackend(engine.NewSimulator())
	platform := corestore.NewMemoryPlatformStore()

	reg := tenant.NewRegistry(
		func(string) executor.LedgerBackend { return sharedSim },
		func(tid string) corestore.Repository { return platform.ForTenant(tid) },
		5*time.Second,
	)
	if _, err := reg.RegisterDir(ctx, "travel-in", "../../../configs/travel"); err != nil {
		t.Fatalf("register travel-in: %v", err)
	}
	if _, err := reg.RegisterDir(ctx, "travel-eu", "../../../configs/travel"); err != nil {
		t.Fatalf("register travel-eu: %v", err)
	}

	const adminSecret = "beta-super-secret-admin-key"
	authMgr := auth.NewManager(adminSecret, platform)
	prom := metrics.New(func() []metrics.TenantSnapshot {
		var out []metrics.TenantSnapshot
		for _, s := range reg.List() {
			if rt, ok := reg.Get(s.TenantID); ok {
				out = append(out, metrics.TenantSnapshot{TenantID: rt.ID, ExecStats: rt.Exec.Stats()})
			}
		}
		return out
	})
	srv := tenant.NewServerWithOptions(reg, tenant.ServerOptions{
		Auth:     authMgr,
		Platform: platform,
		Metrics:  prom,
	})

	// 1. Unauthenticated requests must be rejected with 401 + structured error + X-Request-Id.
	rec := doAuthReq(t, srv, "GET", "/v1/tenants", "", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /v1/tenants, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Request-Id") == "" {
		t.Fatalf("expected X-Request-Id header")
	}
	rec = doAuthReq(t, srv, "POST", "/v1/tenants/travel-in/commands/AllotmentLoaded", "", map[string]any{}, map[string]string{"X-Event-Id": "1"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated command, got %d", rec.Code)
	}

	// 2. Admin issues a scoped API key for travel-in.
	rec = doAuthReq(t, srv, "POST", "/v1/admin/tenants/travel-in/keys", adminSecret, map[string]any{"label": "staging-booking-svc"}, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("issue key failed (%d): %s", rec.Code, rec.Body.String())
	}
	var keyResp struct {
		ID     int64  `json:"id"`
		APIKey string `json:"api_key"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &keyResp)
	if !strings.HasPrefix(keyResp.APIKey, "rcn_") {
		t.Fatalf("unexpected api key format: %q", keyResp.APIKey)
	}

	// 3. travel-in key succeeds on travel-in command.
	rec = doAuthReq(t, srv, "POST", "/v1/tenants/travel-in/commands/AllotmentLoaded", keyResp.APIKey, map[string]any{
		"vendor_id": "V1", "hotel_code": "H1", "room_type": "DLX", "business_date": "2026-11-01", "rooms": 10, "contract_id": "C1",
	}, map[string]string{"X-Event-Id": "101"})
	if rec.Code != http.StatusOK {
		t.Fatalf("travel-in command failed (%d): %s", rec.Code, rec.Body.String())
	}

	// 4. travel-in key MUST be rejected with 403 Forbidden on travel-eu!
	rec = doAuthReq(t, srv, "POST", "/v1/tenants/travel-eu/commands/AllotmentLoaded", keyResp.APIKey, map[string]any{
		"vendor_id": "V1", "hotel_code": "H1", "room_type": "DLX", "business_date": "2026-11-01", "rooms": 10, "contract_id": "C1",
	}, map[string]string{"X-Event-Id": "101"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for cross-tenant key, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. travel-in key MUST be rejected with 401 on admin endpoints.
	rec = doAuthReq(t, srv, "GET", "/v1/admin/audit", keyResp.APIKey, nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for tenant key on admin endpoint, got %d", rec.Code)
	}

	// 6. Outbox pull + HTTP ack works cleanly with travel-in key.
	rec = doAuthReq(t, srv, "GET", "/v1/tenants/travel-in/outbox", keyResp.APIKey, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET outbox failed (%d): %s", rec.Code, rec.Body.String())
	}
	var obResp struct {
		Entries []corestore.OutboxEntry `json:"entries"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &obResp)
	if len(obResp.Entries) != 2 {
		t.Fatalf("expected 2 unpublished outbox entries, got %d", len(obResp.Entries))
	}
	ids := []int64{obResp.Entries[0].ID, obResp.Entries[1].ID}
	rec = doAuthReq(t, srv, "POST", "/v1/tenants/travel-in/outbox/ack", keyResp.APIKey, map[string]any{"ids": ids}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST outbox/ack failed (%d): %s", rec.Code, rec.Body.String())
	}
	rec = doAuthReq(t, srv, "GET", "/v1/tenants/travel-in/outbox", keyResp.APIKey, nil, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &obResp)
	if len(obResp.Entries) != 0 {
		t.Fatalf("expected 0 unpublished outbox entries after ack, got %d", len(obResp.Entries))
	}

	// 7. Revoke travel-in key -> immediately rejected with 401!
	rec = doAuthReq(t, srv, "DELETE", fmt.Sprintf("/v1/admin/tenants/travel-in/keys/%d", keyResp.ID), adminSecret, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke key failed (%d): %s", rec.Code, rec.Body.String())
	}
	rec = doAuthReq(t, srv, "GET", "/v1/tenants/travel-in/commands", keyResp.APIKey, nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after key revocation, got %d", rec.Code)
	}

	// 8. Admin audit log recorded key creation and revocation.
	rec = doAuthReq(t, srv, "GET", "/v1/admin/audit", adminSecret, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET audit failed (%d): %s", rec.Code, rec.Body.String())
	}
	var auditResp struct {
		Entries []corestore.AuditLogEntry `json:"entries"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &auditResp)
	if len(auditResp.Entries) < 2 {
		t.Fatalf("expected >= 2 audit entries (create + revoke), got %d", len(auditResp.Entries))
	}

	// 9. Prometheus /metrics scrape exposes commands, transfers, and active tenants.
	rec = doAuthReq(t, srv, "GET", "/metrics", "", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics failed (%d)", rec.Code)
	}
	metricsText := rec.Body.String()
	for _, want := range []string{"recon_commands_total", "recon_command_transfers_total", "recon_tenants_active 2", "recon_outbox_relayed_total"} {
		if !strings.Contains(metricsText, want) {
			t.Fatalf("expected %q in Prometheus /metrics output", want)
		}
	}
}

func TestBeta_RestartPersistenceRestoresOnboardedTenantAndHotSwappedConfig(t *testing.T) {
	ctx := context.Background()
	sharedSim := executor.NewSimBackend(engine.NewSimulator())
	platform := corestore.NewMemoryPlatformStore()

	// --- Boot 1: register travel-in, hot-swap adding Spain (ES) market, AND onboard a new "freight" tenant ---
	reg1 := tenant.NewRegistry(
		func(string) executor.LedgerBackend { return sharedSim },
		func(tid string) corestore.Repository { return platform.ForTenant(tid) },
		5*time.Second,
	)
	if _, err := reg1.RegisterDir(ctx, "travel-in", "../../../configs/travel"); err != nil {
		t.Fatalf("register travel-in: %v", err)
	}
	srv1 := tenant.NewServerWithOptions(reg1, tenant.ServerOptions{Platform: platform})

	baseCUE, err := spec.ReadDirSource("../../../configs/travel")
	if err != nil {
		t.Fatalf("ReadDirSource: %v", err)
	}
	upgradedCUE := strings.Replace(baseCUE,
		`GB: { currency: "GBP", tax_tier: "2000", tax_type: "VAT" }`,
		"GB: { currency: \"GBP\", tax_tier: \"2000\", tax_type: \"VAT\" }\n\t\tES: { currency: \"EUR\", tax_tier: \"2100\", tax_type: \"VAT\" }",
		1,
	)
	rec := doAuthReq(t, srv1, "POST", "/v1/tenants/travel-in/admin/configs/activate", "", map[string]any{"cue_source": upgradedCUE}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("activate upgraded CUE failed (%d): %s", rec.Code, rec.Body.String())
	}

	freightCUE := `
package freight
name: "freight-escrow"
version: "1.0.0"
ledgers: { USD: { code: 840, unit: "cents" } }
accounts: {
	ShipperWallet: { code: 100, ledger: "USD", prefix: "shipper", key: ["shipper_id"] }
	EscrowHold:    { code: 101, ledger: "USD", prefix: "escrow",  key: ["shipment_id"] }
}
flows: {
	LockEscrow: {
		opcode: 10
		fields: {
			shipper_id:  { type: "string", required: true }
			shipment_id: { type: "string", required: true }
			amount:      { type: "uint",   required: true, min: 1 }
		}
		transfers: [{ leg: "lock", code: 10, debit: "ShipperWallet", credit: "EscrowHold", amount: "amount" }]
	}
}
`
	rec = doAuthReq(t, srv1, "POST", "/v1/admin/tenants/freight", "", map[string]any{"cue_source": freightCUE}, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("onboard freight failed (%d): %s", rec.Code, rec.Body.String())
	}

	// --- Boot 2 (simulated process restart!): brand-new Registry restores everything from PlatformStore ---
	reg2 := tenant.NewRegistry(
		func(string) executor.LedgerBackend { return sharedSim },
		func(tid string) corestore.Repository { return platform.ForTenant(tid) },
		5*time.Second,
	)
	restored, err := reg2.BootstrapFromStore(ctx, platform)
	if err != nil {
		t.Fatalf("BootstrapFromStore: %v", err)
	}
	if restored != 2 {
		t.Fatalf("expected 2 tenants restored (freight + travel-in), got %d", restored)
	}

	srv2 := tenant.NewServerWithOptions(reg2, tenant.ServerOptions{Platform: platform})

	// Verify live-onboarded "freight" survived restart!
	rec = doAuthReq(t, srv2, "POST", "/v1/tenants/freight/commands/LockEscrow", "", map[string]any{
		"shipper_id": "SHP-1", "shipment_id": "LOAD-99", "amount": 50000,
	}, map[string]string{"X-Event-Id": "777"})
	if rec.Code != http.StatusOK {
		t.Fatalf("restored freight LockEscrow failed (%d): %s", rec.Code, rec.Body.String())
	}

	// Verify hot-swapped Spain (ES) market on travel-in survived restart!
	rec = doAuthReq(t, srv2, "POST", "/v1/tenants/travel-in/commands/BookingPaid", "", map[string]any{
		"booking_ref": "BK-ES-RESTART", "legal_market": "ES", "vendor_id": "V1", "vendor_currency": "EUR",
		"correlated_event_id": 888,
		"gross_collected": 12100, "vendor_cost_sell": 8000, "markup_amount": 2000, "tax_amount": 2100,
		"vendor_cost": 8000, "booking_date": "2026-11-01",
	}, map[string]string{"X-Event-Id": "888"})
	if rec.Code != http.StatusOK {
		t.Fatalf("restored ES market BookingPaid failed (%d): %s", rec.Code, rec.Body.String())
	}
}
