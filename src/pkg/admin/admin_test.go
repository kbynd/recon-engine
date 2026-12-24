package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/travel-recon/recon/pkg/admin"
	"github.com/travel-recon/recon/pkg/coreapi"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/recon"
	"github.com/travel-recon/recon/pkg/spec"
)

func setupAdminServer(t *testing.T) (*coreapi.Server, string) {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "configs", "travel")
	loaded, err := spec.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	cueSrc, err := spec.ReadDirSource(dir)
	if err != nil {
		t.Fatalf("ReadDirSource: %v", err)
	}

	// Verify ReadDirSource round-trips to the exact same ContentHash as LoadDir.
	reloaded, err := spec.LoadString(cueSrc)
	if err != nil {
		t.Fatalf("LoadString(ReadDirSource): %v", err)
	}
	if reloaded.ContentHash != loaded.ContentHash {
		t.Fatalf("hash mismatch between LoadDir (%s) and ReadDirSource (%s)", loaded.ContentHash, reloaded.ContentHash)
	}

	eng, err := engine.Compile(loaded.Spec)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	repo := corestore.NewMemoryStore()
	exec := executor.New(eng, executor.NewSimBackend(engine.NewSimulator()), repo)
	apiSrv := coreapi.New(exec, recon.NewRunner(exec), loaded.ContentHash)

	adminSvc := admin.NewService(exec)
	if err := adminSvc.Bootstrap(context.Background(), cueSrc, loaded); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	adminSvc.RegisterRoutes(apiSrv.Mux())
	return apiSrv, cueSrc
}

func doReq(t *testing.T, srv http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestAdmin_UI_Tables_Simulate_SafeActivate_And_BreakingGate(t *testing.T) {
	srv, baseCUE := setupAdminServer(t)

	// 1. Embedded Configurator UI serves HTML.
	rec := doReq(t, srv, http.MethodGet, "/admin", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Domain Tables") {
		t.Fatalf("GET /admin status=%d", rec.Code)
	}

	// 2. Active config exposes domain tables (markets).
	rec = doReq(t, srv, http.MethodGet, "/v1/admin/configs/active", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET active status=%d", rec.Code)
	}
	var active admin.ActiveConfigResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &active)
	if active.Spec.Tables["markets"]["DE"]["currency"] != "EUR" {
		t.Fatalf("expected DE->EUR in active markets table, got %+v", active.Spec.Tables)
	}

	// 3. Ephemeral simulation runs all 11 travel scenarios + proofs.
	rec = doReq(t, srv, http.MethodPost, "/v1/admin/configs/simulate", map[string]any{"cue_source": baseCUE})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST simulate status=%d body=%s", rec.Code, rec.Body.String())
	}
	var simResp admin.SimulateResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &simResp)
	if !simResp.Valid || simResp.Failed != 0 || simResp.Passed != len(active.Spec.Scenarios) || simResp.Passed < 20 {
		t.Fatalf("unexpected simulate result: valid=%v passed=%d failed=%d", simResp.Valid, simResp.Passed, simResp.Failed)
	}

	// 4. Breaking change (mutating IN currency INR -> USD) is BLOCKED with 409!
	breakingCUE := strings.Replace(baseCUE, `IN: { currency: "INR"`, `IN: { currency: "USD"`, 1)
	rec = doReq(t, srv, http.MethodPost, "/v1/admin/configs/activate", map[string]any{"cue_source": breakingCUE})
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for breaking market currency change, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Safe change (adding Spain ES market) activates LIVE and immediately works on /v1/events/BookingPaid!
	safeCUE := strings.Replace(baseCUE,
		`GB: { currency: "GBP", tax_tier: "2000", tax_type: "VAT" }`,
		"GB: { currency: \"GBP\", tax_tier: \"2000\", tax_type: \"VAT\" }\n\t\tES: { currency: \"EUR\", tax_tier: \"2100\", tax_type: \"VAT\" }",
		1)
	safeCUE = strings.Replace(safeCUE, `version:     "2.2.0"`, `version:     "2.3.0"`, 1)

	rec = doReq(t, srv, http.MethodPost, "/v1/admin/configs/activate", map[string]any{"cue_source": safeCUE})
	if rec.Code != http.StatusOK {
		t.Fatalf("safe activate status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Live engine now immediately accepts legal_market="ES" (EUR, 21% VAT)!
	rec = doReq(t, srv, http.MethodPost, "/v1/events/BookingPaid", map[string]any{
		"event_id": 9901,
		"payload": map[string]any{
			"booking_ref": "BK-ES-1", "legal_market": "ES", "vendor_id": "v-es",
			"correlated_event_id": 1, "gross_collected": 10000, "vendor_cost": 8000,
			"markup_amount": 1653, "tax_amount": 347, "booking_date": "2026-06-20",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("live BookingPaid for newly activated ES market failed: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Verify TaxPayable(ES, 2100) holds 347!
	rec = doReq(t, srv, http.MethodGet, "/v1/accounts/TaxPayable?legal_market=ES&booking_date=2026-06-20&tax_tier=2100&sell_currency=EUR", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET TaxPayable(ES) status=%d body=%s", rec.Code, rec.Body.String())
	}
	var taxAcc struct {
		Views map[string]int64 `json:"views"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &taxAcc)
	if taxAcc.Views["net_liability"] != 347 {
		t.Fatalf("TaxPayable(ES) net_liability=%d, want 347", taxAcc.Views["net_liability"])
	}

	// 6. Version history shows 2 versions: v2.2.0 ACTIVE, v2.1.0 SUPERSEDED.
	rec = doReq(t, srv, http.MethodGet, "/v1/admin/configs/versions", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET versions status=%d", rec.Code)
	}
	var vResp struct {
		Versions []struct {
			Version string `json:"version"`
			Status  string `json:"status"`
		} `json:"versions"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &vResp)
	if len(vResp.Versions) != 2 || vResp.Versions[0].Status != "ACTIVE" || vResp.Versions[1].Status != "SUPERSEDED" {
		t.Fatalf("unexpected version history: %+v", vResp.Versions)
	}
}
