package corestore

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tigerbeetle/tigerbeetle-go/pkg/types"
	"github.com/travel-recon/recon/pkg/flows"
)

//go:embed schema/*.sql
var schemaFS embed.FS

// PostgresStore implements Repository backed by PostgreSQL, scoped to tenantID.
type PostgresStore struct {
	pool     *pgxpool.Pool
	tenantID string
}

// NewPostgres connects to Postgres with a tuned connection pool and applies
// the core engine schema.
func NewPostgres(ctx context.Context, dsn string) (*PostgresStore, error) {
	return NewPostgresWithMaxConns(ctx, dsn, 32)
}

// NewPostgresWithMaxConns connects to Postgres with explicit max pool size.
func NewPostgresWithMaxConns(ctx context.Context, dsn string, maxConns int32) (*PostgresStore, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("corestore: pgxpool.ParseConfig: %w", err)
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("corestore: pgxpool.New: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("corestore: ping: %w", err)
	}
	s := &PostgresStore{pool: pool, tenantID: "default"}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("corestore: migrate: %w", err)
	}
	return s, nil
}

// ForTenant returns a lightweight Repository handle sharing the same connection
// pool with all reads and writes strictly scoped to tenantID.
func (s *PostgresStore) ForTenant(tenantID string) *PostgresStore {
	if tenantID == "" {
		tenantID = "default"
	}
	return &PostgresStore{pool: s.pool, tenantID: tenantID}
}

// Close closes the underlying connection pool.
func (s *PostgresStore) Close() { s.pool.Close() }

func (s *PostgresStore) migrate(ctx context.Context) error {
	entries, err := schemaFS.ReadDir("schema")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		sqlBytes, err := schemaFS.ReadFile("schema/" + entry.Name())
		if err != nil {
			return err
		}
		if _, err := s.pool.Exec(ctx, string(sqlBytes)); err != nil {
			return fmt.Errorf("exec %s: %w", entry.Name(), err)
		}
	}
	return nil
}

func (s *PostgresStore) UpsertAccountMap(ctx context.Context, metas []flows.AccountMeta) error {
	if len(metas) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, m := range metas {
		b := m.ID.Bytes()
		batch.Queue(`
			INSERT INTO tb_account_map (tb_account_id, tenant_id, account_name, account_type, ledger, key_parts)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (tb_account_id) DO NOTHING`,
			b[:], s.tenantID, m.Name, int16(m.Code), int32(m.Ledger), m.KeyParts)
	}
	br := s.pool.SendBatch(ctx, batch)
	defer br.Close()
	for i := range metas {
		if _, err := br.Exec(); err != nil {
			return fmt.Errorf("UpsertAccountMap[%d]: %w", i, err)
		}
	}
	return nil
}

func (s *PostgresStore) ListAccountMap(ctx context.Context) ([]flows.AccountMeta, error) {
	return s.ListAccountMapByNames(ctx, nil)
}

