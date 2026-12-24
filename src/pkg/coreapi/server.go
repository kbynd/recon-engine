// Package coreapi exposes the domain-agnostic HTTP API for the Core Ledger
// Engine. All routes are driven dynamically by the loaded CUE LedgerSpec.
package coreapi

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/recon"
)

// Server is the domain-agnostic HTTP server for the Core Ledger Engine.
type Server struct {
	exec        *executor.Executor
	recon       *recon.Runner
	contentHash string
	mux         *http.ServeMux
}

// New creates a coreapi.Server wired to exec and reconRunner.
func New(exec *executor.Executor, reconRunner *recon.Runner, contentHash string) *Server {
	s := &Server{
		exec:        exec,
		recon:       reconRunner,
		contentHash: contentHash,
		mux:         http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

// Mux returns the underlying ServeMux so additional route groups (such as
// pkg/admin Runtime Configurator routes) can be mounted cleanly.
func (s *Server) Mux() *http.ServeMux { return s.mux }

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /v1/spec", s.handleSpec)
	s.mux.HandleFunc("POST /v1/events/{flow}", s.handleExecuteEvent)
	s.mux.HandleFunc("GET /v1/accounts/{account}", s.handleQueryAccount)
	s.mux.HandleFunc("GET /v1/outbox", s.handleListOutbox)
	s.mux.HandleFunc("POST /v1/reconcile", s.handleReconcile)
	s.mux.HandleFunc("POST /v1/reconcile/exceptions/{id}/resolve", s.handleResolveException)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	sp := s.exec.Engine().Spec()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"spec_name":    sp.Name,
		"spec_version": sp.Version,
		"content_hash": s.contentHash,
	})
}

func (s *Server) handleSpec(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"content_hash": s.contentHash,
		"spec":         s.exec.Engine().Spec(),
	})
}

func (s *Server) handleExecuteEvent(w http.ResponseWriter, r *http.Request) {
	flowName := r.PathValue("flow")
	var req struct {
		EventID       uint64         `json:"event_id"`
		CorrelationID uint64         `json:"correlation_id,omitempty"`
		EventSource   string         `json:"event_source,omitempty"`
		Timestamp     string         `json:"timestamp,omitempty"`
		Payload       map[string]any `json:"payload"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	var ts time.Time
	if req.Timestamp != "" {
		parsed, err := time.Parse(time.RFC3339, req.Timestamp)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid RFC3339 timestamp: "+err.Error())
			return
		}
		ts = parsed
	}
	env := engine.EventEnvelope{
		EventID:       req.EventID,
		CorrelationID: req.CorrelationID,
		EventSource:   req.EventSource,
		Flow:          flowName,
		Timestamp:     ts,
		Payload:       req.Payload,
	}

	res, err := s.exec.Execute(r.Context(), env)
	if err != nil {
		writeError(w, errorStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleQueryAccount(w http.ResponseWriter, r *http.Request) {
	accountName := r.PathValue("account")
	params := make(map[string]string)
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 {
			params[k] = vals[0]
		}
	}
	meta, views, exists, err := s.exec.QueryAccount(accountName, params)
	if err != nil {
		writeError(w, errorStatus(err), err.Error())
		return
	}
	rawID := meta.ID.Bytes()
	writeJSON(w, http.StatusOK, map[string]any{
		"account":       meta.Name,
		"tb_account_id": hex.EncodeToString(rawID[:]),
		"ledger":        meta.Ledger,
		"code":          meta.Code,
		"key_parts":     meta.KeyParts,
		"exists":        exists,
		"views":         views,
	})
}

func (s *Server) handleListOutbox(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	entries, err := s.exec.Repo().ListUnpublishedOutbox(r.Context(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request) {
	var req recon.SessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	outcome, err := s.recon.RunSession(r.Context(), req)
	if err != nil {
		if errors.Is(err, corestore.ErrBlockingProofFailed) && outcome != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"error":   err.Error(),
				"outcome": outcome,
			})
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, outcome)
}

func (s *Server) handleResolveException(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid exception id")
		return
	}
	var req recon.ResolutionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if err := s.recon.ResolveException(r.Context(), id, req); err != nil {
		writeError(w, errorStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "exception_id": id, "status": req.Status})
}

func errorStatus(err error) int {
	var valErr *executor.ValidationError
	if errors.As(err, &valErr) {
		return http.StatusBadRequest
	}
	var conflictErr *executor.ConflictError
	if errors.As(err, &conflictErr) {
		return http.StatusConflict
	}
	var postErr *executor.PostCheckError
	if errors.As(err, &postErr) {
		return http.StatusUnprocessableEntity
	}
	if errors.Is(err, corestore.ErrNotFound) {
		return http.StatusNotFound
	}
	if errors.Is(err, corestore.ErrImmutableCommittedEvent) {
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
