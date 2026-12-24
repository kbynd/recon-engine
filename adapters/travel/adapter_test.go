package travel_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	travel "github.com/travel-recon/travel-adapter"
)

// roundTripFunc lets tests wire travel.EngineClient directly to an in-process
// http.Handler without binding any TCP sockets.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTravelAdapter_VendorRatePlanEnrichAndContractClose(t *testing.T) {
	var emitted []struct {
		Flow    string
		Payload map[string]any
	}

	// Stub recon-engine HTTP handler (records emitted events & returns VendorPayable balance).
	engineMux := http.NewServeMux()
	engineMux.HandleFunc("POST /v1/events/{flow}", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			EventID uint64         `json:"event_id"`
			Payload map[string]any `json:"payload"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		emitted = append(emitted, struct {
			Flow    string
			Payload map[string]any
		}{Flow: r.PathValue("flow"), Payload: body.Payload})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"event_id": body.EventID, "flow": r.PathValue("flow")})
	})
	engineMux.HandleFunc("GET /v1/accounts/VendorPayable", func(w http.ResponseWriter, r *http.Request) {
		bal := int64(0)
		if r.URL.Query().Get("booking_date") == "2026-06-10" {
			bal = 720000
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"account": "VendorPayable",
			"exists":  bal > 0,
			"views":   map[string]int64{"net_balance": bal},
		})
	})

	engineClient := travel.NewEngineClient("http://engine.local").WithHTTPClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			engineMux.ServeHTTP(rec, req)
			resp := rec.Result()
			resp.Body = io.NopCloser(bytes.NewReader(rec.Body.Bytes()))
			return resp, nil
		}),
	})

	srv := travel.NewServer(travel.NewMemoryCatalog(), engineClient)

	do := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. Create vendor, contract, and rate plan.
	if rec := do("POST", "/travel/vendors", map[string]any{
		"vendor_id": "v-taj", "name": "Taj Hotels", "vendor_currency": "INR",
	}); rec.Code != 200 {
		t.Fatalf("create vendor: %d %s", rec.Code, rec.Body.String())
	}

	if rec := do("POST", "/travel/contracts", map[string]any{
		"contract_id": "CTR-1", "vendor_id": "v-taj",
		"effective_from": "2026-06-10", "effective_to": "2026-06-11",
	}); rec.Code != 200 {
		t.Fatalf("create contract: %d %s", rec.Code, rec.Body.String())
	}

	if rec := do("POST", "/travel/rate-plans", map[string]any{
		"rate_plan_id": "RP-1", "contract_id": "CTR-1", "vendor_id": "v-taj",
		"hotel_code": "TAJ-MUM", "room_type_code": "STD",
		"valid_from": "2026-06-01", "valid_to": "2026-06-30",
		"stay_window_start": "2026-06-01", "stay_window_end": "2026-06-30",
		"vendor_cost_per_room": 720000, "markup_amount": 150000,
		"tax_rate_bps": 1800, "vendor_currency": "INR",
	}); rec.Code != 200 {
		t.Fatalf("create rate plan: %d %s", rec.Code, rec.Body.String())
	}

	// 2. Enrich & pay cross-currency booking (DE/EUR guest -> INR vendor).
	rec := do("POST", "/travel/bookings/pay", map[string]any{
		"booking_ref": "BK-DE-1", "legal_market": "DE", "vendor_id": "v-taj",
		"hotel_code": "TAJ-MUM", "room_type": "STD",
		"booking_date": "2026-06-10", "stay_date": "2026-06-15", "rooms": 1,
		"vendor_cost_sell": 8000, "markup_sell": 1681, "tax_rate_bps": 1900,
	})
	if rec.Code != 200 {
		t.Fatalf("enrich & pay: %d %s", rec.Code, rec.Body.String())
	}
	if len(emitted) != 1 || emitted[0].Flow != "BookingPaid" {
		t.Fatalf("expected 1 BookingPaid event, got %+v", emitted)
	}
	if emitted[0].Payload["legal_market"] != "DE" || emitted[0].Payload["vendor_currency"] != "INR" {
		t.Fatalf("unexpected BookingPaid payload: %+v", emitted[0].Payload)
	}

	// 3. Close contract -> rolls up VendorPayable(2026-06-10) via ContractClosed event.
	rec = do("POST", "/travel/contracts/CTR-1/close", map[string]any{"reason": "offboarded"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"rolled_up_dates":1`) {
		t.Fatalf("close contract: %d %s", rec.Code, rec.Body.String())
	}
	if len(emitted) != 2 || emitted[1].Flow != "ContractClosed" {
		t.Fatalf("expected ContractClosed event, got %+v", emitted)
	}
}
