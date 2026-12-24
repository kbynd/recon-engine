package tenant

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/travel-recon/recon/pkg/admin"
	"github.com/travel-recon/recon/pkg/auth"
	"github.com/travel-recon/recon/pkg/corestore"
	"github.com/travel-recon/recon/pkg/engine"
	"github.com/travel-recon/recon/pkg/executor"
	"github.com/travel-recon/recon/pkg/metrics"
	"github.com/travel-recon/recon/pkg/recon"
)

const defaultMaxBodyBytes int64 = 4 << 20 // 4 MiB

// ServerOptions configures optional security, metrics, structured logging,
// audit logging, and HTTP limits.
type ServerOptions struct {
	Auth         *auth.Manager
	Platform     corestore.PlatformStore
	Metrics      *metrics.Collector
	Logger       *slog.Logger
	MaxBodyBytes int64
}

// Server exposes the multi-tenant Business Command API, OpenAPI 3.1 generator,
// tenant-scoped account/reconciliation/outbox routes, live tenant onboarding,
// per-tenant API key management, immutable audit log, Prometheus /metrics,
// and /admin Configurator UI.
type Server struct {
	reg          *Registry
	auth         *auth.Manager
	platform     corestore.PlatformStore
	metrics      *metrics.Collector
	logger       *slog.Logger
	maxBodyBytes int64
	mux          *http.ServeMux
}

// NewServer creates a multi-tenant HTTP server with default dev options.
func NewServer(reg *Registry) *Server {
	return NewServerWithOptions(reg, ServerOptions{})
}

// NewServerWithOptions creates a multi-tenant HTTP server with auth, metrics,
// structured logging, audit log, and request size limits configured.
func NewServerWithOptions(reg *Registry, opts ServerOptions) *Server {
	maxBody := opts.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = defaultMaxBodyBytes
	}
	s := &Server{
		reg:          reg,
		auth:         opts.Auth,
		platform:     opts.Platform,
		metrics:      opts.Metrics,
		logger:       opts.Logger,
		maxBodyBytes: maxBody,
		mux:          http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

type statusCapture struct {
	http.ResponseWriter
	status int
}

func (sc *statusCapture) WriteHeader(code int) {
	sc.status = code
	sc.ResponseWriter.WriteHeader(code)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	reqID := r.Header.Get("X-Request-Id")
	if reqID == "" {
		reqID = newRequestID()
		r.Header.Set("X-Request-Id", reqID)
	}
	w.Header().Set("X-Request-Id", reqID)
	if r.Body != nil && s.maxBodyBytes > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, s.maxBodyBytes)
	}
	sc := &statusCapture{ResponseWriter: w, status: http.StatusOK}
	s.mux.ServeHTTP(sc, r)

	dur := time.Since(start)
	tid := r.PathValue("tenant")
	handlerName := r.Pattern
	if handlerName == "" {
		handlerName = r.Method + " " + r.URL.Path
	}
	if s.metrics != nil && r.URL.Path != "/metrics" {
		s.metrics.ObserveHTTP(tid, handlerName, sc.status, dur)
	}
	if s.logger != nil && r.URL.Path != "/healthz" && r.URL.Path != "/metrics" {
		s.logger.Info("http_request",
			"request_id", reqID,
			"method", r.Method,
			"path", r.URL.Path,
			"tenant_id", tid,
			"status", sc.status,
			"latency_ms", float64(dur.Microseconds())/1000.0,
		)
	}
}

