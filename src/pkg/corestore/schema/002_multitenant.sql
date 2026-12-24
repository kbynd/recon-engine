-- Multi-tenant scoping columns, composite keys, and indexes for
-- PostgresStore.ForTenant(tenantID). Idempotent so re-running migrate() is safe.
-- Keeps default tenant_id = 'default' for backward compatibility.

ALTER TABLE tb_account_map            ADD COLUMN IF NOT EXISTS tenant_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE ledger_events             ADD COLUMN IF NOT EXISTS tenant_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE tb_cdc_outbox             ADD COLUMN IF NOT EXISTS tenant_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE scheduled_actions         ADD COLUMN IF NOT EXISTS tenant_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE reconciliation_sessions   ADD COLUMN IF NOT EXISTS tenant_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE reconciliation_exceptions ADD COLUMN IF NOT EXISTS tenant_id TEXT NOT NULL DEFAULT 'default';
ALTER TABLE config_versions           ADD COLUMN IF NOT EXISTS tenant_id TEXT NOT NULL DEFAULT 'default';

-- Upgrade single-column PK/UNIQUE/FK constraints to composite (tenant_id, ...)
-- so two tenants sharing one PostgreSQL database never collide on event_id,
-- session_ref, or identical CUE content_hash.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'ledger_events_pkey'
          AND array_length(conkey, 1) = 1
    ) THEN
        ALTER TABLE tb_cdc_outbox             DROP CONSTRAINT IF EXISTS tb_cdc_outbox_event_id_fkey;
        ALTER TABLE scheduled_actions         DROP CONSTRAINT IF EXISTS scheduled_actions_source_event_id_fkey;
        ALTER TABLE reconciliation_exceptions DROP CONSTRAINT IF EXISTS reconciliation_exceptions_correcting_event_id_fkey;

        ALTER TABLE ledger_events DROP CONSTRAINT ledger_events_pkey;
        ALTER TABLE ledger_events ADD PRIMARY KEY (tenant_id, event_id);

        ALTER TABLE tb_cdc_outbox
            ADD CONSTRAINT tb_cdc_outbox_tenant_event_fkey
            FOREIGN KEY (tenant_id, event_id) REFERENCES ledger_events(tenant_id, event_id);
        ALTER TABLE scheduled_actions
            ADD CONSTRAINT scheduled_actions_tenant_event_fkey
            FOREIGN KEY (tenant_id, source_event_id) REFERENCES ledger_events(tenant_id, event_id);
        ALTER TABLE reconciliation_exceptions
            ADD CONSTRAINT reconciliation_exceptions_tenant_event_fkey
            FOREIGN KEY (tenant_id, correcting_event_id) REFERENCES ledger_events(tenant_id, event_id);
    END IF;

    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'scheduled_actions_source_event_id_key') THEN
        ALTER TABLE scheduled_actions DROP CONSTRAINT scheduled_actions_source_event_id_key;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'scheduled_actions_tenant_source_event_key') THEN
        ALTER TABLE scheduled_actions ADD CONSTRAINT scheduled_actions_tenant_source_event_key UNIQUE (tenant_id, source_event_id);
    END IF;

    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'reconciliation_sessions_session_ref_key') THEN
        ALTER TABLE reconciliation_sessions DROP CONSTRAINT reconciliation_sessions_session_ref_key;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'reconciliation_sessions_tenant_ref_key') THEN
        ALTER TABLE reconciliation_sessions ADD CONSTRAINT reconciliation_sessions_tenant_ref_key UNIQUE (tenant_id, session_ref);
    END IF;

    IF EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'config_versions_content_hash_key') THEN
        ALTER TABLE config_versions DROP CONSTRAINT config_versions_content_hash_key;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'config_versions_tenant_hash_key') THEN
        ALTER TABLE config_versions ADD CONSTRAINT config_versions_tenant_hash_key UNIQUE (tenant_id, content_hash);
    END IF;
END $$;

CREATE INDEX IF NOT EXISTS idx_tb_account_map_tenant  ON tb_account_map (tenant_id);
CREATE INDEX IF NOT EXISTS idx_ledger_events_tenant   ON ledger_events (tenant_id, event_id);
CREATE INDEX IF NOT EXISTS idx_tb_cdc_outbox_tenant   ON tb_cdc_outbox (tenant_id, id) WHERE published = false;
CREATE INDEX IF NOT EXISTS idx_scheduled_tenant       ON scheduled_actions (tenant_id, fire_at) WHERE status = 'PENDING';
CREATE INDEX IF NOT EXISTS idx_recon_sessions_tenant  ON reconciliation_sessions (tenant_id);
CREATE INDEX IF NOT EXISTS idx_config_versions_tenant ON config_versions (tenant_id, spec_name, status);
