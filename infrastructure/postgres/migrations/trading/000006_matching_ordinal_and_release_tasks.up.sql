-- Bug fixes: monotonic matching command replay ordinal, durable reservation release tasks,
-- and SELL settlement position-debit intermediate state.

ALTER TABLE matching_commands
    ADD COLUMN IF NOT EXISTS log_ordinal BIGSERIAL;

CREATE INDEX IF NOT EXISTS ix_matching_commands_ordinal
    ON matching_commands (instrument_id, log_ordinal ASC);

ALTER TABLE trade_settlements
    DROP CONSTRAINT IF EXISTS trade_settlements_status_check;

ALTER TABLE trade_settlements
    ADD CONSTRAINT trade_settlements_status_check
    CHECK (status IN ('PENDING', 'POSITION_DEBITED', 'SETTLED', 'FAILED'));

CREATE TABLE IF NOT EXISTS order_release_tasks (
    order_id             TEXT PRIMARY KEY,
    user_id              TEXT NOT NULL,
    account_id           TEXT NOT NULL DEFAULT '',
    side                 TEXT NOT NULL CHECK (side IN ('BUY', 'SELL')),
    currency             TEXT NOT NULL DEFAULT '',
    reservation_id       TEXT NOT NULL,
    correlation_id       TEXT NOT NULL DEFAULT '',
    release_amount_minor BIGINT NOT NULL CHECK (release_amount_minor >= 0),
    expire               BOOLEAN NOT NULL DEFAULT FALSE,
    idempotency_key      TEXT NOT NULL,
    status               TEXT NOT NULL CHECK (status IN ('PENDING', 'DONE')) DEFAULT 'PENDING',
    attempts             INT NOT NULL DEFAULT 0,
    last_error           TEXT NOT NULL DEFAULT '',
    next_attempt_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at         TIMESTAMPTZ,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS ix_order_release_tasks_pending
    ON order_release_tasks (next_attempt_at ASC)
    WHERE status = 'PENDING';
