package admin

import (
	"embed"
	"encoding/json"
	"errors"
	"net/http"
)

//go:embed ui/index.html
var uiFS embed.FS

// RegisterRoutes mounts the Runtime Configurator API (/v1/admin/configs/...)
// and embedded Configurator UI (/admin) onto mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin", s.handleUI)
	mux.HandleFunc("GET /v1/admin/configs/active", s.handleGetActive)
	mux.HandleFunc("GET /v1/admin/configs/versions", s.handleListVersions)
	mux.HandleFunc("POST /v1/admin/configs/validate", s.handleValidate)
	mux.HandleFunc("POST /v1/admin/configs/simulate", s.handleSimulate)
	mux.HandleFunc("POST /v1/admin/configs/draft", s.handleSaveDraft)
	mux.HandleFunc("POST /v1/admin/configs/activate", s.handleActivate)
}

func (s *Service) handleUI(w http.ResponseWriter, r *http.Request) {
	ServeUI(w, r)
}

// ServeUI serves the embedded multi-tenant Configurator UI HTML page.
func ServeUI(w http.ResponseWriter, _ *http.Request) {
	html, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		http.Error(w, "ui asset missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(html)
}

func (s *Service) handleGetActive(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.GetActive())
}

func (s *Service) handleListVersions(w http.ResponseWriter, r *http.Request) {
	versions, err := s.ListVersions(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": versions})
}

func (s *Service) handleValidate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CUESource string `json:"cue_source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	res := s.Validate(req.CUESource)
	status := http.StatusOK
	if !res.Valid {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, res)
}

func (s *Service) handleSimulate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CUESource string `json:"cue_source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	res := s.Simulate(req.CUESource)
	status := http.StatusOK
	if !res.Valid {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, res)
}

func (s *Service) handleSaveDraft(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CUESource string `json:"cue_source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	cv, vr, err := s.SaveDraft(r.Context(), req.CUESource)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, vr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": cv, "validation": vr})
}

func (s *Service) handleActivate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CUESource     string `json:"cue_source"`
		AllowBreaking bool   `json:"allow_breaking,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	vr, err := s.Activate(r.Context(), req.CUESource, req.AllowBreaking)
	if err != nil {
		if errors.Is(err, ErrBreakingConfigChange) {
			writeJSON(w, http.StatusConflict, vr)
			return
		}
		writeJSON(w, http.StatusBadRequest, vr)
		return
	}
	writeJSON(w, http.StatusOK, vr)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