func (s *Server) registerRoutes() {
	// Root, Configurator UI, Health, Metrics
	s.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin", http.StatusFound)
	})
	s.mux.HandleFunc("GET /admin", admin.ServeUI)
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /v1/metrics", s.handleMetrics)
	if s.metrics != nil {
		s.mux.Handle("GET /metrics", s.metrics.Handler())
	}

	// Tenant discovery, live onboarding, API key lifecycle, and audit trail
	s.mux.HandleFunc("GET /v1/tenants", s.handleListTenants)
	s.mux.HandleFunc("POST /v1/admin/tenants/{tenant}", s.handleRegisterTenant)
	s.mux.HandleFunc("POST /v1/admin/tenants/{tenant}/keys", s.handleCreateAPIKey)
	s.mux.HandleFunc("GET /v1/admin/tenants/{tenant}/keys", s.handleListAPIKeys)
	s.mux.HandleFunc("DELETE /v1/admin/tenants/{tenant}/keys/{id}", s.handleRevokeAPIKey)
	s.mux.HandleFunc("GET /v1/admin/audit", s.handleListAudit)

	// Tenant-scoped Business Command API (every flow in CUE = a command!)
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/commands", s.handleListCommands)
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/openapi.json", s.handleOpenAPI)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/commands/{command}", s.handleCommand)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/events/{command}", s.handleCommand)

	// Tenant-scoped Queries, Reconciliation, Outbox + Ack, Schedules, Spec
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/accounts/{account}", s.handleQueryAccount)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/reconcile", s.handleReconcile)
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/reconcile/exceptions", s.handleListExceptions)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/reconcile/exceptions/{id}/resolve", s.handleResolveException)
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/outbox", s.handleOutbox)
	s.mux.HandleFunc("POST /v1/tenants/{tenant}/outbox/ack", s.handleOutboxAck)
	s.mux.HandleFunc("GET /v1/tenants/{tenant}/schedules", s.handleListSchedules)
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
	s.mux.HandleFunc("GET /v1/reconcile/exceptions", s.withDefault(s.handleListExceptions))
	s.mux.HandleFunc("POST /v1/reconcile/exceptions/{id}/resolve", s.withDefault(s.handleResolveException))
	s.mux.HandleFunc("GET /v1/outbox", s.withDefault(s.handleOutbox))
	s.mux.HandleFunc("POST /v1/outbox/ack", s.withDefault(s.handleOutboxAck))
	s.mux.HandleFunc("GET /v1/schedules", s.withDefault(s.handleListSchedules))
	s.mux.HandleFunc("GET /v1/spec", s.withDefault(s.handleSpec))
	s.mux.HandleFunc("GET /v1/admin/configs/active", s.withDefault(s.handleAdminActive))
	s.mux.HandleFunc("GET /v1/admin/configs/versions", s.withDefault(s.handleAdminVersions))
	s.mux.HandleFunc("POST /v1/admin/configs/validate", s.withDefault(s.handleAdminValidate))
	s.mux.HandleFunc("POST /v1/admin/configs/simulate", s.withDefault(s.handleAdminSimulate))
	s.mux.HandleFunc("POST /v1/admin/configs/draft", s.withDefault(s.handleAdminDraft))
	s.mux.HandleFunc("POST /v1/admin/configs/activate", s.withDefault(s.handleAdminActivate))
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.auth == nil || !s.auth.Enabled() {
		return "dev-noauth", true
	}
	actor, ok := s.auth.VerifyAdmin(r)
	if !ok {
		writeStructuredErr(w, r, http.StatusUnauthorized, "unauthorized", "admin bearer token required")
		return "", false
	}
	return actor, true
}

func (s *Server) requireTenantAuth(w http.ResponseWriter, r *http.Request, tenantID string) (string, bool) {
	if s.auth == nil || !s.auth.Enabled() {
		return "dev-noauth", true
	}
	actor, status, err := s.auth.VerifyTenant(r.Context(), tenantID, r)
	if err != nil {
		code := "unauthorized"
		if status == http.StatusForbidden {
			code = "forbidden"
		}
		writeStructuredErr(w, r, status, code, err.Error())
		return "", false
	}
	return actor, true
}

func (s *Server) recordAudit(ctx context.Context, actor, tenantID, action, target string, details map[string]any) {
	if s.platform == nil {
		return
	}
	_ = s.platform.AppendAuditLog(ctx, corestore.AuditLogEntry{
		Actor:    actor,
		TenantID: tenantID,
		Action:   action,
		Target:   target,
		Details:  details,
	})
}

