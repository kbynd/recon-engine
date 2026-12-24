-- Phase B1 Beta Readiness schema:
--   1. Event timestamp pinning on ledger_events (midnight-UTC safe pending recovery)
--   2. Multi-replica lease claiming on scheduled_actions (FOR UPDATE SKIP LOCKED)
--   3. Per-tenant hashed API keys (tenant_api_keys)
--   4. Immutable operator audit trail (admin_audit_log)

ALTER TABLE ledger_events
    ADD COLUMN IF NOT EXISTS event_timestamp TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_ledger_events_stale_pending
    ON ledger_events (tenant_id, created_at) WHERE status = 'PENDING';

ALTER TABLE scheduled_actions
    ADD COLUMN IF NOT EXISTS claimed_until TIMESTAMPTZ;

CREATE TABLE IF NOT EXISTS tenant_api_keys (
    id          BIGSERIAL   PRIMARY KEY,
    tenant_id   TEXT        NOT NULL,
    key_prefix  TEXT        NOT NULL,
    key_hash    TEXT        NOT NULL UNIQUE,
    label       TEXT        NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at  TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_tenant_api_keys_tenant ON tenant_api_keys (tenant_id) WHERE revoked_at IS NULL;

CREATE TABLE IF NOT EXISTS admin_audit_log (
    id          BIGSERIAL   PRIMARY KEY,
    actor       TEXT        NOT NULL,
    tenant_id   TEXT        NOT NULL DEFAULT '',
    action      TEXT        NOT NULL,
    target      TEXT        NOT NULL DEFAULT '',
    details     JSONB       NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_admin_audit_log_created ON admin_audit_log (id DESC);
