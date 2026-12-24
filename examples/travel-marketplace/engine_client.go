package marketplace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// EngineClient talks to recon-engine over HTTP using its multi-tenant Business
// Command API (/v1/tenants/{tenant}/commands/{flow}), account views, and
// reconciliation endpoints.
type EngineClient struct {
	BaseURL string
	Tenant  string
	APIKey  string
	HTTP    *http.Client
}

// NewEngineClient creates an HTTP client targeting recon-engine.
func NewEngineClient(baseURL, tenant, apiKey string) *EngineClient {
	return &EngineClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Tenant:  tenant,
		APIKey:  apiKey,
		HTTP:    &http.Client{Timeout: 15 * time.Second},
	}
}

func (c *EngineClient) tenantPrefix() string {
	if c.Tenant != "" {
		return c.BaseURL + "/v1/tenants/" + url.PathEscape(c.Tenant)
	}
	return c.BaseURL + "/v1"
}

func (c *EngineClient) doJSON(ctx context.Context, method, fullURL string, body any, out any) (int, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, rdr)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		var errBody struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errBody) == nil && errBody.Error != "" {
			return resp.StatusCode, fmt.Errorf("%s", errBody.Error)
		}
		return resp.StatusCode, fmt.Errorf("engine HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

// CommandResult mirrors recon-engine's command execution response.
type CommandResult struct {
	EventID       uint64 `json:"event_id"`
	CorrelationID uint64 `json:"correlation_id"`
	Status        string `json:"status"`
	Transfers     int    `json:"transfers"`
	Idempotent    bool   `json:"idempotent"`
}

// ExecuteCommand invokes POST /v1/tenants/{tenant}/commands/{flow}.
func (c *EngineClient) ExecuteCommand(ctx context.Context, flow string, eventID, corrID uint64, payload map[string]any) (*CommandResult, error) {
	body := map[string]any{
		"event_id":       eventID,
		"correlation_id": corrID,
		"timestamp":      time.Now().UTC().Format(time.RFC3339Nano),
		"payload":        payload,
	}
	var res CommandResult
	_, err := c.doJSON(ctx, http.MethodPost, c.tenantPrefix()+"/commands/"+url.PathEscape(flow), body, &res)
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// AccountViews mirrors recon-engine's GET /accounts/{account} response.
type AccountViews struct {
	Account        string           `json:"account"`
	AccountID      string           `json:"account_id"`
	Ledger         uint32           `json:"ledger"`
	CreditsPosted  uint64           `json:"credits_posted"`
	DebitsPosted   uint64           `json:"debits_posted"`
	CreditsPending uint64           `json:"credits_pending"`
	DebitsPending  uint64           `json:"debits_pending"`
	Views          map[string]int64 `json:"views"`
}

// QueryAccount queries a live TigerBeetle account view via recon-engine.
func (c *EngineClient) QueryAccount(ctx context.Context, account string, params map[string]string) (*AccountViews, error) {
	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	u := c.tenantPrefix() + "/accounts/" + url.PathEscape(account) + "?" + q.Encode()
	var res AccountViews
	_, err := c.doJSON(ctx, http.MethodGet, u, nil, &res)
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// Reconcile runs POST /v1/tenants/{tenant}/reconcile with optional external P1 records.
func (c *EngineClient) Reconcile(ctx context.Context, sessionRef string, records []map[string]any) (map[string]any, error) {
	body := map[string]any{
		"session_ref":  sessionRef,
		"scope":        "all",
		"triggered_by": "marketplace-ui",
		"records":      records,
	}
	var out map[string]any
	_, err := c.doJSON(ctx, http.MethodPost, c.tenantPrefix()+"/reconcile", body, &out)
	return out, err
}

// ListExceptions returns reconciliation exceptions from recon-engine.
func (c *EngineClient) ListExceptions(ctx context.Context) ([]map[string]any, error) {
	var out struct {
		Exceptions []map[string]any `json:"exceptions"`
	}
	_, err := c.doJSON(ctx, http.MethodGet, c.tenantPrefix()+"/reconcile/exceptions", nil, &out)
	return out.Exceptions, err
}

// ResolveException resolves a reconciliation exception (optionally emitting a T7 correction event).
func (c *EngineClient) ResolveException(ctx context.Context, exID, status, notes string, correctionEvent map[string]any) (map[string]any, error) {
	body := map[string]any{
		"status": status,
		"notes":  notes,
	}
	if correctionEvent != nil {
		body["correction_event"] = correctionEvent
	}
	var out map[string]any
	_, err := c.doJSON(ctx, http.MethodPost, c.tenantPrefix()+"/reconcile/exceptions/"+url.PathEscape(exID)+"/resolve", body, &out)
	return out, err
}

// ListSchedules returns durable TTL schedules from recon-engine.
func (c *EngineClient) ListSchedules(ctx context.Context) ([]map[string]any, error) {
	var out struct {
		Schedules []map[string]any `json:"schedules"`
	}
	_, err := c.doJSON(ctx, http.MethodGet, c.tenantPrefix()+"/schedules", nil, &out)
	return out.Schedules, err
}

// HealthCheck verifies recon-engine is reachable.
func (c *EngineClient) HealthCheck(ctx context.Context) error {
	_, err := c.doJSON(ctx, http.MethodGet, c.BaseURL+"/healthz", nil, nil)
	return err
}
