package tenant

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/travel-recon/recon/pkg/admin"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/recon"
)

// Server exposes the multi-tenant Business Command API, OpenAPI 3.1 generator,
// tenant-scoped account/reconciliation/outbox routes, live tenant onboarding,
// and the embedded multi-tenant /admin Configurator UI.
type Server struct {
	reg *Registry
	mux *http.ServeMux
}

// NewServer creates a multi-tenant HTTP server backed by reg.
func NewServer(reg *Registry) *Server {
	s := &Server{reg: reg, mux: http.NewServeMux()}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	// Root & Configurator UI
	s.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin", http.StatusFound)
	})
	s.mux.HandleFunc("GET /admin", admin.ServeUI)
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /v1/metrics", s.handleMetrics)

	// Tenant discovery & live onboarding
	s.mux.HandleFunc("GET /v1/tenants", s.handleListTenants)
	s.mux.HandleFunc("POST /v1/admin/tenants/{tenant}", s.handleRegisterTenant)

	// Tenant-scoped Business Command API (every flow in CUE = a command!)
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/commands", s.handleListCommands)
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/openapi.json", s.handleOpenAPI)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/commands/{command}", s.handleCommand)
	// Alias: /events/{flow} works identically to /commands/{command}
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/events/{command}", s.handleCommand)

	// Tenant-scoped Queries, Reconciliation, Outbox, Spec
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/accounts/{account}", s.handleQueryAccount)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/reconcile", s.handleReconcile)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/reconcile/exceptions/{id}/resolve", s.handleResolveException)
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/outbox", s.handleOutbox)
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/spec", s.handleSpec)

	// Tenant-scoped Option B Configurator API
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/admin/configs/active", s.handleAdminActive)
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/admin/configs/versions", s.handleAdminVersions)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/admin/configs/validate", s.handleAdminValidate)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/admin/configs/simulate", s.handleAdminSimulate)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/admin/configs/draft", s.handleAdminDraft)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/admin/configs/activate", s.handleAdminActivate)

	// Backward-compatible single-tenant default routes (routed to default tenant)
	s.mux.HandleFunc("POST /v1/events/{command}", s.withDefault(s.handleCommand))
	s.mux.HandleFunc("GET /v1/accounts/{account}", s.withDefault(s.handleQueryAccount))
	s.mux.HandleFunc("POST /v1/reconcile", s.withDefault(s.handleReconcile))
	s.mux.HandleFunc("POST /v1/reconcile/exceptions/{id}/resolve", s.withDefault(s.handleResolveException))
	s.mux.HandleFunc("GET /v1/outbox", s.withDefault(s.handleOutbox))
	s.mux.HandleFunc("GET /v1/spec", s.withDefault(s.handleSpec))
	s.mux.HandleFunc("GET /v1/admin/configs/active", s.withDefault(s.handleAdminActive))
	s.mux.HandleFunc("GET /v1/admin/configs/versions", s.withDefault(s.handleAdminVersions))
	s.mux.HandleFunc("POST /v1/admin/configs/validate", s.withDefault(s.handleAdminValidate))
	s.mux.HandleFunc("POST /v1/admin/configs/simulate", s.withDefault(s.handleAdminSimulate))
	s.mux.HandleFunc("POST /v1/admin/configs/draft", s.withDefault(s.handleAdminDraft))
	s.mux.HandleFunc("POST /v1/admin/configs/activate", s.withDefault(s.handleAdminActivate))
}

func (s *Server) withDefault(fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("tenant") == "" {
			rt, ok := s.reg.Default()
			if !ok {
				writeErr(w, http.StatusServiceUnavailable, "no tenants registered")
				return
			}
			r.SetPathValue("tenant", rt.ID)
		}
		fn(w, r)
	}
}

