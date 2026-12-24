package travel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"
)

// Server exposes Travel Marketplace domain HTTP routes (vendors, contracts,
// rate plans, booking enrichment, and sample storm seeding) and forwards
// canonical ledger events to recon-engine over HTTP.
type Server struct {
	catalog Catalog
	engine  *EngineClient
	seq     atomic.Uint64
	mux     *http.ServeMux
}

// NewServer creates a Travel Adapter HTTP server.
func NewServer(catalog Catalog, engineClient *EngineClient) *Server {
	s := &Server{
		catalog: catalog,
		engine:  engineClient,
		mux:     http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) nextID() uint64 { return s.seq.Add(1) }

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	s.mux.HandleFunc("POST /travel/vendors", s.handleCreateVendor)
	s.mux.HandleFunc("GET /travel/vendors", s.handleListVendors)
	s.mux.HandleFunc("POST /travel/contracts", s.handleCreateContract)
	s.mux.HandleFunc("POST /travel/contracts/{contract_id}/close", s.handleCloseContract)
	s.mux.HandleFunc("POST /travel/rate-plans", s.handleCreateRatePlan)
	s.mux.HandleFunc("GET /travel/rate-plans", s.handleLookupRatePlan)
	s.mux.HandleFunc("POST /travel/bookings/pay", s.handleEnrichAndPay)
	s.mux.HandleFunc("POST /travel/storm/seed", s.handleStormSeed)
}

func (s *Server) handleCreateVendor(w http.ResponseWriter, r *http.Request) {
	var v Vendor
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if v.VendorID == "" || v.Name == "" || v.VendorCurrency == "" {
		writeErr(w, http.StatusBadRequest, "vendor_id, name, and vendor_currency are required")
		return
	}
	if err := s.catalog.CreateVendor(r.Context(), v); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleListVendors(w http.ResponseWriter, r *http.Request) {
	vendors, err := s.catalog.ListVendors(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"vendors": vendors})
}

func (s *Server) handleCreateContract(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ContractID    string `json:"contract_id"`
		VendorID      string `json:"vendor_id"`
		EffectiveFrom string `json:"effective_from"`
		EffectiveTo   string `json:"effective_to,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	from, err := time.Parse("2006-01-02", req.EffectiveFrom)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid effective_from")
		return
	}
	c := Contract{ContractID: req.ContractID, VendorID: req.VendorID, EffectiveFrom: from}
	if req.EffectiveTo != "" {
		to, err := time.Parse("2006-01-02", req.EffectiveTo)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid effective_to")
			return
		}
		c.EffectiveTo = &to
	}
	if err := s.catalog.CreateContract(r.Context(), c); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// handleCloseContract closes the contract in the travel catalog, queries the
// Core Engine for outstanding daily VendorPayable balances across the contract
// window, and emits a ContractClosed rollup event if any balance > 0.
func (s *Server) handleCloseContract(w http.ResponseWriter, r *http.Request) {
	contractID := r.PathValue("contract_id")
	var req struct {
		Reason       string  `json:"reason"` // offboarded | superseded
		SupersededBy *string `json:"superseded_by,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	c, err := s.catalog.GetContract(r.Context(), contractID)
	if err != nil || c == nil {
		writeErr(w, http.StatusNotFound, "contract not found")
		return
	}
	v, err := s.catalog.GetVendor(r.Context(), c.VendorID)
	if err != nil || v == nil {
		writeErr(w, http.StatusNotFound, "vendor not found")
		return
	}

	end := time.Now().UTC()
	if c.EffectiveTo != nil {
		end = *c.EffectiveTo
	}

	var rows []map[string]any
	for d := c.EffectiveFrom; !d.After(end); d = d.AddDate(0, 0, 1) {
		ds := d.Format("2006-01-02")
		res, err := s.engine.QueryAccount(r.Context(), "VendorPayable", map[string]string{
			"vendor_id":       c.VendorID,
			"booking_date":    ds,
			"vendor_currency": v.VendorCurrency,
		})
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		if bal := res.Views["net_balance"]; bal > 0 {
			rows = append(rows, map[string]any{
				"booking_date": ds,
				"amount":       bal,
			})
		}
	}

	if err := s.catalog.CloseContract(r.Context(), contractID, req.Reason, req.SupersededBy); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if len(rows) > 0 {
		eid := s.nextID()
		if _, err := s.engine.EmitEvent(r.Context(), "ContractClosed", eid, eid, map[string]any{
			"vendor_id":       c.VendorID,
			"contract_id":     contractID,
			"vendor_currency": v.VendorCurrency,
			"reason":          req.Reason,
			"rows":            rows,
		}); err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"contract_id":       contractID,
		"status":            "closed",
		"rolled_up_dates":   len(rows),
		"vendor_currency":   v.VendorCurrency,
	})
}

