package corestore

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/travel-recon/recon/pkg/flows"
)

// MemoryStore is a concurrency-safe in-memory implementation of Repository
// enforcing the exact same invariants as PostgresStore (I1, I2, I5, I6, I8).
type MemoryStore struct {
	mu               sync.Mutex
	accountMap       map[[16]byte]flows.AccountMeta
	events           map[uint64]*LedgerEvent
	outbox           []OutboxEntry
	nextOutboxID     int64
	scheduled        map[int64]*ScheduledActionRow
	schedBySource    map[uint64]int64
	nextSchedID      int64
	sessions         map[int64]*ReconciliationSession
	sessionByRef     map[string]int64
	nextSessionID    int64
	exceptions       map[int64]*ReconciliationException
	nextExceptionID  int64
	configs          map[string]*ConfigVersion // keyed by ContentHash
	nextConfigID     int64
}

// NewMemoryStore creates a fresh in-memory Repository.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		accountMap:    make(map[[16]byte]flows.AccountMeta),
		events:        make(map[uint64]*LedgerEvent),
		scheduled:     make(map[int64]*ScheduledActionRow),
		schedBySource: make(map[uint64]int64),
		sessions:      make(map[int64]*ReconciliationSession),
		sessionByRef:  make(map[string]int64),
		exceptions:    make(map[int64]*ReconciliationException),
		configs:       make(map[string]*ConfigVersion),
	}
}

func (m *MemoryStore) UpsertAccountMap(_ context.Context, metas []flows.AccountMeta) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, meta := range metas {
		key := meta.ID.Bytes()
		if _, exists := m.accountMap[key]; !exists {
			kp := make([]string, len(meta.KeyParts))
			copy(kp, meta.KeyParts)
			meta.KeyParts = kp
			m.accountMap[key] = meta
		}
	}
	return nil
}

func (m *MemoryStore) ListAccountMap(_ context.Context) ([]flows.AccountMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]flows.AccountMeta, 0, len(m.accountMap))
	for _, meta := range m.accountMap {
		out = append(out, meta)
	}
	return out, nil
}

// ListAccountMapByNames returns only account map entries matching accountNames
// (or all entries if accountNames is empty).
func (m *MemoryStore) ListAccountMapByNames(_ context.Context, accountNames []string) ([]flows.AccountMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(accountNames) == 0 {
		out := make([]flows.AccountMeta, 0, len(m.accountMap))
		for _, meta := range m.accountMap {
			out = append(out, meta)
		}
		return out, nil
	}
	want := make(map[string]struct{}, len(accountNames))
	for _, n := range accountNames {
		want[n] = struct{}{}
	}
	var out []flows.AccountMeta
	for _, meta := range m.accountMap {
		if _, ok := want[meta.Name]; ok {
			out = append(out, meta)
		}
	}
	return out, nil
}

func (m *MemoryStore) GetLedgerEvent(_ context.Context, eventID uint64) (*LedgerEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ev, ok := m.events[eventID]
	if !ok {
		return nil, nil
	}
	cp := *ev
	return &cp, nil
}

func (m *MemoryStore) UpsertPendingEvent(_ context.Context, ev LedgerEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.events[ev.EventID]; ok {
		if existing.Status == "COMMITTED" {
			return ErrImmutableCommittedEvent
		}
		// Retry of a previously PENDING/FAILED event: reset to PENDING, preserving pinned timestamp.
		existing.Status = "PENDING"
		existing.FailureReason = ""
		if existing.EventTimestamp.IsZero() && !ev.EventTimestamp.IsZero() {
			existing.EventTimestamp = ev.EventTimestamp
		}
		return nil
	}
	ev.Status = "PENDING"
	ev.CreatedAt = time.Now().UTC()
	if ev.EventTimestamp.IsZero() {
		ev.EventTimestamp = ev.CreatedAt
	}
	cp := ev
	m.events[ev.EventID] = &cp
	return nil
}

