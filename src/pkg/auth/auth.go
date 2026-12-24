// Package auth implements admin bearer-token authentication and per-tenant
// scoped SHA-256 API keys for recon-engine's Beta security boundary.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/travel-recon/recon/pkg/corestore"
)

type cachedKey struct {
	key       *corestore.TenantAPIKey
	expiresAt time.Time
}

// Manager validates Admin tokens and per-tenant API keys backed by PlatformStore.
// When adminKey is empty, auth is disabled (local dev / --sim mode).
type Manager struct {
	adminKey string
	store    corestore.PlatformStore
	cacheTTL time.Duration
	cache    sync.Map // map[sha256Hex]cachedKey
}

// NewManager creates an auth Manager. Passing an empty adminKey leaves auth
// disabled (all requests permitted as "dev-noauth").
func NewManager(adminKey string, store corestore.PlatformStore) *Manager {
	return &Manager{
		adminKey: strings.TrimSpace(adminKey),
		store:    store,
		cacheTTL: 30 * time.Second,
	}
}

// Enabled reports whether authentication enforcement is active.
func (m *Manager) Enabled() bool {
	return m != nil && m.adminKey != ""
}

// ExtractToken reads a bearer token from Authorization, X-Api-Key, or X-Admin-Key.
func ExtractToken(r *http.Request) string {
	if ah := r.Header.Get("Authorization"); ah != "" {
		if strings.HasPrefix(ah, "Bearer ") || strings.HasPrefix(ah, "bearer ") {
			return strings.TrimSpace(ah[7:])
		}
	}
	if k := strings.TrimSpace(r.Header.Get("X-Api-Key")); k != "" {
		return k
	}
	if k := strings.TrimSpace(r.Header.Get("X-Admin-Key")); k != "" {
		return k
	}
	return ""
}

// VerifyAdmin checks whether the request carries the configured Admin key.
func (m *Manager) VerifyAdmin(r *http.Request) (string, bool) {
	if !m.Enabled() {
		return "dev-noauth", true
	}
	tok := ExtractToken(r)
	if tok == "" {
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(tok), []byte(m.adminKey)) == 1 {
		return "admin", true
	}
	return "", false
}

// VerifyTenant validates that the caller is either an admin or holds a valid,
// non-revoked API key scoped specifically to tenantID.
// Returns (actor, httpStatusOnFailure, error).
func (m *Manager) VerifyTenant(ctx context.Context, tenantID string, r *http.Request) (string, int, error) {
	if !m.Enabled() {
		return "dev-noauth", 0, nil
	}
	if actor, ok := m.VerifyAdmin(r); ok {
		return actor, 0, nil
	}
	tok := ExtractToken(r)
	if tok == "" {
		return "", http.StatusUnauthorized, fmt.Errorf("missing Authorization Bearer token or X-Api-Key")
	}
	if m.store == nil {
		return "", http.StatusUnauthorized, fmt.Errorf("invalid API key")
	}

	hash := HashKey(tok)
	var key *corestore.TenantAPIKey
	if raw, ok := m.cache.Load(hash); ok {
		ck := raw.(cachedKey)
		if time.Now().Before(ck.expiresAt) {
			key = ck.key
		} else {
			m.cache.Delete(hash)
		}
	}
	if key == nil {
		lookedUp, err := m.store.LookupAPIKeyByHash(ctx, hash)
		if err != nil {
			return "", http.StatusInternalServerError, fmt.Errorf("lookup api key: %w", err)
		}
		if lookedUp == nil || lookedUp.RevokedAt != nil {
			return "", http.StatusUnauthorized, fmt.Errorf("invalid or revoked API key")
		}
		key = lookedUp
		m.cache.Store(hash, cachedKey{key: key, expiresAt: time.Now().Add(m.cacheTTL)})
	}

	if key.TenantID != tenantID {
		return "", http.StatusForbidden, fmt.Errorf("API key is scoped to tenant %q, not %q", key.TenantID, tenantID)
	}
	return "key:" + key.KeyPrefix, 0, nil
}

// IssueKey generates a new cryptographically random API key for tenantID,
// persists ONLY its SHA-256 hash, and returns the one-time plaintext key.
func (m *Manager) IssueKey(ctx context.Context, tenantID, label string) (string, corestore.TenantAPIKey, error) {
	if m.store == nil {
		return "", corestore.TenantAPIKey{}, fmt.Errorf("platform store not configured")
	}
	raw := make([]byte, 28)
	if _, err := rand.Read(raw); err != nil {
		return "", corestore.TenantAPIKey{}, fmt.Errorf("rand.Read: %w", err)
	}
	prefix := "rcn_" + hex.EncodeToString(raw[:4])
	plaintext := prefix + "_" + hex.EncodeToString(raw[4:])
	rec := corestore.TenantAPIKey{
		TenantID:  tenantID,
		KeyPrefix: prefix,
		KeyHash:   HashKey(plaintext),
		Label:     label,
	}
	id, err := m.store.CreateTenantAPIKey(ctx, rec)
	if err != nil {
		return "", corestore.TenantAPIKey{}, err
	}
	rec.ID = id
	rec.CreatedAt = time.Now().UTC()
	return plaintext, rec, nil
}

// RevokeKey revokes an API key by ID and clears the in-memory verification cache.
func (m *Manager) RevokeKey(ctx context.Context, tenantID string, id int64) error {
	if m.store == nil {
		return fmt.Errorf("platform store not configured")
	}
	if err := m.store.RevokeTenantAPIKey(ctx, tenantID, id); err != nil {
		return err
	}
	// Clear cache entries so revocation takes effect immediately.
	m.cache.Range(func(k, _ any) bool {
		m.cache.Delete(k)
		return true
	})
	return nil
}

// HashKey returns the lowercase hex SHA-256 digest of a plaintext API key.
func HashKey(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}