// ListAccountMapByNames fetches only tb_account_map rows matching accountNames
// (or all rows when accountNames is empty), avoiding full scans of high-cardinality
// per-booking accounts during reconciliation proofs.
func (s *PostgresStore) ListAccountMapByNames(ctx context.Context, accountNames []string) ([]flows.AccountMeta, error) {
	var rows pgx.Rows
	var err error
	if len(accountNames) == 0 {
		rows, err = s.pool.Query(ctx, `
			SELECT tb_account_id, account_name, account_type, ledger, key_parts
			FROM tb_account_map WHERE tenant_id = $1`, s.tenantID)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT tb_account_id, account_name, account_type, ledger, key_parts
			FROM tb_account_map WHERE tenant_id = $1 AND account_name = ANY($2)`, s.tenantID, accountNames)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []flows.AccountMeta
	for rows.Next() {
		var rawID []byte
		var name string
		var code int16
		var ledger int32
		var keyParts []string
		if err := rows.Scan(&rawID, &name, &code, &ledger, &keyParts); err != nil {
			return nil, err
		}
		var b [16]byte
		copy(b[:], rawID)
		out = append(out, flows.AccountMeta{
			ID:       types.BytesToUint128(b),
			Name:     name,
			Code:     uint16(code),
			Ledger:   uint32(ledger),
			KeyParts: keyParts,
		})
	}
	return out, rows.Err()
}

func (s *PostgresStore) GetLedgerEvent(ctx context.Context, eventID uint64) (*LedgerEvent, error) {
	var ev LedgerEvent
	var rawPayload []byte
	var failReason *string
	var evTS *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT event_id, correlation_id, event_source, flow_name, opcode, payload,
		       event_timestamp, tb_transfer_ids, status, failure_reason, created_at, committed_at
		FROM ledger_events WHERE tenant_id = $1 AND event_id = $2`, s.tenantID, int64(eventID),
	).Scan(
		&ev.EventID, &ev.CorrelationID, &ev.EventSource, &ev.FlowName, &ev.Opcode, &rawPayload,
		&evTS, &ev.TBTransferIDs, &ev.Status, &failReason, &ev.CreatedAt, &ev.CommittedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if evTS != nil {
		ev.EventTimestamp = *evTS
	} else {
		ev.EventTimestamp = ev.CreatedAt
	}
	if failReason != nil {
		ev.FailureReason = *failReason
	}
	_ = json.Unmarshal(rawPayload, &ev.Payload)
	return &ev, nil
}

func (s *PostgresStore) UpsertPendingEvent(ctx context.Context, ev LedgerEvent) error {
	evTS := ev.EventTimestamp
	if evTS.IsZero() {
		evTS = time.Now().UTC()
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO ledger_events (tenant_id, event_id, correlation_id, event_source, flow_name, opcode, payload, event_timestamp, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'PENDING')
		ON CONFLICT (tenant_id, event_id) DO UPDATE
		SET status = 'PENDING', failure_reason = NULL,
		    event_timestamp = COALESCE(ledger_events.event_timestamp, EXCLUDED.event_timestamp)`,
		s.tenantID, int64(ev.EventID), int64(ev.CorrelationID), ev.EventSource, ev.FlowName, int16(ev.Opcode), mustJSON(ev.Payload), evTS)
	if err != nil && strings.Contains(err.Error(), "Invariant I6") {
		return ErrImmutableCommittedEvent
	}
	return err
}

func (s *PostgresStore) CommitEvent(ctx context.Context, eventID uint64, transferIDs [][]byte, outbox []OutboxEntry, sched *ScheduledActionRow, cancelSourceEventIDs []uint64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE ledger_events
		SET status = 'COMMITTED', tb_transfer_ids = $1, failure_reason = NULL, committed_at = now()
		WHERE tenant_id = $2 AND event_id = $3`, transferIDs, s.tenantID, int64(eventID))
	if err != nil {
		if strings.Contains(err.Error(), "Invariant I6") {
			return ErrImmutableCommittedEvent
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: ledger_event %d", ErrNotFound, eventID)
	}

	if len(outbox) > 0 || sched != nil || len(cancelSourceEventIDs) > 0 {
		batch := &pgx.Batch{}
		for _, ob := range outbox {
			batch.Queue(`
				INSERT INTO tb_cdc_outbox
				  (tenant_id, event_id, flow_name, tb_transfer_id, ledger, amount, debit_account_id, credit_account_id, transfer_code, user_data_128, payload)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
				s.tenantID, int64(ob.EventID), ob.FlowName, ob.TBTransferID, int32(ob.Ledger), int64(ob.Amount),
				ob.DebitAccountID, ob.CreditAccountID, int16(ob.TransferCode), ob.UserData128, mustJSON(ob.Payload))
		}
		if sched != nil {
			batch.Queue(`
				INSERT INTO scheduled_actions (tenant_id, source_event_id, target_flow, payload, fire_at, status)
				VALUES ($1, $2, $3, $4, $5, 'PENDING')
				ON CONFLICT (tenant_id, source_event_id) DO NOTHING`,
				s.tenantID, int64(sched.SourceEventID), sched.TargetFlow, mustJSON(sched.Payload), sched.FireAt)
		}
		for _, srcID := range cancelSourceEventIDs {
			batch.Queue(`
				UPDATE scheduled_actions SET status = 'CANCELLED'
				WHERE tenant_id = $1 AND source_event_id = $2 AND status = 'PENDING'`, s.tenantID, int64(srcID))
		}
		br := tx.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return fmt.Errorf("commit batch[%d]: %w", i, err)
			}
		}
		if err := br.Close(); err != nil {
			return fmt.Errorf("commit batch close: %w", err)
		}
	}

	return tx.Commit(ctx)
}

func (s *PostgresStore) FailEvent(ctx context.Context, eventID uint64, reason string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE ledger_events SET status = 'FAILED', failure_reason = $1
		WHERE tenant_id = $2 AND event_id = $3`, reason, s.tenantID, int64(eventID))
	if err != nil && strings.Contains(err.Error(), "Invariant I6") {
		return ErrImmutableCommittedEvent
	}
	return err
}

func (s *PostgresStore) ListStalePendingEvents(ctx context.Context, olderThan time.Time, limit int) ([]LedgerEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT event_id, correlation_id, event_source, flow_name, opcode, payload,
		       event_timestamp, tb_transfer_ids, status, failure_reason, created_at, committed_at
		FROM ledger_events
		WHERE tenant_id = $1 AND status = 'PENDING' AND created_at <= $2
		ORDER BY created_at ASC LIMIT $3`, s.tenantID, olderThan, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LedgerEvent
	for rows.Next() {
		var ev LedgerEvent
		var rawPayload []byte
		var failReason *string
		var evTS *time.Time
		if err := rows.Scan(&ev.EventID, &ev.CorrelationID, &ev.EventSource, &ev.FlowName, &ev.Opcode, &rawPayload,
			&evTS, &ev.TBTransferIDs, &ev.Status, &failReason, &ev.CreatedAt, &ev.CommittedAt); err != nil {
			return nil, err
		}
		if evTS != nil {
			ev.EventTimestamp = *evTS
		} else {
			ev.EventTimestamp = ev.CreatedAt
		}
		if failReason != nil {
			ev.FailureReason = *failReason
		}
		_ = json.Unmarshal(rawPayload, &ev.Payload)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ListUnpublishedOutbox(ctx context.Context, limit int) ([]OutboxEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, event_id, flow_name, tb_transfer_id, ledger, amount, debit_account_id,
		       credit_account_id, transfer_code, user_data_128, payload, published, created_at, published_at
		FROM tb_cdc_outbox WHERE tenant_id = $1 AND published = false ORDER BY id ASC LIMIT $2`, s.tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []OutboxEntry
	for rows.Next() {
		var ob OutboxEntry
		var rawPayload []byte
		if err := rows.Scan(&ob.ID, &ob.EventID, &ob.FlowName, &ob.TBTransferID, &ob.Ledger, &ob.Amount,
			&ob.DebitAccountID, &ob.CreditAccountID, &ob.TransferCode, &ob.UserData128,
			&rawPayload, &ob.Published, &ob.CreatedAt, &ob.PublishedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(rawPayload, &ob.Payload)
		out = append(out, ob)
	}
	return out, rows.Err()
}

func (s *PostgresStore) MarkOutboxPublished(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE tb_cdc_outbox SET published = true, published_at = now()
		WHERE tenant_id = $1 AND id = ANY($2)`, s.tenantID, ids)
	return err
}

// CountUnpublishedOutbox returns the number of unpublished CDC outbox rows for this tenant.
func (s *PostgresStore) CountUnpublishedOutbox(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM tb_cdc_outbox WHERE tenant_id = $1 AND published = false`, s.tenantID).Scan(&n)
	return n, err
}

// CountPendingScheduledActions returns the number of PENDING TTL jobs for this tenant.
func (s *PostgresStore) CountPendingScheduledActions(ctx context.Context) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `
		SELECT count(*) FROM scheduled_actions WHERE tenant_id = $1 AND status = 'PENDING'`, s.tenantID).Scan(&n)
	return n, err
}

// ListDueScheduledActions atomically claims due PENDING actions using
// FOR UPDATE SKIP LOCKED with a 30-second lease so multiple recon-engine
// replicas never double-fire the same scheduled action.
func (s *PostgresStore) ListDueScheduledActions(ctx context.Context, now time.Time, limit int) ([]ScheduledActionRow, error) {
	if limit <= 0 {
		limit = 100
	}
	leaseUntil := now.Add(30 * time.Second)
	rows, err := s.pool.Query(ctx, `
		UPDATE scheduled_actions
		SET claimed_until = $4
		WHERE id IN (
			SELECT id FROM scheduled_actions
			WHERE tenant_id = $1
			  AND status = 'PENDING'
			  AND fire_at <= $2
			  AND (claimed_until IS NULL OR claimed_until <= $2)
			ORDER BY fire_at ASC
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		)
		RETURNING id, source_event_id, target_flow, payload, fire_at, status, failure_reason, created_at, fired_at`,
		s.tenantID, now, limit, leaseUntil)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanScheduledRows(rows)
}

func (s *PostgresStore) ListScheduledActions(ctx context.Context) ([]ScheduledActionRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, source_event_id, target_flow, payload, fire_at, status, failure_reason, created_at, fired_at
		FROM scheduled_actions WHERE tenant_id = $1 ORDER BY id ASC`, s.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanScheduledRows(rows)
}

func scanScheduledRows(rows pgx.Rows) ([]ScheduledActionRow, error) {
	var out []ScheduledActionRow
	for rows.Next() {
		var r ScheduledActionRow
		var rawPayload []byte
		var failReason *string
		if err := rows.Scan(&r.ID, &r.SourceEventID, &r.TargetFlow, &rawPayload, &r.FireAt, &r.Status, &failReason, &r.CreatedAt, &r.FiredAt); err != nil {
			return nil, err
		}
		if failReason != nil {
			r.FailureReason = *failReason
		}
		_ = json.Unmarshal(rawPayload, &r.Payload)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) MarkScheduledAction(ctx context.Context, id int64, status, failureReason string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE scheduled_actions
		SET status = $1, failure_reason = $2, fired_at = CASE WHEN $1 = 'FIRED' THEN now() ELSE fired_at END
		WHERE tenant_id = $3 AND id = $4`, status, failureReason, s.tenantID, id)
	return err
}

func (s *PostgresStore) CreateReconciliationSession(ctx context.Context, sess ReconciliationSession) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO reconciliation_sessions (tenant_id, session_ref, scope, triggered_by, status)
		VALUES ($1, $2, $3, $4, 'RUNNING') RETURNING id`,
		s.tenantID, sess.SessionRef, sess.Scope, sess.TriggeredBy).Scan(&id)
	return id, err
}

func (s *PostgresStore) FinishReconciliationSession(ctx context.Context, sess ReconciliationSession) error {
	if sess.Status == "COMPLETED" && !sess.BlockingProofsOK {
		return ErrBlockingProofFailed
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE reconciliation_sessions
		SET status = $1, total_accounts = $2, matched = $3, exceptions = $4,
		    proof_results = $5, blocking_proofs_ok = $6, completed_at = now()
		WHERE tenant_id = $7 AND id = $8`,
		sess.Status, sess.TotalAccounts, sess.Matched, sess.Exceptions,
		mustJSON(sess.ProofResults), sess.BlockingProofsOK, s.tenantID, sess.ID)
	return err
}

