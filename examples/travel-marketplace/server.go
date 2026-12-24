package marketplace

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
)

//go:embed ui/*
var uiFiles embed.FS

// Server exposes the interactive B2B Travel Marketplace web UI and JSON API.
type Server struct {
	mp  *Marketplace
	mux *http.ServeMux
}

// NewServer creates the Marketplace HTTP handler.
func NewServer(mp *Marketplace) *Server {
	s := &Server{mp: mp, mux: http.NewServeMux()}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	s.mux.HandleFunc("GET /api/state", s.handleState)
	s.mux.HandleFunc("POST /api/quote", s.handleQuote)
	s.mux.HandleFunc("POST /api/bookings/hold", s.handleHold)
	s.mux.HandleFunc("POST /api/bookings/instant", s.handleInstant)
	s.mux.HandleFunc("POST /api/bookings/{ref}/confirm", s.handleConfirm)
	s.mux.HandleFunc("POST /api/bookings/{ref}/void", s.handleVoid)
	s.mux.HandleFunc("POST /api/bookings/{ref}/cancel", s.handleCancel)
	s.mux.HandleFunc("POST /api/agents/{id}/fund", s.handleFundAgent)
	s.mux.HandleFunc("POST /api/agents/{id}/pay-commission", s.handlePayCommission)
	s.mux.HandleFunc("POST /api/suppliers/{id}/allotment", s.handleAllotment)
	s.mux.HandleFunc("POST /api/suppliers/{id}/settle", s.handleSettleSupplier)
	s.mux.HandleFunc("POST /api/fx/settle", s.handleSettleFX)
	s.mux.HandleFunc("POST /api/reconcile", s.handleReconcile)
	s.mux.HandleFunc("POST /api/reconcile/exceptions/{id}/resolve", s.handleResolveDrift)
	s.mux.HandleFunc("POST /api/sim/toggle", s.handleToggleSim)

	sub, _ := fs.Sub(uiFiles, "ui")
	s.mux.Handle("GET /", http.FileServer(http.FS(sub)))
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	st, err := s.mp.Snapshot(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleQuote(w http.ResponseWriter, r *http.Request) {
	var req HoldRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Rooms <= 0 {
		req.Rooms = 1
	}
	a, ok := s.mp.agentMap[req.AgentID]
	if !ok {
		writeErr(w, http.StatusBadRequest, "unknown agent")
		return
	}
	sup, _, rt, err := s.mp.findRoom(req.SupplierID, req.HotelCode, req.RoomType)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"agent_currency":    a.Currency,
		"supplier_currency": sup.Currency,
		"quote":             ComputeQuote(rt.SupplierNetRate, req.Rooms, sup.Currency, a),
	})
}

func (s *Server) handleHold(w http.ResponseWriter, r *http.Request) {
	var req HoldRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b, err := s.mp.HoldInventory(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleInstant(w http.ResponseWriter, r *http.Request) {
	var req HoldRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b, err := s.mp.InstantBook(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleConfirm(w http.ResponseWriter, r *http.Request) {
	b, err := s.mp.ConfirmAndPay(r.Context(), r.PathValue("ref"))
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleVoid(w http.ResponseWriter, r *http.Request) {
	b, err := s.mp.VoidHold(r.Context(), r.PathValue("ref"))
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	b, err := s.mp.CancelBooking(r.Context(), r.PathValue("ref"))
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *Server) handleFundAgent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Amount int64 `json:"amount"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.mp.FundAgentWallet(r.Context(), r.PathValue("id"), req.Amount); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "funded"})
}

func (s *Server) handlePayCommission(w http.ResponseWriter, r *http.Request) {
	amt, err := s.mp.PayAgentCommission(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "paid", "amount": amt})
}

func (s *Server) handleAllotment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HotelCode    string `json:"hotel_code"`
		RoomType     string `json:"room_type"`
		BusinessDate string `json:"business_date"`
		Rooms        int64  `json:"rooms"`
		Revoke       bool   `json:"revoke"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.mp.AdjustAllotment(r.Context(), r.PathValue("id"), req.HotelCode, req.RoomType, req.BusinessDate, req.Rooms, req.Revoke); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleSettleSupplier(w http.ResponseWriter, r *http.Request) {
	amt, err := s.mp.SettleSupplier(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "settled", "amount": amt})
}

func (s *Server) handleSettleFX(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SellCurrency     string `json:"sell_currency"`
		SupplierCurrency string `json:"supplier_currency"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.mp.SettleFX(r.Context(), req.SellCurrency, req.SupplierCurrency)
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SimulateDrift bool `json:"simulate_drift"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	res, err := s.mp.RunReconcile(r.Context(), req.SimulateDrift)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleResolveDrift(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Resolution     string `json:"resolution"`
		SupplierID     string `json:"supplier_id"`
		HotelCode      string `json:"hotel_code"`
		RoomType       string `json:"room_type"`
		BusinessDate   string `json:"business_date"`
		Delta          int64  `json:"delta"`
		CorrectionType string `json:"correction_type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.mp.ResolveDrift(r.Context(), r.PathValue("id"), req.Resolution, req.SupplierID, req.HotelCode, req.RoomType, req.BusinessDate, req.Delta, req.CorrectionType)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleToggleSim(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.mp.ToggleSimulator())
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
