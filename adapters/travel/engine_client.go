package travel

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

// EngineClient is a resilient HTTP client for submitting canonical domain
// commands and querying derived views from the Core Ledger Engine (recon-engine).
type EngineClient struct {
	baseURL    string
	tenantID   string
	apiKey     string
	maxRetries int
	http       *http.Client
}

// NewEngineClient creates an EngineClient targeting recon-engine at baseURL.
func NewEngineClient(baseURL string) *EngineClient {
	return &EngineClient{
		baseURL:    strings.TrimRight(baseURL, "/"),
		maxRetries: 3,
		http:       &http.Client{Timeout: 10 * time.Second},
	}
}

// WithTenant configures the client to target tenant-scoped Business Command API
// routes (/v1/tenants/{tenant}/commands/{cmd} and /v1/tenants/{tenant}/accounts/{acc}).
func (c *EngineClient) WithTenant(tenantID string) *EngineClient {
	c.tenantID = strings.TrimSpace(tenantID)
	return c
}

// WithAPIKey attaches an Authorization: Bearer <key> header on every request.
func (c *EngineClient) WithAPIKey(apiKey string) *EngineClient {
	c.apiKey = strings.TrimSpace(apiKey)
	return c
}

// WithHTTPClient overrides the underlying http.Client (useful for in-process tests).
func (c *EngineClient) WithHTTPClient(hc *http.Client) *EngineClient {
	c.http = hc
	return c
}

func (c *EngineClient) commandURL(flow string) string {
	if c.tenantID != "" {
		return fmt.Sprintf("%s/v1/tenants/%s/commands/%s", c.baseURL, url.PathEscape(c.tenantID), url.PathEscape(flow))
	}
	return fmt.Sprintf("%s/v1/events/%s", c.baseURL, url.PathEscape(flow))
}

func (c *EngineClient) accountURL(account string, qs url.Values) string {
	if c.tenantID != "" {
		return fmt.Sprintf("%s/v1/tenants/%s/accounts/%s?%s", c.baseURL, url.PathEscape(c.tenantID), url.PathEscape(account), qs.Encode())
	}
	return fmt.Sprintf("%s/v1/accounts/%s?%s", c.baseURL, url.PathEscape(account), qs.Encode())
}

// EmitEvent posts an idempotent command envelope to recon-engine with bounded
// exponential backoff on transient 502/503/504 or transport failures.
func (c *EngineClient) EmitEvent(ctx context.Context, flow string, eventID, corrID uint64, payload map[string]any) (map[string]any, error) {
	body := map[string]any{
		"event_id":       eventID,
		"correlation_id": corrID,
		"event_source":   "travel-adapter",
		"timestamp":      time.Now().UTC().Format(time.RFC3339),
		"payload":        payload,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	endpoint := c.commandURL(flow)

	var lastErr error
	attempts := c.maxRetries
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(100*(1<<(attempt-1))) * time.Millisecond
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if c.apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+c.apiKey)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		respBytes, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusBadGateway ||
			resp.StatusCode == http.StatusServiceUnavailable ||
			resp.StatusCode == http.StatusGatewayTimeout {
			lastErr = fmt.Errorf("engine POST %s: HTTP %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(respBytes)))
			continue
		}
		if resp.StatusCode >= 300 {
			return nil, fmt.Errorf("engine POST %s: HTTP %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(respBytes)))
		}
		var out map[string]any
		_ = json.Unmarshal(respBytes, &out)
		return out, nil
	}
	return nil, lastErr
}

// AccountViewsResult is returned by QueryAccount.
type AccountViewsResult struct {
	Account string           `json:"account"`
	Exists  bool             `json:"exists"`
	Views   map[string]int64 `json:"views"`
}

// QueryAccount queries GET /v1[/tenants/{t}]/accounts/{account} with key params.
func (c *EngineClient) QueryAccount(ctx context.Context, account string, params map[string]string) (*AccountViewsResult, error) {
	qs := url.Values{}
	for k, v := range params {
		qs.Set(k, v)
	}
	u := c.accountURL(account, qs)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("engine GET %s: HTTP %d: %s", u, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	var out AccountViewsResult
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