func (s *PostgresStore) GetReconciliationSession(ctx context.Context, id int64) (*ReconciliationSession, error) {
	var sess ReconciliationSession
	var rawProofs []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, session_ref, scope, triggered_by, status, total_accounts, matched, exceptions,
		       proof_results, blocking_proofs_ok, run_at, completed_at
		FROM reconciliation_sessions WHERE tenant_id = $1 AND id = $2`, s.tenantID, id,
	).Scan(&sess.ID, &sess.SessionRef, &sess.Scope, &sess.TriggeredBy, &sess.Status,
		&sess.TotalAccounts, &sess.Matched, &sess.Exceptions, &rawProofs,
		&sess.BlockingProofsOK, &sess.RunAt, &sess.CompletedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	_ = json.Unmarshal(rawProofs, &sess.ProofResults)
	return &sess, nil
}

func (s *PostgresStore) InsertReconciliationException(ctx context.Context, exc ReconciliationException) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO reconciliation_exceptions
		  (tenant_id, session_id, account_name, tb_account_id, key_parts, expected_values, actual_values, deltas, resolution_status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'OPEN') RETURNING id`,
		s.tenantID, exc.SessionID, exc.AccountName, exc.TBAccountID, exc.KeyParts,
		mustJSON(exc.ExpectedValues), mustJSON(exc.ActualValues), mustJSON(exc.Deltas),
	).Scan(&id)
	return id, err
}

