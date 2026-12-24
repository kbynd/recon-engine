-- Travel Marketplace domain master data (lives OUTSIDE the Core Ledger Engine).
-- Enriches business events (vendors, contracts, rate plans) before submitting
-- them to recon-engine over /v1/events/{flow}.

CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE IF NOT EXISTS vendors (
    vendor_id       TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    vendor_currency TEXT NOT NULL DEFAULT 'INR',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS contracts (
    contract_id    TEXT PRIMARY KEY,
    vendor_id      TEXT NOT NULL REFERENCES vendors(vendor_id),
    effective_from DATE NOT NULL,
    effective_to   DATE,
    status         TEXT NOT NULL DEFAULT 'active'
        CHECK (status IN ('active', 'superseded', 'terminated')),
    superseded_by  TEXT REFERENCES contracts(contract_id),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS rate_plans (
    rate_plan_id         TEXT PRIMARY KEY,
    contract_id          TEXT NOT NULL REFERENCES contracts(contract_id),
    vendor_id            TEXT NOT NULL,
    hotel_code           TEXT NOT NULL,
    room_type_code       TEXT NOT NULL,
    valid_from           DATE NOT NULL,
    valid_to             DATE NOT NULL,
    stay_window_start    DATE NOT NULL,
    stay_window_end      DATE NOT NULL,
    vendor_cost_per_room BIGINT NOT NULL,
    markup_amount        BIGINT NOT NULL,
    tax_rate_bps         INTEGER NOT NULL DEFAULT 1800,
    vendor_currency      TEXT NOT NULL DEFAULT 'INR',
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT rate_plan_valid_range CHECK (valid_from <= valid_to),
    CONSTRAINT rate_plan_stay_range  CHECK (stay_window_start <= stay_window_end),
    EXCLUDE USING gist (
        vendor_id      WITH =,
        hotel_code     WITH =,
        room_type_code WITH =,
        daterange(valid_from, valid_to, '[]') WITH &&
    )
);