func (s *Server) withDefault(fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("tenant") == "" {
			rt, ok := s.reg.Default()
			if !ok {
				writeStructuredErr(w, r, http.StatusServiceUnavailable, "no_tenants", "no tenants registered")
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
	if !ok && s.platform != nil {
		// On-demand multi-pod catch-up: if a sibling pod just onboarded this tenant,
		// sync immediately from the shared PlatformStore so there is zero 404 window.
		_, _ = s.reg.SyncFromStore(r.Context(), s.platform)
		rt, ok = s.reg.Get(tid)
	}
	if !ok {
		writeStructuredErr(w, r, http.StatusNotFound, "unknown_tenant", "unknown tenant: "+tid)
		return nil, false
	}
	return rt, true
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"auth_enabled": s.auth != nil && s.auth.Enabled(),
		"tenants":      s.reg.List(),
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

func (s *Server) handleListTenants(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenants": s.reg.List()})
}

func (s *Server) handleRegisterTenant(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	tid := r.PathValue("tenant")
	var req struct {
		CUESource string `json:"cue_source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "bad_json", "invalid JSON: "+err.Error())
		return
	}
	rt, err := s.reg.Register(r.Context(), tid, req.CUESource)
	if err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "validation_error", err.Error())
		return
	}
	active := rt.Admin.GetActive()
	s.recordAudit(r.Context(), actor, rt.ID, "tenant.register", active.Spec.Name, map[string]any{
		"version":      active.Spec.Version,
		"content_hash": active.ContentHash,
		"commands":     len(active.Spec.Flows),
	})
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

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	if s.auth == nil {
		writeStructuredErr(w, r, http.StatusServiceUnavailable, "auth_unavailable", "auth manager not configured")
		return
	}
	var req struct {
		Label string `json:"label"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	plaintext, rec, err := s.auth.IssueKey(r.Context(), rt.ID, req.Label)
	if err != nil {
		writeStructuredErr(w, r, http.StatusInternalServerError, "issue_key_failed", err.Error())
		return
	}
	s.recordAudit(r.Context(), actor, rt.ID, "api_key.create", rec.KeyPrefix, map[string]any{
		"key_id": rec.ID,
		"label":  rec.Label,
	})
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":         rec.ID,
		"tenant_id":  rec.TenantID,
		"key_prefix": rec.KeyPrefix,
		"label":      rec.Label,
		"api_key":    plaintext, // shown once only
		"created_at": rec.CreatedAt,
	})
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	if s.platform == nil {
		writeJSON(w, http.StatusOK, map[string]any{"tenant_id": rt.ID, "keys": []any{}})
		return
	}
	keys, err := s.platform.ListTenantAPIKeys(r.Context(), rt.ID)
	if err != nil {
		writeStructuredErr(w, r, http.StatusInternalServerError, "list_keys_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenant_id": rt.ID, "keys": keys})
}

func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	if s.auth == nil {
		writeStructuredErr(w, r, http.StatusServiceUnavailable, "auth_unavailable", "auth manager not configured")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "bad_id", "invalid key id")
		return
	}
	if err := s.auth.RevokeKey(r.Context(), rt.ID, id); err != nil {
		writeStructuredErr(w, r, errorStatus(err), "revoke_failed", err.Error())
		return
	}
	s.recordAudit(r.Context(), actor, rt.ID, "api_key.revoke", strconv.FormatInt(id, 10), nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tenant_id": rt.ID, "revoked_key_id": id})
}

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if s.platform == nil {
		writeJSON(w, http.StatusOK, map[string]any{"entries": []any{}})
		return
	}
	entries, err := s.platform.ListAuditLogs(r.Context(), limit)
	if err != nil {
		writeStructuredErr(w, r, http.StatusInternalServerError, "audit_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleListCommands(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireTenantAuth(w, r, rt.ID); !ok {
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
	if _, ok := s.requireTenantAuth(w, r, rt.ID); !ok {
		return
	}
	ver := "3.1.0"
	if q := r.URL.Query().Get("version"); q == "3.0" || q == "3.0.3" {
		ver = "3.0.3"
	}
	writeJSON(w, http.StatusOK, rt.Exec.Engine().OpenAPISpecVersion(rt.ID, ver))
}

// handleCommand executes a tenant business command. Accepts BOTH:
//  1. Envelope JSON: {"event_id": 101, "correlation_id": ..., "payload": {...}}
//  2. Flat command JSON: {"booking_ref": "...", ...} with X-Event-Id header
func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireTenantAuth(w, r, rt.ID); !ok {
		return
	}
	command := r.PathValue("command")

	var rawMap map[string]any
	if err := json.NewDecoder(r.Body).Decode(&rawMap); err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "bad_json", "invalid JSON: "+err.Error())
		return
	}

	var env engine.EventEnvelope
	env.Flow = command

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
				writeStructuredErr(w, r, http.StatusBadRequest, "bad_timestamp", "invalid RFC3339 timestamp: "+err.Error())
				return
			}
			env.Timestamp = ts
		}
	} else {
		env.Payload = rawMap
		if hdr := r.Header.Get("X-Event-Id"); hdr != "" {
			id, err := strconv.ParseUint(hdr, 10, 64)
			if err != nil || id == 0 {
				writeStructuredErr(w, r, http.StatusBadRequest, "bad_event_id", "invalid X-Event-Id header (must be positive uint64)")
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
				writeStructuredErr(w, r, http.StatusBadRequest, "bad_timestamp", "invalid X-Event-Timestamp header")
				return
			}
			env.Timestamp = ts
		}
	}

	if env.EventID == 0 {
		writeStructuredErr(w, r, http.StatusBadRequest, "missing_event_id", "event_id (in envelope or X-Event-Id header) must be a positive uint64 (Invariant I2/I3)")
		return
	}
	if env.EventSource == "" {
		env.EventSource = "tenant-api:" + rt.ID
	}

	res, err := rt.Exec.Execute(r.Context(), env)
	if err != nil {
		s.metrics.ObserveCommand(rt.ID, command, errorCode(err), 0)
		writeStructuredErr(w, r, errorStatus(err), errorCode(err), err.Error())
		return
	}
	outcome := "ok"
	if res.Idempotent {
		outcome = "idempotent"
	}
	s.metrics.ObserveCommand(rt.ID, res.Flow, outcome, res.TransferCnt)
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
	if _, ok := s.requireTenantAuth(w, r, rt.ID); !ok {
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
		writeStructuredErr(w, r, errorStatus(err), errorCode(err), err.Error())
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
	if _, ok := s.requireTenantAuth(w, r, rt.ID); !ok {
		return
	}
	var req recon.SessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "bad_json", "invalid JSON: "+err.Error())
		return
	}
	outcome, err := rt.Recon.RunSession(r.Context(), req)
	if outcome != nil {
		for _, pr := range outcome.Proofs {
			s.metrics.ObserveProof(rt.ID, pr.ProofName, pr.Passed)
		}
	}
	if err != nil {
		if errors.Is(err, corestore.ErrBlockingProofFailed) && outcome != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"tenant_id":  rt.ID,
				"code":       "blocking_proof_failed",
				"error":      err.Error(),
				"request_id": r.Header.Get("X-Request-Id"),
				"outcome":    outcome,
			})
			return
		}
		writeStructuredErr(w, r, http.StatusBadRequest, "reconcile_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, outcome)
}