func (s *Server) resolveTenant(w http.ResponseWriter, r *http.Request) (*Runtime, bool) {
	tid := r.PathValue("tenant")
	rt, ok := s.reg.Get(tid)
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown tenant: "+tid)
		return nil, false
	}
	return rt, true
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"tenants": s.reg.List(),
	})
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	summaries := s.reg.List()
	tenantMetrics := make(map[string]any, len(summaries))
	var batcherStats *executor.BatcherStats
	for _, sum := range summaries {
		rt, ok := s.reg.Get(sum.TenantID)
		if !ok {
			continue
		}
		exStats := rt.Exec.Stats()
		hitRate := 0.0
		if total := exStats.AccountCacheHits + exStats.AccountCacheMisses; total > 0 {
			hitRate = float64(exStats.AccountCacheHits) / float64(total)
		}
		tenantMetrics[sum.TenantID] = map[string]any{
			"account_cache_hits":     exStats.AccountCacheHits,
			"account_cache_misses":   exStats.AccountCacheMisses,
			"account_cache_hit_rate": hitRate,
		}
		if batcherStats == nil {
			if mb, ok := rt.Exec.Backend().(*executor.MicroBatcher); ok {
				st := mb.Stats()
				batcherStats = &st
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tb_micro_batcher": batcherStats,
		"tenants":          tenantMetrics,
	})
}

func (s *Server) handleListTenants(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"tenants": s.reg.List()})
}

