package coreapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/travel-recon/recon/pkg/coreapi"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/recon"
	"github.com/travel-recon/recon/pkg/spec"
)

func newTestServer(t *testing.T) *coreapi.Server {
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
	exec := executor.New(eng, backend, repo)
	return coreapi.New(exec, recon.NewRunner(exec), loaded.ContentHash)
}

func doReq(t *testing.T, srv http.Handler, method, path string, body any) *httptest.ResponseRecorder {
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
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestCoreAPI_EndToEndCrossCurrencyAndReconcile(t *testing.T) {
	srv := newTestServer(t)

	// 1. Health & Spec endpoints.
	rec := doReq(t, srv, http.MethodGet, "/healthz", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, srv, http.MethodGet, "/v1/spec", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/spec: status=%d", rec.Code)
	}

	// 2. Load allotment + overbooking 409 check.
	rec = doReq(t, srv, http.MethodPost, "/v1/events/AllotmentLoaded", map[string]any{
		"event_id": 1,
		"payload": map[string]any{
			"vendor_id": "v-taj", "hotel_code": "TAJ-MUM", "room_type": "STD",
			"business_date": "2026-06-10", "rooms": 2, "contract_id": "CTR-1",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("AllotmentLoaded status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = doReq(t, srv, http.MethodPost, "/v1/events/InventoryHeld", map[string]any{
		"event_id": 2,
		"payload": map[string]any{
			"booking_ref": "BK-OVER", "vendor_id": "v-taj", "hotel_code": "TAJ-MUM",
			"room_type": "STD", "business_date": "2026-06-10", "room_count": 5,
		},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("overbook status=%d, want 409 (body=%s)", rec.Code, rec.Body.String())
	}

	// 3. Cross-currency BookingPaid (DE/EUR guest -> INR vendor) + FXSettled.
	rec = doReq(t, srv, http.MethodPost, "/v1/events/BookingPaid", map[string]any{
		"event_id": 10,
		"payload": map[string]any{
			"booking_ref": "BK-DE-10", "legal_market": "DE", "vendor_id": "v-taj",
			"vendor_currency": "INR", "correlated_event_id": 1,
			"gross_collected": 10000, "vendor_cost_sell": 8000, "vendor_cost": 720000,
			"markup_amount": 1681, "tax_amount": 319, "booking_date": "2026-06-10",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("BookingPaid status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = doReq(t, srv, http.MethodPost, "/v1/events/FXSettled", map[string]any{
		"event_id": 11,
		"payload": map[string]any{
			"sell_currency": "EUR", "vendor_currency": "INR", "booking_date": "2026-06-10",
			"booked_sell_amount": 8000, "actual_sell_amount": 7900, "buy_amount": 720000,
			"fx_gain_amount": 100,
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("FXSettled status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Query derived views via generic GET /v1/accounts/{account}.
	rec = doReq(t, srv, http.MethodGet, "/v1/accounts/FXGainLoss?sell_currency=EUR&booking_date=2026-06-10", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET FXGainLoss status=%d body=%s", rec.Code, rec.Body.String())
	}
	var accBody struct {
		Views map[string]int64 `json:"views"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &accBody); err != nil {
		t.Fatalf("decode FXGainLoss: %v", err)
	}
	if accBody.Views["net_gain_loss"] != 100 {
		t.Fatalf("FXGainLoss net_gain_loss=%d, want 100", accBody.Views["net_gain_loss"])
	}

	// 5. Trigger reconciliation via POST /v1/reconcile.
	rec = doReq(t, srv, http.MethodPost, "/v1/reconcile", map[string]any{
		"session_ref":  "API-RECON-1",
		"scope":        "all",
		"triggered_by": "api-test",
		"records": []map[string]any{
			{
				"account":  "VendorPayable",
				"params":   map[string]string{"vendor_id": "v-taj", "booking_date": "2026-06-10", "vendor_currency": "INR"},
				"expected": map[string]int64{"net_balance": 720000},
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/reconcile status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Verify outbox populated: 2 (AllotmentLoaded) + 5 (BookingPaid FX) + 3 (FXSettled w/ gain) = 10 entries.
	rec = doReq(t, srv, http.MethodGet, "/v1/outbox?limit=50", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/outbox status=%d", rec.Code)
	}
	var obBody struct {
		Entries []any `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &obBody); err != nil {
		t.Fatalf("decode outbox: %v", err)
	}
	if len(obBody.Entries) != 10 {
		t.Fatalf("outbox entries=%d, want 10", len(obBody.Entries))
	}
}