func (s *Server) handleCreateRatePlan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RatePlanID        string `json:"rate_plan_id"`
		ContractID        string `json:"contract_id"`
		VendorID          string `json:"vendor_id"`
		HotelCode         string `json:"hotel_code"`
		RoomTypeCode      string `json:"room_type_code"`
		ValidFrom         string `json:"valid_from"`
		ValidTo           string `json:"valid_to"`
		StayWindowStart   string `json:"stay_window_start"`
		StayWindowEnd     string `json:"stay_window_end"`
		VendorCostPerRoom int64  `json:"vendor_cost_per_room"`
		MarkupAmount      int64  `json:"markup_amount"`
		TaxRateBps        int    `json:"tax_rate_bps"`
		VendorCurrency    string `json:"vendor_currency"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	vf, err1 := time.Parse("2006-01-02", req.ValidFrom)
	vt, err2 := time.Parse("2006-01-02", req.ValidTo)
	ss, err3 := time.Parse("2006-01-02", req.StayWindowStart)
	se, err4 := time.Parse("2006-01-02", req.StayWindowEnd)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		writeErr(w, http.StatusBadRequest, "invalid date format (want YYYY-MM-DD)")
		return
	}
	rp := RatePlan{
		RatePlanID: req.RatePlanID, ContractID: req.ContractID, VendorID: req.VendorID,
		HotelCode: req.HotelCode, RoomTypeCode: req.RoomTypeCode,
		ValidFrom: vf, ValidTo: vt, StayWindowStart: ss, StayWindowEnd: se,
		VendorCostPerRoom: req.VendorCostPerRoom, MarkupAmount: req.MarkupAmount,
		TaxRateBps: req.TaxRateBps, VendorCurrency: req.VendorCurrency,
	}
	if err := s.catalog.CreateRatePlan(r.Context(), rp); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rp)
}

func (s *Server) handleLookupRatePlan(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rp, err := s.catalog.LookupRatePlan(r.Context(), q.Get("vendor_id"), q.Get("hotel_code"), q.Get("room_type"), q.Get("booking_date"), q.Get("stay_date"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if rp == nil {
		writeErr(w, http.StatusNotFound, "no matching rate plan")
		return
	}
	writeJSON(w, http.StatusOK, rp)
}

// handleEnrichAndPay looks up the contracted RatePlan, computes sell-currency
// pricing (supporting both same-currency and cross-currency bookings with an
// explicit vendor_cost_sell override), and submits BookingPaid to recon-engine.
func (s *Server) handleEnrichAndPay(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BookingRef        string `json:"booking_ref"`
		LegalMarket       string `json:"legal_market"` // IN, DE, FR, GB, US
		VendorID          string `json:"vendor_id"`
		HotelCode         string `json:"hotel_code"`
		RoomTypeCode      string `json:"room_type"`
		BookingDate       string `json:"booking_date"`
		StayDate          string `json:"stay_date"`
		Rooms             int64  `json:"rooms"`
		CorrelatedEventID uint64 `json:"correlated_event_id"`
		// Optional sell-currency overrides for cross-currency FX quotes:
		VendorCostSell int64 `json:"vendor_cost_sell,omitempty"`
		MarkupSell     int64 `json:"markup_sell,omitempty"`
		TaxRateBps     int   `json:"tax_rate_bps,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Rooms <= 0 {
		req.Rooms = 1
	}
	if req.BookingDate == "" {
		req.BookingDate = time.Now().UTC().Format("2006-01-02")
	}
	rp, err := s.catalog.LookupRatePlan(r.Context(), req.VendorID, req.HotelCode, req.RoomTypeCode, req.BookingDate, req.StayDate)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if rp == nil {
		writeErr(w, http.StatusNotFound, "no matching rate plan")
		return
	}

	vendorCost := rp.VendorCostPerRoom * req.Rooms
	vendorCostSell := req.VendorCostSell
	if vendorCostSell == 0 {
		vendorCostSell = vendorCost
	}
	markup := req.MarkupSell
	if markup == 0 {
		markup = rp.MarkupAmount * req.Rooms
	}
	taxBps := req.TaxRateBps
	if taxBps == 0 {
		taxBps = rp.TaxRateBps
	}
	taxAmt := (markup * int64(taxBps)) / 10000
	gross := vendorCostSell + markup + taxAmt

	eid := s.nextID()
	corr := req.CorrelatedEventID
	if corr == 0 {
		corr = eid
	}
	res, err := s.engine.EmitEvent(r.Context(), "BookingPaid", eid, corr, map[string]any{
		"booking_ref":         req.BookingRef,
		"legal_market":        req.LegalMarket,
		"vendor_id":           req.VendorID,
		"vendor_currency":     rp.VendorCurrency,
		"correlated_event_id": corr,
		"gross_collected":     gross,
		"vendor_cost":         vendorCost,
		"vendor_cost_sell":    vendorCostSell,
		"markup_amount":       markup,
		"tax_amount":          taxAmt,
		"booking_date":        req.BookingDate,
		"tax_rate_bps":        taxBps,
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rate_plan_id": rp.RatePlanID,
		"engine":       res,
	})
}