func (s *PostgresStore) GetReconciliationException(ctx context.Context, id int64) (*ReconciliationException, error) {
	var exc ReconciliationException
	var expB, actB, delB []byte
	var notes *string
	var corrID *int64
	err := s.pool.QueryRow(ctx, `
		SELECT id, session_id, account_name, tb_account_id, key_parts, expected_values, actual_values, deltas,
		       resolution_status, correcting_event_id, resolution_notes, created_at, resolved_at
		FROM reconciliation_exceptions WHERE tenant_id = $1 AND id = $2`, s.tenantID, id,
	).Scan(&exc.ID, &exc.SessionID, &exc.AccountName, &exc.TBAccountID, &exc.KeyParts,
		&expB, &actB, &delB, &exc.ResolutionStatus, &corrID, &notes, &exc.CreatedAt, &exc.ResolvedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	_ = json.Unmarshal(expB, &exc.ExpectedValues)
	_ = json.Unmarshal(actB, &exc.ActualValues)
	_ = json.Unmarshal(delB, &exc.Deltas)
	if notes != nil {
		exc.ResolutionNotes = *notes
	}
	if corrID != nil {
		u := uint64(*corrID)
		exc.CorrectingEventID = &u
	}
	return &exc, nil
}

func (s *PostgresStore) ListReconciliationExceptions(ctx context.Context, sessionID int64) ([]ReconciliationException, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, session_id, account_name, tb_account_id, key_parts, expected_values, actual_values, deltas,
		       resolution_status, correcting_event_id, resolution_notes, created_at, resolved_at
		FROM reconciliation_exceptions
		WHERE tenant_id = $1 AND ($2 = 0 OR session_id = $2)
		ORDER BY id ASC`, s.tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ReconciliationException
	for rows.Next() {
		var exc ReconciliationException
		var expB, actB, delB []byte
		var notes *string
		var corrID *int64
		if err := rows.Scan(&exc.ID, &exc.SessionID, &exc.AccountName, &exc.TBAccountID, &exc.KeyParts,
			&expB, &actB, &delB, &exc.ResolutionStatus, &corrID, &notes, &exc.CreatedAt, &exc.ResolvedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(expB, &exc.ExpectedValues)
		_ = json.Unmarshal(actB, &exc.ActualValues)
		_ = json.Unmarshal(delB, &exc.Deltas)
		if notes != nil {
			exc.ResolutionNotes = *notes
		}
		if corrID != nil {
			u := uint64(*corrID)
			exc.CorrectingEventID = &u
		}
		out = append(out, exc)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ResolveReconciliationException(ctx context.Context, id int64, status string, correctingEventID *uint64, notes string) error {
	var corr *int64
	if correctingEventID != nil {
		v := int64(*correctingEventID)
		corr = &v
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE reconciliation_exceptions
		SET resolution_status = $1, correcting_event_id = $2, resolution_notes = $3, resolved_at = now()
		WHERE tenant_id = $4 AND id = $5`, status, corr, notes, s.tenantID, id)
	return err
}

