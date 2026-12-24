// Package corestore provides domain-agnostic persistence for the Core Ledger
// Engine: tb_account_map (I1), ledger_events (I2/I3/I6), tb_cdc_outbox,
// scheduled_actions (I5), reconciliation_sessions/exceptions (P1/P2/I8), and
// config_versions (Option B).
package corestore

import (
	"context"
	"errors"
	"time"

	"github.com/travel-recon/recon/pkg/flows"
)

var (
	// ErrImmutableCommittedEvent is returned when attempting to modify a
	// COMMITTED ledger_events row (Invariant I6).
	ErrImmutableCommittedEvent = errors.New("corestore: COMMITTED ledger event is immutable (Invariant I6)")

	// ErrBlockingProofFailed is returned when attempting to mark a
	// reconciliation session COMPLETED while blocking proofs failed (Invariant I8).
	ErrBlockingProofFailed = errors.New("corestore: cannot mark reconciliation session COMPLETED when blocking proofs failed (Invariant I8)")

	// ErrNotFound is returned when a requested record does not exist.
	ErrNotFound = errors.New("corestore: record not found")
)

// LedgerEvent represents one row in ledger_events.
type LedgerEvent struct {
	EventID        uint64         `json:"event_id"`
	CorrelationID  uint64         `json:"correlation_id"`
	EventSource    string         `json:"event_source"`
	FlowName       string         `json:"flow_name"`
	Opcode         uint16         `json:"opcode"`
	Payload        map[string]any `json:"payload"`
	EventTimestamp time.Time      `json:"event_timestamp,omitempty"`
	TBTransferIDs  [][]byte       `json:"tb_transfer_ids,omitempty"`
	Status         string         `json:"status"` // PENDING | COMMITTED | FAILED
	FailureReason  string         `json:"failure_reason,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	CommittedAt    *time.Time     `json:"committed_at,omitempty"`
}

// ActiveTenantConfig represents a tenant's persisted ACTIVE config for restart recovery.
type ActiveTenantConfig struct {
	TenantID    string    `json:"tenant_id"`
	SpecName    string    `json:"spec_name"`
	Version     string    `json:"version"`
	ContentHash string    `json:"content_hash"`
	CUESource   string    `json:"cue_source"`
	ActivatedAt time.Time `json:"activated_at"`
}

// TenantAPIKey represents a scoped per-tenant API key (only SHA-256 hash stored).
type TenantAPIKey struct {
	ID        int64      `json:"id"`
	TenantID  string     `json:"tenant_id"`
	KeyPrefix string     `json:"key_prefix"`
	KeyHash   string     `json:"-"`
	Label     string     `json:"label"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// AuditLogEntry records an administrative or security-sensitive action.
type AuditLogEntry struct {
	ID        int64          `json:"id"`
	Actor     string         `json:"actor"`
	TenantID  string         `json:"tenant_id,omitempty"`
	Action    string         `json:"action"`
	Target    string         `json:"target,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
}

// OutboxEntry represents one row in tb_cdc_outbox.
type OutboxEntry struct {
	ID              int64          `json:"id"`
	EventID         uint64         `json:"event_id"`
	FlowName        string         `json:"flow_name"`
	TBTransferID    []byte         `json:"tb_transfer_id"`
	Ledger          uint32         `json:"ledger"`
	Amount          uint64         `json:"amount"`
	DebitAccountID  []byte         `json:"debit_account_id"`
	CreditAccountID []byte         `json:"credit_account_id"`
	TransferCode    uint16         `json:"transfer_code"`
	UserData128     []byte         `json:"user_data_128"`
	Payload         map[string]any `json:"payload"`
	Published       bool           `json:"published"`
	CreatedAt       time.Time      `json:"created_at"`
	PublishedAt     *time.Time     `json:"published_at,omitempty"`
}

// ScheduledActionRow represents one row in scheduled_actions (Invariant I5).
type ScheduledActionRow struct {
	ID            int64          `json:"id"`
	SourceEventID uint64         `json:"source_event_id"`
	TargetFlow    string         `json:"target_flow"`
	Payload       map[string]any `json:"payload"`
	FireAt        time.Time      `json:"fire_at"`
	Status        string         `json:"status"` // PENDING | FIRED | CANCELLED | FAILED
	FailureReason string         `json:"failure_reason,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	FiredAt       *time.Time     `json:"fired_at,omitempty"`
}

// ReconciliationSession represents one row in reconciliation_sessions.
type ReconciliationSession struct {
	ID               int64          `json:"id"`
	SessionRef       string         `json:"session_ref"`
	Scope            string         `json:"scope"`
	TriggeredBy      string         `json:"triggered_by"`
	Status           string         `json:"status"` // RUNNING | COMPLETED | FAILED
	TotalAccounts    int            `json:"total_accounts"`
	Matched          int            `json:"matched"`
	Exceptions       int            `json:"exceptions"`
	ProofResults     map[string]any `json:"proof_results"`
	BlockingProofsOK bool           `json:"blocking_proofs_ok"`
	RunAt            time.Time      `json:"run_at"`
	CompletedAt      *time.Time     `json:"completed_at,omitempty"`
}

// ReconciliationException represents one row in reconciliation_exceptions.
type ReconciliationException struct {
	ID                int64            `json:"id"`
	SessionID         int64            `json:"session_id"`
	AccountName       string           `json:"account_name"`
	TBAccountID       []byte           `json:"tb_account_id"`
	KeyParts          []string         `json:"key_parts"`
	ExpectedValues    map[string]int64 `json:"expected_values"`
	ActualValues      map[string]int64 `json:"actual_values"`
	Deltas            map[string]int64 `json:"deltas"`
	ResolutionStatus  string           `json:"resolution_status"` // OPEN | CORRECTED | VENDOR_ERROR | WRITTEN_OFF
	CorrectingEventID *uint64          `json:"correcting_event_id,omitempty"`
	ResolutionNotes   string           `json:"resolution_notes,omitempty"`
	CreatedAt         time.Time        `json:"created_at"`
	ResolvedAt        *time.Time       `json:"resolved_at,omitempty"`
}

// ConfigVersion represents one versioned CUE spec snapshot (Option B).
type ConfigVersion struct {
	ID            int64      `json:"id"`
	SpecName      string     `json:"spec_name"`
	Version       string     `json:"version"`
	ContentHash   string     `json:"content_hash"`
	CUESource     string     `json:"cue_source"`
	CanonicalJSON []byte     `json:"canonical_json"`
	Status        string     `json:"status"` // DRAFT | ACTIVE | SUPERSEDED
	CreatedAt     time.Time  `json:"created_at"`
	ActivatedAt   *time.Time `json:"activated_at,omitempty"`
}

// Repository defines the domain-agnostic persistence boundary for the Core
// Ledger Engine. Implemented by PostgresStore (production) and MemoryStore (tests).
type Repository interface {
	// Accounts (Invariant I1)
	UpsertAccountMap(ctx context.Context, metas []flows.AccountMeta) error
	ListAccountMap(ctx context.Context) ([]flows.AccountMeta, error)

	// Ledger events (Invariants I2, I3, I6)
	GetLedgerEvent(ctx context.Context, eventID uint64) (*LedgerEvent, error)
	UpsertPendingEvent(ctx context.Context, ev LedgerEvent) error
	CommitEvent(ctx context.Context, eventID uint64, transferIDs [][]byte, outbox []OutboxEntry, sched *ScheduledActionRow, cancelSourceEventIDs []uint64) error
	FailEvent(ctx context.Context, eventID uint64, reason string) error
	ListStalePendingEvents(ctx context.Context, olderThan time.Time, limit int) ([]LedgerEvent, error)

	// Outbox
	ListUnpublishedOutbox(ctx context.Context, limit int) ([]OutboxEntry, error)
	MarkOutboxPublished(ctx context.Context, ids []int64) error

	// Durable scheduled actions (Invariant I5)
	ListDueScheduledActions(ctx context.Context, now time.Time, limit int) ([]ScheduledActionRow, error)
	MarkScheduledAction(ctx context.Context, id int64, status, failureReason string) error
	ListScheduledActions(ctx context.Context) ([]ScheduledActionRow, error)

	// Reconciliation (P1, P2, I8)
	CreateReconciliationSession(ctx context.Context, sess ReconciliationSession) (int64, error)
	FinishReconciliationSession(ctx context.Context, sess ReconciliationSession) error
	GetReconciliationSession(ctx context.Context, id int64) (*ReconciliationSession, error)
	InsertReconciliationException(ctx context.Context, exc ReconciliationException) (int64, error)
	GetReconciliationException(ctx context.Context, id int64) (*ReconciliationException, error)
	ListReconciliationExceptions(ctx context.Context, sessionID int64) ([]ReconciliationException, error)
	ResolveReconciliationException(ctx context.Context, id int64, status string, correctingEventID *uint64, notes string) error

	// Config versions (Option B)
	SaveConfigVersion(ctx context.Context, cv ConfigVersion) (int64, error)
	GetActiveConfigVersion(ctx context.Context, specName string) (*ConfigVersion, error)
	ListConfigVersions(ctx context.Context, specName string) ([]ConfigVersion, error)
	ActivateConfigVersion(ctx context.Context, contentHash string) error
}

// PlatformStore manages cross-tenant operational metadata: restart bootstrap of
// active tenant configs, per-tenant API keys, and the immutable admin audit log.
type PlatformStore interface {
	ListActiveTenants(ctx context.Context) ([]ActiveTenantConfig, error)
	CreateTenantAPIKey(ctx context.Context, key TenantAPIKey) (int64, error)
	LookupAPIKeyByHash(ctx context.Context, hash string) (*TenantAPIKey, error)
	ListTenantAPIKeys(ctx context.Context, tenantID string) ([]TenantAPIKey, error)
	RevokeTenantAPIKey(ctx context.Context, tenantID string, id int64) error
	AppendAuditLog(ctx context.Context, entry AuditLogEntry) error
	ListAuditLogs(ctx context.Context, limit int) ([]AuditLogEntry, error)
}