func (s *Server) handleRegisterTenant(w http.ResponseWriter, r *http.Request) {
	tid := r.PathValue("tenant")
	var req struct {
		CUESource string `json:"cue_source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	rt, err := s.reg.Register(r.Context(), tid, req.CUESource)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	active := rt.Admin.GetActive()
	writeJSON(w, http.StatusCreated, map[string]any{
		"tenant_id":     rt.ID,
		"spec_name":     active.Spec.Name,
		"spec_version":  active.Spec.Version,
		"content_hash":  active.ContentHash,
		"commands_url":  "/v1/tenants/" + rt.ID + "/commands",
		"openapi_url":   "/v1/tenants/" + rt.ID + "/openapi.json",
		"command_count": len(active.Spec.Flows),
	})
}

func (s *Server) handleListCommands(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id":   rt.ID,
		"openapi_url": "/v1/tenants/" + rt.ID + "/openapi.json",
		"commands":    rt.Exec.Engine().CommandCatalog(rt.ID),
	})
}

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, rt.Exec.Engine().OpenAPISpec(rt.ID))
}

// handleCommand executes a tenant business command. Accepts BOTH:
//  1. Envelope JSON: {"event_id": 101, "correlation_id": ..., "payload": {...}}
//  2. Flat command JSON: {"booking_ref": "...", ...} with X-Event-Id header
func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	command := r.PathValue("command")

	var rawMap map[string]any
	if err := json.NewDecoder(r.Body).Decode(&rawMap); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	var env engine.EventEnvelope
	env.Flow = command

	// Detect envelope format vs flat business command format.
	if nestedPayload, hasPayload := rawMap["payload"].(map[string]any); hasPayload {
		env.Payload = nestedPayload
		if v, ok := parseUintField(rawMap["event_id"]); ok {
			env.EventID = v
		}
		if v, ok := parseUintField(rawMap["correlation_id"]); ok {
			env.CorrelationID = v
		}
		if src, ok := rawMap["event_source"].(string); ok {
			env.EventSource = src
		}
		if tsStr, ok := rawMap["timestamp"].(string); ok && tsStr != "" {
			ts, err := time.Parse(time.RFC3339, tsStr)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "invalid RFC3339 timestamp: "+err.Error())
				return
			}
			env.Timestamp = ts
		}
	} else {
		// Flat command JSON: read event metadata from HTTP headers (or optional top-level event_id).
		env.Payload = rawMap
		if hdr := r.Header.Get("X-Event-Id"); hdr != "" {
			id, err := strconv.ParseUint(hdr, 10, 64)
			if err != nil || id == 0 {
				writeErr(w, http.StatusBadRequest, "invalid X-Event-Id header (must be positive uint64)")
				return
			}
			env.EventID = id
		} else if v, ok := parseUintField(rawMap["event_id"]); ok {
			env.EventID = v
		}
		if hdr := r.Header.Get("X-Correlation-Id"); hdr != "" {
			if id, err := strconv.ParseUint(hdr, 10, 64); err == nil {
				env.CorrelationID = id
			}
		}
		if hdr := r.Header.Get("X-Event-Source"); hdr != "" {
			env.EventSource = hdr
		}
		if hdr := r.Header.Get("X-Event-Timestamp"); hdr != "" {
			ts, err := time.Parse(time.RFC3339, hdr)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "invalid X-Event-Timestamp header")
				return
			}
			env.Timestamp = ts
		}
	}

	if env.EventID == 0 {
		writeErr(w, http.StatusBadRequest, "event_id (in envelope or X-Event-Id header) must be a positive uint64 (Invariant I2/I3)")
		return
	}
	if env.EventSource == "" {
		env.EventSource = "tenant-api:" + rt.ID
	}

	res, err := rt.Exec.Execute(r.Context(), env)
	if err != nil {
		writeErr(w, errorStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id":      rt.ID,
		"event_id":       res.EventID,
		"command":        res.Flow,
		"transfer_count": res.TransferCnt,
		"idempotent":     res.Idempotent,
		"scheduled_flow": res.ScheduledJob,
	})
}

func (s *Server) handleQueryAccount(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	accountName := r.PathValue("account")
	params := make(map[string]string)
	for k, vals := range r.URL.Query() {
		if len(vals) > 0 {
			params[k] = vals[0]
		}
	}
	meta, views, exists, err := rt.Exec.QueryAccount(accountName, params)
	if err != nil {
		writeErr(w, errorStatus(err), err.Error())
		return
	}
	rawID := meta.ID.Bytes()
	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id":     rt.ID,
		"account":       meta.Name,
		"tb_account_id": hex.EncodeToString(rawID[:]),
		"ledger":        meta.Ledger,
		"code":          meta.Code,
		"key_parts":     meta.KeyParts,
		"exists":        exists,
		"views":         views,
	})
}

func (s *Server) handleReconcile(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	var req recon.SessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	outcome, err := rt.Recon.RunSession(r.Context(), req)
	if err != nil {
		if errors.Is(err, corestore.ErrBlockingProofFailed) && outcome != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"tenant_id": rt.ID,
				"error":     err.Error(),
				"outcome":   outcome,
			})
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, outcome)
}

func (s *Server) handleResolveException(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid exception id")
		return
	}
	var req recon.ResolutionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if err := rt.Recon.ResolveException(r.Context(), id, req); err != nil {
		writeErr(w, errorStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tenant_id": rt.ID, "exception_id": id, "status": req.Status})
}

func (s *Server) handleOutbox(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	entries, err := rt.Exec.Repo().ListUnpublishedOutbox(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenant_id": rt.ID, "entries": entries})
}

func (s *Server) handleSpec(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	active := rt.Admin.GetActive()
	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id":    rt.ID,
		"content_hash": active.ContentHash,
		"spec":         active.Spec,
	})
}

// --- Tenant-scoped Option B Configurator handlers ---

func (s *Server) handleAdminActive(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, rt.Admin.GetActive())
}

func (s *Server) handleAdminVersions(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	versions, err := rt.Admin.ListVersions(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenant_id": rt.ID, "versions": versions})
}

func (s *Server) handleAdminValidate(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	var req struct {
		CUESource string `json:"cue_source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res := rt.Admin.Validate(req.CUESource)
	status := http.StatusOK
	if !res.Valid {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, res)
}

func (s *Server) handleAdminSimulate(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	var req struct {
		CUESource string `json:"cue_source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res := rt.Admin.Simulate(req.CUESource)
	status := http.StatusOK
	if !res.Valid {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, res)
}

func (s *Server) handleAdminDraft(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	var req struct {
		CUESource string `json:"cue_source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cv, vr, err := rt.Admin.SaveDraft(r.Context(), req.CUESource)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, vr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": cv, "validation": vr})
}

func (s *Server) handleAdminActivate(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	var req struct {
		CUESource     string `json:"cue_source"`
		AllowBreaking bool   `json:"allow_breaking,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	vr, err := rt.Admin.Activate(r.Context(), req.CUESource, req.AllowBreaking)
	if err != nil {
		if errors.Is(err, admin.ErrBreakingConfigChange) {
			writeJSON(w, http.StatusConflict, vr)
			return
		}
		writeJSON(w, http.StatusBadRequest, vr)
		return
	}
	writeJSON(w, http.StatusOK, vr)
}

func parseUintField(raw any) (uint64, bool) {
	switch v := raw.(type) {
	case float64:
		if v > 0 && float64(uint64(v)) == v {
			return uint64(v), true
		}
	case uint64:
		return v, v > 0
	case int64:
		if v > 0 {
			return uint64(v), true
		}
	}
	return 0, false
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

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
