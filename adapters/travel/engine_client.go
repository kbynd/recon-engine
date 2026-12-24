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

// EngineClient is a thin HTTP client for submitting domain events and querying
// derived views from the Core Ledger Engine (recon-engine).
type EngineClient struct {
	baseURL string
	http    *http.Client
}

// NewEngineClient creates an EngineClient targeting recon-engine at baseURL.
func NewEngineClient(baseURL string) *EngineClient {
	return &EngineClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 10 * time.Second},
	}
}

// WithHTTPClient overrides the underlying http.Client (useful for in-process tests).
func (c *EngineClient) WithHTTPClient(hc *http.Client) *EngineClient {
	c.http = hc
	return c
}

// EmitEvent posts an event envelope to POST /v1/events/{flow}.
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/events/"+url.PathEscape(flow), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("engine POST /v1/events/%s: HTTP %d: %s", flow, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	var out map[string]any
	_ = json.Unmarshal(respBytes, &out)
	return out, nil
}

// AccountViewsResult is returned by QueryAccount.
type AccountViewsResult struct {
	Account string           `json:"account"`
	Exists  bool             `json:"exists"`
	Views   map[string]int64 `json:"views"`
}

// QueryAccount queries GET /v1/accounts/{account} with key params.
func (c *EngineClient) QueryAccount(ctx context.Context, account string, params map[string]string) (*AccountViewsResult, error) {
	qs := url.Values{}
	for k, v := range params {
		qs.Set(k, v)
	}
	u := fmt.Sprintf("%s/v1/accounts/%s?%s", c.baseURL, url.PathEscape(account), qs.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("engine GET /v1/accounts/%s: HTTP %d: %s", account, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	var out AccountViewsResult
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