func (m *MemoryStore) CommitEvent(_ context.Context, eventID uint64, transferIDs [][]byte, outbox []OutboxEntry, sched *ScheduledActionRow, cancelSourceEventIDs []uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ev, ok := m.events[eventID]
	if !ok {
		return fmt.Errorf("%w: ledger_event %d", ErrNotFound, eventID)
	}
	if ev.Status == "COMMITTED" {
		return ErrImmutableCommittedEvent
	}
	now := time.Now().UTC()
	ev.Status = "COMMITTED"
	ev.TBTransferIDs = transferIDs
	ev.FailureReason = ""
	ev.CommittedAt = &now

	for _, ob := range outbox {
		m.nextOutboxID++
		ob.ID = m.nextOutboxID
		ob.CreatedAt = now
		m.outbox = append(m.outbox, ob)
	}

	if sched != nil {
		if _, exists := m.schedBySource[sched.SourceEventID]; !exists {
			m.nextSchedID++
			cp := *sched
			cp.ID = m.nextSchedID
			cp.Status = "PENDING"
			cp.CreatedAt = now
			m.scheduled[cp.ID] = &cp
			m.schedBySource[cp.SourceEventID] = cp.ID
		}
	}

	for _, srcID := range cancelSourceEventIDs {
		if sid, ok := m.schedBySource[srcID]; ok {
			if row := m.scheduled[sid]; row != nil && row.Status == "PENDING" {
				row.Status = "CANCELLED"
			}
		}
	}
	return nil
}

func (m *MemoryStore) FailEvent(_ context.Context, eventID uint64, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ev, ok := m.events[eventID]
	if !ok {
		return fmt.Errorf("%w: ledger_event %d", ErrNotFound, eventID)
	}
	if ev.Status == "COMMITTED" {
		return ErrImmutableCommittedEvent
	}
	ev.Status = "FAILED"
	ev.FailureReason = reason
	return nil
}

func (m *MemoryStore) ListStalePendingEvents(_ context.Context, olderThan time.Time, limit int) ([]LedgerEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = 100
	}
	var out []LedgerEvent
	for _, ev := range m.events {
		if ev.Status == "PENDING" && !ev.CreatedAt.After(olderThan) {
			out = append(out, *ev)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *MemoryStore) ListUnpublishedOutbox(_ context.Context, limit int) ([]OutboxEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []OutboxEntry
	for _, ob := range m.outbox {
		if !ob.Published {
			out = append(out, ob)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *MemoryStore) MarkOutboxPublished(_ context.Context, ids []int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	idSet := make(map[int64]bool, len(ids))
	for _, id := range ids {
		idSet[id] = true
	}
	now := time.Now().UTC()
	for i := range m.outbox {
		if idSet[m.outbox[i].ID] {
			m.outbox[i].Published = true
			m.outbox[i].PublishedAt = &now
		}
	}
	return nil
}

// CountUnpublishedOutbox returns the number of unpublished CDC outbox rows.
func (m *MemoryStore) CountUnpublishedOutbox(_ context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, ob := range m.outbox {
		if !ob.Published {
			n++
		}
	}
	return n, nil
}

// CountPendingScheduledActions returns the number of PENDING TTL jobs.
func (m *MemoryStore) CountPendingScheduledActions(_ context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, row := range m.scheduled {
		if row.Status == "PENDING" {
			n++
		}
	}
	return n, nil
}

func (m *MemoryStore) ListDueScheduledActions(_ context.Context, now time.Time, limit int) ([]ScheduledActionRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ScheduledActionRow
	for _, row := range m.scheduled {
		if row.Status == "PENDING" && !row.FireAt.After(now) {
			out = append(out, *row)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *MemoryStore) MarkScheduledAction(_ context.Context, id int64, status, failureReason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.scheduled[id]
	if !ok {
		return fmt.Errorf("%w: scheduled_action %d", ErrNotFound, id)
	}
	row.Status = status
	row.FailureReason = failureReason
	if status == "FIRED" {
		now := time.Now().UTC()
		row.FiredAt = &now
	}
	return nil
}

func (m *MemoryStore) ListScheduledActions(_ context.Context) ([]ScheduledActionRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ScheduledActionRow, 0, len(m.scheduled))
	for _, row := range m.scheduled {
		out = append(out, *row)
	}
	return out, nil
}

func (m *MemoryStore) CreateReconciliationSession(_ context.Context, sess ReconciliationSession) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, dup := m.sessionByRef[sess.SessionRef]; dup {
		return 0, fmt.Errorf("duplicate session_ref %q", sess.SessionRef)
	}
	m.nextSessionID++
	sess.ID = m.nextSessionID
	sess.Status = "RUNNING"
	sess.RunAt = time.Now().UTC()
	cp := sess
	m.sessions[sess.ID] = &cp
	m.sessionByRef[sess.SessionRef] = sess.ID
	return sess.ID, nil
}

func (m *MemoryStore) FinishReconciliationSession(_ context.Context, sess ReconciliationSession) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.sessions[sess.ID]
	if !ok {
		return fmt.Errorf("%w: reconciliation_session %d", ErrNotFound, sess.ID)
	}
	// Invariant I8 enforced at repository boundary.
	if sess.Status == "COMPLETED" && !sess.BlockingProofsOK {
		return ErrBlockingProofFailed
	}
	now := time.Now().UTC()
	existing.Status = sess.Status
	existing.TotalAccounts = sess.TotalAccounts
	existing.Matched = sess.Matched
	existing.Exceptions = sess.Exceptions
	existing.ProofResults = sess.ProofResults
	existing.BlockingProofsOK = sess.BlockingProofsOK
	existing.CompletedAt = &now
	return nil
}

func (m *MemoryStore) GetReconciliationSession(_ context.Context, id int64) (*ReconciliationSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, nil
	}
	cp := *s
	return &cp, nil
}

func (m *MemoryStore) InsertReconciliationException(_ context.Context, exc ReconciliationException) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextExceptionID++
	exc.ID = m.nextExceptionID
	exc.ResolutionStatus = "OPEN"
	exc.CreatedAt = time.Now().UTC()
	cp := exc
	m.exceptions[exc.ID] = &cp
	return exc.ID, nil
}

