-- Phase 7: Support SELL cash proceeds credit settlements and transactional outbox on tickr_ledger.

ALTER TABLE settlement_records
    ALTER COLUMN reservation_id DROP NOT NULL;

ALTER TABLE settlement_records
    ADD COLUMN IF NOT EXISTS settlement_type TEXT NOT NULL DEFAULT 'RESERVATION_DEBIT'
        CHECK (settlement_type IN ('RESERVATION_DEBIT', 'PROCEEDS_CREDIT'));

ALTER TABLE settlement_records
    ADD COLUMN IF NOT EXISTS trading_account_id TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS ix_settlement_records_reference
    ON settlement_records (reference_id, settlement_type);

CREATE TABLE IF NOT EXISTS ledger_outbox (
    id              TEXT PRIMARY KEY,
    event_id        TEXT NOT NULL UNIQUE,
    topic           TEXT NOT NULL,
    partition_key   TEXT NOT NULL,
    event_type      TEXT NOT NULL,
    aggregate_id    TEXT NOT NULL,
    payload         JSONB NOT NULL,
    status          TEXT NOT NULL CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED')),
    retry_count     INT NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error      TEXT NOT NULL DEFAULT '',
    published_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS ix_ledger_outbox_pending
    ON ledger_outbox (next_attempt_at ASC)
    WHERE status = 'PENDING';