// handleStormSeed seeds a sample vendor/contract/allotment and submits one
// domestic (IN/INR) and one cross-currency (DE/EUR -> INR) booking to recon-engine.
func (s *Server) handleStormSeed(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_ = s.catalog.CreateVendor(ctx, Vendor{VendorID: "v-taj", Name: "Taj Hotels", VendorCurrency: "INR"})

	allotID := s.nextID()
	if _, err := s.engine.EmitEvent(ctx, "AllotmentLoaded", allotID, allotID, map[string]any{
		"vendor_id": "v-taj", "hotel_code": "TAJ-MUM", "room_type": "STD",
		"business_date": "2026-06-15", "rooms": 20, "contract_id": "CTR-TAJ-2026",
	}); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}

	// Domestic IN/INR booking
	h1 := s.nextID()
	_, _ = s.engine.EmitEvent(ctx, "InventoryHeld", h1, h1, map[string]any{
		"booking_ref": fmt.Sprintf("BK-IN-%d", h1), "vendor_id": "v-taj", "hotel_code": "TAJ-MUM",
		"room_type": "STD", "business_date": "2026-06-15", "room_count": 1,
	})
	c1 := s.nextID()
	_, _ = s.engine.EmitEvent(ctx, "InventoryConfirmed", c1, h1, map[string]any{
		"rows": []map[string]any{{"correlated_event_id": h1, "room_count": 1}},
	})
	p1 := s.nextID()
	_, _ = s.engine.EmitEvent(ctx, "BookingPaid", p1, h1, map[string]any{
		"booking_ref": fmt.Sprintf("BK-IN-%d", h1), "legal_market": "IN", "vendor_id": "v-taj",
		"vendor_currency": "INR", "correlated_event_id": c1,
		"gross_collected": 10000, "vendor_cost": 8000, "markup_amount": 1695, "tax_amount": 305,
		"booking_date": "2026-06-15",
	})

	// Cross-currency DE/EUR -> INR booking
	h2 := s.nextID()
	_, _ = s.engine.EmitEvent(ctx, "InventoryHeld", h2, h2, map[string]any{
		"booking_ref": fmt.Sprintf("BK-DE-%d", h2), "vendor_id": "v-taj", "hotel_code": "TAJ-MUM",
		"room_type": "STD", "business_date": "2026-06-15", "room_count": 1,
	})
	c2 := s.nextID()
	_, _ = s.engine.EmitEvent(ctx, "InventoryConfirmed", c2, h2, map[string]any{
		"rows": []map[string]any{{"correlated_event_id": h2, "room_count": 1}},
	})
	p2 := s.nextID()
	_, _ = s.engine.EmitEvent(ctx, "BookingPaid", p2, h2, map[string]any{
		"booking_ref": fmt.Sprintf("BK-DE-%d", h2), "legal_market": "DE", "vendor_id": "v-taj",
		"vendor_currency": "INR", "correlated_event_id": c2,
		"gross_collected": 10000, "vendor_cost_sell": 8000, "vendor_cost": 720000,
		"markup_amount": 1681, "tax_amount": 319, "booking_date": "2026-06-15",
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"seeded_events": []uint64{allotID, h1, c1, p1, h2, c2, p2},
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