func (m *MemoryStore) GetReconciliationException(_ context.Context, id int64) (*ReconciliationException, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	exc, ok := m.exceptions[id]
	if !ok {
		return nil, nil
	}
	cp := *exc
	return &cp, nil
}

func (m *MemoryStore) ListReconciliationExceptions(_ context.Context, sessionID int64) ([]ReconciliationException, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ReconciliationException
	for _, exc := range m.exceptions {
		if sessionID == 0 || exc.SessionID == sessionID {
			out = append(out, *exc)
		}
	}
	return out, nil
}

func (m *MemoryStore) ResolveReconciliationException(_ context.Context, id int64, status string, correctingEventID *uint64, notes string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	exc, ok := m.exceptions[id]
	if !ok {
		return fmt.Errorf("%w: reconciliation_exception %d", ErrNotFound, id)
	}
	now := time.Now().UTC()
	exc.ResolutionStatus = status
	exc.CorrectingEventID = correctingEventID
	exc.ResolutionNotes = notes
	exc.ResolvedAt = &now
	return nil
}

func (m *MemoryStore) SaveConfigVersion(_ context.Context, cv ConfigVersion) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.configs[cv.ContentHash]; ok {
		return existing.ID, nil
	}
	m.nextConfigID++
	cv.ID = m.nextConfigID
	if cv.Status == "" {
		cv.Status = "DRAFT"
	}
	cv.CreatedAt = time.Now().UTC()
	cp := cv
	m.configs[cv.ContentHash] = &cp
	return cv.ID, nil
}

func (m *MemoryStore) GetActiveConfigVersion(_ context.Context, specName string) (*ConfigVersion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, cv := range m.configs {
		if cv.SpecName == specName && cv.Status == "ACTIVE" {
			cp := *cv
			return &cp, nil
		}
	}
	return nil, nil
}

func (m *MemoryStore) ListConfigVersions(_ context.Context, specName string) ([]ConfigVersion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []ConfigVersion
	for _, cv := range m.configs {
		if specName == "" || cv.SpecName == specName {
			out = append(out, *cv)
		}
	}
	return out, nil
}

func (m *MemoryStore) ActivateConfigVersion(_ context.Context, contentHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	target, ok := m.configs[contentHash]
	if !ok {
		return fmt.Errorf("%w: config_version %s", ErrNotFound, contentHash)
	}
	for _, cv := range m.configs {
		if cv.SpecName == target.SpecName && cv.Status == "ACTIVE" {
			cv.Status = "SUPERSEDED"
		}
	}
	now := time.Now().UTC()
	target.Status = "ACTIVE"
	target.ActivatedAt = &now
	return nil
}

// Helper used by PostgresStore too.
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}

