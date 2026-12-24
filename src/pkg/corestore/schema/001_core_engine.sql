-- Core Ledger Engine schema (100% domain-agnostic).
-- Enforces I1 (tb_account_map), I2/I3 (event_id PK), I5 (scheduled_actions),
-- I6 (immutability trigger on COMMITTED ledger_events), I8 (blocking_proofs_ok
-- CHECK on reconciliation_sessions), CDC outbox, and Option B config_versions.

CREATE TABLE IF NOT EXISTS tb_account_map (
    tb_account_id BYTEA       PRIMARY KEY, -- 16-byte uint128
    account_name  TEXT        NOT NULL,    -- logical account name from CUE spec
    account_type  SMALLINT    NOT NULL,
    ledger        INTEGER     NOT NULL,
    key_parts     TEXT[]      NOT NULL,    -- exact args passed to DeriveAccountID
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_tb_account_map_name ON tb_account_map (account_name);

CREATE TABLE IF NOT EXISTS ledger_events (
    event_id        BIGINT      PRIMARY KEY, -- source-assigned positive ID (I2 + I3)
    correlation_id  BIGINT      NOT NULL,
    event_source    TEXT        NOT NULL,
    flow_name       TEXT        NOT NULL,
    opcode          SMALLINT    NOT NULL,
    payload         JSONB       NOT NULL,
    tb_transfer_ids BYTEA[]     NOT NULL DEFAULT '{}',
    status          TEXT        NOT NULL DEFAULT 'PENDING'
                      CHECK (status IN ('PENDING', 'COMMITTED', 'FAILED')),
    failure_reason  TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    committed_at    TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_ledger_events_flow_status ON ledger_events (flow_name, status);
CREATE INDEX IF NOT EXISTS idx_ledger_events_corr ON ledger_events (correlation_id);

-- Invariant I6: Committed ledger events are immutable. Corrections must issue
-- new events and new forward TigerBeetle transfers.
CREATE OR REPLACE FUNCTION prevent_committed_ledger_event_mutation()
RETURNS TRIGGER AS $$
BEGIN
    IF OLD.status = 'COMMITTED' THEN
        RAISE EXCEPTION 'Invariant I6 violation: COMMITTED ledger_events row (event_id=%) is immutable', OLD.event_id;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_ledger_events_immutable ON ledger_events;
CREATE TRIGGER trg_ledger_events_immutable
BEFORE UPDATE OR DELETE ON ledger_events
FOR EACH ROW EXECUTE FUNCTION prevent_committed_ledger_event_mutation();

-- Phase 1 GL / downstream CDC delivery boundary. Written in the same Postgres
-- transaction as the ledger_events COMMITTED transition.
CREATE TABLE IF NOT EXISTS tb_cdc_outbox (
    id                BIGSERIAL   PRIMARY KEY,
    event_id          BIGINT      NOT NULL REFERENCES ledger_events(event_id),
    flow_name         TEXT        NOT NULL,
    tb_transfer_id    BYTEA       NOT NULL,
    ledger            INTEGER     NOT NULL,
    amount            BIGINT      NOT NULL,
    debit_account_id  BYTEA       NOT NULL,
    credit_account_id BYTEA       NOT NULL,
    transfer_code     SMALLINT    NOT NULL,
    user_data_128     BYTEA       NOT NULL,
    payload           JSONB       NOT NULL,
    published         BOOLEAN     NOT NULL DEFAULT false,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at      TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_tb_cdc_outbox_unpublished ON tb_cdc_outbox (id) WHERE published = false;

-- Durable delayed action queue (Invariant I5: e.g. HOLD -> 15m auto-VOID).
-- Survives process restarts and works identically for HTTP and NATS ingestion.
CREATE TABLE IF NOT EXISTS scheduled_actions (
    id              BIGSERIAL   PRIMARY KEY,
    source_event_id BIGINT      NOT NULL UNIQUE REFERENCES ledger_events(event_id),
    target_flow     TEXT        NOT NULL,
    payload         JSONB       NOT NULL,
    fire_at         TIMESTAMPTZ NOT NULL,
    status          TEXT        NOT NULL DEFAULT 'PENDING'
                      CHECK (status IN ('PENDING', 'FIRED', 'CANCELLED', 'FAILED')),
    failure_reason  TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    fired_at        TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_scheduled_actions_due ON scheduled_actions (fire_at) WHERE status = 'PENDING';

-- Reconciliation sessions (P1, P2, Invariant I8).
CREATE TABLE IF NOT EXISTS reconciliation_sessions (
    id                 BIGSERIAL   PRIMARY KEY,
    session_ref        TEXT        NOT NULL UNIQUE,
    scope              TEXT        NOT NULL,
    triggered_by       TEXT        NOT NULL,
    status             TEXT        NOT NULL DEFAULT 'RUNNING'
                         CHECK (status IN ('RUNNING', 'COMPLETED', 'FAILED')),
    total_accounts     INTEGER     NOT NULL DEFAULT 0,
    matched            INTEGER     NOT NULL DEFAULT 0,
    exceptions         INTEGER     NOT NULL DEFAULT 0,
    proof_results      JSONB       NOT NULL DEFAULT '{}',
    blocking_proofs_ok BOOLEAN     NOT NULL DEFAULT false,
    run_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at       TIMESTAMPTZ,
    CONSTRAINT recon_i8_blocking_proofs_required CHECK (
        status <> 'COMPLETED' OR blocking_proofs_ok = true
    )
);

CREATE TABLE IF NOT EXISTS reconciliation_exceptions (
    id                  BIGSERIAL   PRIMARY KEY,
    session_id          BIGINT      NOT NULL REFERENCES reconciliation_sessions(id),
    account_name        TEXT        NOT NULL,
    tb_account_id       BYTEA       NOT NULL,
    key_parts           TEXT[]      NOT NULL,
    expected_values     JSONB       NOT NULL,
    actual_values       JSONB       NOT NULL,
    deltas              JSONB       NOT NULL,
    resolution_status   TEXT        NOT NULL DEFAULT 'OPEN'
                          CHECK (resolution_status IN ('OPEN', 'CORRECTED', 'VENDOR_ERROR', 'WRITTEN_OFF')),
    correcting_event_id BIGINT      REFERENCES ledger_events(event_id),
    resolution_notes    TEXT,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at         TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_recon_exceptions_session ON reconciliation_exceptions (session_id);
CREATE INDEX IF NOT EXISTS idx_recon_exceptions_open ON reconciliation_exceptions (resolution_status) WHERE resolution_status = 'OPEN';

-- Option B prep: versioned CUE domain configs stored with immutable content hash.
CREATE TABLE IF NOT EXISTS config_versions (
    id             BIGSERIAL   PRIMARY KEY,
    spec_name      TEXT        NOT NULL,
    version        TEXT        NOT NULL,
    content_hash   TEXT        NOT NULL UNIQUE,
    cue_source     TEXT        NOT NULL,
    canonical_json JSONB       NOT NULL,
    status         TEXT        NOT NULL DEFAULT 'DRAFT'
                     CHECK (status IN ('DRAFT', 'ACTIVE', 'SUPERSEDED')),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    activated_at   TIMESTAMPTZ
);