func (s *PostgresStore) SaveConfigVersion(ctx context.Context, cv ConfigVersion) (int64, error) {
	var id int64
	if cv.Status == "" {
		cv.Status = "DRAFT"
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO config_versions (tenant_id, spec_name, version, content_hash, cue_source, canonical_json, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (tenant_id, content_hash) DO UPDATE SET spec_name = EXCLUDED.spec_name
		RETURNING id`,
		s.tenantID, cv.SpecName, cv.Version, cv.ContentHash, cv.CUESource, cv.CanonicalJSON, cv.Status).Scan(&id)
	return id, err
}

func (s *PostgresStore) GetActiveConfigVersion(ctx context.Context, specName string) (*ConfigVersion, error) {
	var cv ConfigVersion
	err := s.pool.QueryRow(ctx, `
		SELECT id, spec_name, version, content_hash, cue_source, canonical_json, status, created_at, activated_at
		FROM config_versions WHERE tenant_id = $1 AND spec_name = $2 AND status = 'ACTIVE' LIMIT 1`, s.tenantID, specName,
	).Scan(&cv.ID, &cv.SpecName, &cv.Version, &cv.ContentHash, &cv.CUESource, &cv.CanonicalJSON, &cv.Status, &cv.CreatedAt, &cv.ActivatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &cv, nil
}

func (s *PostgresStore) ListConfigVersions(ctx context.Context, specName string) ([]ConfigVersion, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, spec_name, version, content_hash, cue_source, canonical_json, status, created_at, activated_at
		FROM config_versions WHERE tenant_id = $1 AND ($2 = '' OR spec_name = $2) ORDER BY id DESC`, s.tenantID, specName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConfigVersion
	for rows.Next() {
		var cv ConfigVersion
		if err := rows.Scan(&cv.ID, &cv.SpecName, &cv.Version, &cv.ContentHash, &cv.CUESource, &cv.CanonicalJSON, &cv.Status, &cv.CreatedAt, &cv.ActivatedAt); err != nil {
			return nil, err
		}
		out = append(out, cv)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ActivateConfigVersion(ctx context.Context, contentHash string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var specName string
	if err := tx.QueryRow(ctx, `SELECT spec_name FROM config_versions WHERE tenant_id = $1 AND content_hash = $2`, s.tenantID, contentHash).Scan(&specName); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: config_version %s", ErrNotFound, contentHash)
		}
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE config_versions SET status = 'SUPERSEDED' WHERE tenant_id = $1 AND spec_name = $2 AND status = 'ACTIVE'`, s.tenantID, specName); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE config_versions SET status = 'ACTIVE', activated_at = now() WHERE tenant_id = $1 AND content_hash = $2`, s.tenantID, contentHash); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// --- PlatformStore implementation on PostgresStore ---

func (s *PostgresStore) ListActiveTenants(ctx context.Context) ([]ActiveTenantConfig, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (tenant_id) tenant_id, spec_name, version, content_hash, cue_source, COALESCE(activated_at, created_at)
		FROM config_versions
		WHERE status = 'ACTIVE'
		ORDER BY tenant_id, COALESCE(activated_at, created_at) DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActiveTenantConfig
	for rows.Next() {
		var c ActiveTenantConfig
		if err := rows.Scan(&c.TenantID, &c.SpecName, &c.Version, &c.ContentHash, &c.CUESource, &c.ActivatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CreateTenantAPIKey(ctx context.Context, key TenantAPIKey) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		INSERT INTO tenant_api_keys (tenant_id, key_prefix, key_hash, label)
		VALUES ($1, $2, $3, $4) RETURNING id`,
		key.TenantID, key.KeyPrefix, key.KeyHash, key.Label).Scan(&id)
	return id, err
}

func (s *PostgresStore) LookupAPIKeyByHash(ctx context.Context, hash string) (*TenantAPIKey, error) {
	var k TenantAPIKey
	err := s.pool.QueryRow(ctx, `
		SELECT id, tenant_id, key_prefix, key_hash, label, created_at, revoked_at
		FROM tenant_api_keys WHERE key_hash = $1 AND revoked_at IS NULL`, hash,
	).Scan(&k.ID, &k.TenantID, &k.KeyPrefix, &k.KeyHash, &k.Label, &k.CreatedAt, &k.RevokedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &k, nil
}

func (s *PostgresStore) ListTenantAPIKeys(ctx context.Context, tenantID string) ([]TenantAPIKey, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, tenant_id, key_prefix, key_hash, label, created_at, revoked_at
		FROM tenant_api_keys
		WHERE ($1 = '' OR tenant_id = $1)
		ORDER BY id DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TenantAPIKey
	for rows.Next() {
		var k TenantAPIKey
		if err := rows.Scan(&k.ID, &k.TenantID, &k.KeyPrefix, &k.KeyHash, &k.Label, &k.CreatedAt, &k.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *PostgresStore) RevokeTenantAPIKey(ctx context.Context, tenantID string, id int64) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE tenant_api_keys SET revoked_at = now()
		WHERE id = $1 AND ($2 = '' OR tenant_id = $2) AND revoked_at IS NULL`, id, tenantID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) AppendAuditLog(ctx context.Context, entry AuditLogEntry) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO admin_audit_log (actor, tenant_id, action, target, details)
		VALUES ($1, $2, $3, $4, $5)`,
		entry.Actor, entry.TenantID, entry.Action, entry.Target, mustJSON(entry.Details))
	return err
}

func (s *PostgresStore) ListAuditLogs(ctx context.Context, limit int) ([]AuditLogEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, actor, tenant_id, action, target, details, created_at
		FROM admin_audit_log ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditLogEntry
	for rows.Next() {
		var e AuditLogEntry
		var raw []byte
		if err := rows.Scan(&e.ID, &e.Actor, &e.TenantID, &e.Action, &e.Target, &raw, &e.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(raw, &e.Details)
		out = append(out, e)
	}
	return out, rows.Err()
}