// MemoryPlatformStore implements PlatformStore in memory (for --sim dev & tests).
type MemoryPlatformStore struct {
	mu           sync.Mutex
	tenantStores map[string]*MemoryStore
	keys         map[int64]*TenantAPIKey
	keysByHash   map[string]int64
	nextKeyID    int64
	audit        []AuditLogEntry
	nextAuditID  int64
}

// NewMemoryPlatformStore creates an in-memory PlatformStore that also tracks
// per-tenant MemoryStores so BootstrapFromStore works identically without Postgres.
func NewMemoryPlatformStore() *MemoryPlatformStore {
	return &MemoryPlatformStore{
		tenantStores: make(map[string]*MemoryStore),
		keys:         make(map[int64]*TenantAPIKey),
		keysByHash:   make(map[string]int64),
	}
}

// ForTenant returns (or creates) the MemoryStore scoped to tenantID.
func (p *MemoryPlatformStore) ForTenant(tenantID string) *MemoryStore {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ms, ok := p.tenantStores[tenantID]; ok {
		return ms
	}
	ms := NewMemoryStore()
	p.tenantStores[tenantID] = ms
	return ms
}

func (p *MemoryPlatformStore) ListActiveTenants(ctx context.Context) ([]ActiveTenantConfig, error) {
	p.mu.Lock()
	stores := make(map[string]*MemoryStore, len(p.tenantStores))
	for k, v := range p.tenantStores {
		stores[k] = v
	}
	p.mu.Unlock()

	var out []ActiveTenantConfig
	for tid, ms := range stores {
		vers, err := ms.ListConfigVersions(ctx, "")
		if err != nil {
			return nil, err
		}
		for _, cv := range vers {
			if cv.Status == "ACTIVE" {
				act := cv.CreatedAt
				if cv.ActivatedAt != nil {
					act = *cv.ActivatedAt
				}
				out = append(out, ActiveTenantConfig{
					TenantID:    tid,
					SpecName:    cv.SpecName,
					Version:     cv.Version,
					ContentHash: cv.ContentHash,
					CUESource:   cv.CUESource,
					ActivatedAt: act,
				})
				break
			}
		}
	}
	return out, nil
}

func (p *MemoryPlatformStore) CreateTenantAPIKey(_ context.Context, key TenantAPIKey) (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nextKeyID++
	key.ID = p.nextKeyID
	key.CreatedAt = time.Now().UTC()
	cp := key
	p.keys[key.ID] = &cp
	p.keysByHash[key.KeyHash] = key.ID
	return key.ID, nil
}

func (p *MemoryPlatformStore) LookupAPIKeyByHash(_ context.Context, hash string) (*TenantAPIKey, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id, ok := p.keysByHash[hash]
	if !ok {
		return nil, nil
	}
	k := p.keys[id]
	if k.RevokedAt != nil {
		return nil, nil
	}
	cp := *k
	return &cp, nil
}

func (p *MemoryPlatformStore) ListTenantAPIKeys(_ context.Context, tenantID string) ([]TenantAPIKey, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []TenantAPIKey
	for _, k := range p.keys {
		if tenantID == "" || k.TenantID == tenantID {
			out = append(out, *k)
		}
	}
	return out, nil
}

func (p *MemoryPlatformStore) RevokeTenantAPIKey(_ context.Context, tenantID string, id int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	k, ok := p.keys[id]
	if !ok || (tenantID != "" && k.TenantID != tenantID) {
		return ErrNotFound
	}
	now := time.Now().UTC()
	k.RevokedAt = &now
	return nil
}

func (p *MemoryPlatformStore) AppendAuditLog(_ context.Context, entry AuditLogEntry) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nextAuditID++
	entry.ID = p.nextAuditID
	entry.CreatedAt = time.Now().UTC()
	p.audit = append(p.audit, entry)
	return nil
}

func (p *MemoryPlatformStore) ListAuditLogs(_ context.Context, limit int) ([]AuditLogEntry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if limit <= 0 {
		limit = 100
	}
	n := len(p.audit)
	start := 0
	if n > limit {
		start = n - limit
	}
	out := make([]AuditLogEntry, 0, n-start)
	for i := n - 1; i >= start; i-- {
		out = append(out, p.audit[i])
	}
	return out, nil
}