func (s *Server) handleListExceptions(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireTenantAuth(w, r, rt.ID); !ok {
		return
	}
	var sessID int64
	if raw := r.URL.Query().Get("session_id"); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			sessID = n
		}
	}
	excs, err := rt.Exec.Repo().ListReconciliationExceptions(r.Context(), sessID)
	if err != nil {
		writeStructuredErr(w, r, http.StatusInternalServerError, "list_exceptions_error", err.Error())
		return
	}
	if excs == nil {
		excs = []corestore.ReconciliationException{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenant_id": rt.ID, "exceptions": excs})
}

func (s *Server) handleListSchedules(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireTenantAuth(w, r, rt.ID); !ok {
		return
	}
	rows, err := rt.Exec.Repo().ListScheduledActions(r.Context())
	if err != nil {
		writeStructuredErr(w, r, http.StatusInternalServerError, "list_schedules_error", err.Error())
		return
	}
	if rows == nil {
		rows = []corestore.ScheduledActionRow{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenant_id": rt.ID, "schedules": rows})
}

func (s *Server) handleResolveException(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	actor, ok := s.requireTenantAuth(w, r, rt.ID)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "bad_id", "invalid exception id")
		return
	}
	var req recon.ResolutionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "bad_json", "invalid JSON: "+err.Error())
		return
	}
	if err := rt.Recon.ResolveException(r.Context(), id, req); err != nil {
		writeStructuredErr(w, r, errorStatus(err), errorCode(err), err.Error())
		return
	}
	s.recordAudit(r.Context(), actor, rt.ID, "exception.resolve", strconv.FormatInt(id, 10), map[string]any{
		"status": req.Status,
		"notes":  req.Notes,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tenant_id": rt.ID, "exception_id": id, "status": req.Status})
}

func (s *Server) handleOutbox(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireTenantAuth(w, r, rt.ID); !ok {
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
		writeStructuredErr(w, r, http.StatusInternalServerError, "outbox_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenant_id": rt.ID, "entries": entries})
}

func (s *Server) handleOutboxAck(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireTenantAuth(w, r, rt.ID); !ok {
		return
	}
	var req struct {
		IDs []int64 `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "bad_json", "invalid JSON: "+err.Error())
		return
	}
	if err := rt.Exec.Repo().MarkOutboxPublished(r.Context(), req.IDs); err != nil {
		writeStructuredErr(w, r, http.StatusInternalServerError, "outbox_ack_error", err.Error())
		return
	}
	s.metrics.ObserveOutboxAck(rt.ID, len(req.IDs))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tenant_id": rt.ID, "acked": len(req.IDs)})
}

func (s *Server) handleSpec(w http.ResponseWriter, r *http.Request) {
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	if _, ok := s.requireTenantAuth(w, r, rt.ID); !ok {
		return
	}
	active := rt.Admin.GetActive()
	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id":    rt.ID,
		"content_hash": active.ContentHash,
		"spec":         active.Spec,
	})
}

// --- Tenant-scoped Option B Configurator handlers (Admin-protected) ---

func (s *Server) handleAdminActive(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, rt.Admin.GetActive())
}

func (s *Server) handleAdminVersions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	versions, err := rt.Admin.ListVersions(r.Context())
	if err != nil {
		writeStructuredErr(w, r, http.StatusInternalServerError, "list_versions_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenant_id": rt.ID, "versions": versions})
}

func (s *Server) handleAdminValidate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	var req struct {
		CUESource string `json:"cue_source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "bad_json", err.Error())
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
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	var req struct {
		CUESource string `json:"cue_source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "bad_json", err.Error())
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
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	var req struct {
		CUESource string `json:"cue_source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	cv, vr, err := rt.Admin.SaveDraft(r.Context(), req.CUESource)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, vr)
		return
	}
	s.recordAudit(r.Context(), actor, rt.ID, "config.draft", cv.ContentHash, map[string]any{"version": cv.Version})
	writeJSON(w, http.StatusOK, map[string]any{"version": cv, "validation": vr})
}

func (s *Server) handleAdminActivate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	rt, ok := s.resolveTenant(w, r)
	if !ok {
		return
	}
	var req struct {
		CUESource     string `json:"cue_source"`
		AllowBreaking bool   `json:"allow_breaking,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeStructuredErr(w, r, http.StatusBadRequest, "bad_json", err.Error())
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
	specVer := ""
	if vr.Spec != nil {
		specVer = vr.Spec.Version
	}
	s.recordAudit(r.Context(), actor, rt.ID, "config.activate", vr.ContentHash, map[string]any{
		"version":        specVer,
		"allow_breaking": req.AllowBreaking,
	})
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

func errorCode(err error) string {
	var valErr *executor.ValidationError
	if errors.As(err, &valErr) {
		return "validation_error"
	}
	var conflictErr *executor.ConflictError
	if errors.As(err, &conflictErr) {
		return "conflict"
	}
	var postErr *executor.PostCheckError
	if errors.As(err, &postErr) {
		return "post_check_failed"
	}
	if errors.Is(err, corestore.ErrNotFound) {
		return "not_found"
	}
	return "internal_error"
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "req_" + hex.EncodeToString(b[:])
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeStructuredErr(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	writeJSON(w, status, map[string]string{
		"code":       code,
		"error":      msg,
		"request_id": r.Header.Get("X-Request-Id"),
	})
}
