-- Phase 7: Portfolio holdings cost basis/P&L, idempotent trade settlements, snapshots,
-- transactional outbox, consumer deduplication, notifications, reconciliation, and DLQ audit log.

ALTER TABLE positions
    ADD COLUMN IF NOT EXISTS total_cost_minor BIGINT NOT NULL DEFAULT 0 CHECK (total_cost_minor >= 0);

ALTER TABLE positions
    ADD COLUMN IF NOT EXISTS realized_pnl_minor BIGINT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS trade_settlements (
    id                    TEXT PRIMARY KEY,
    trade_id              TEXT NOT NULL,
    side                  TEXT NOT NULL CHECK (side IN ('BUY', 'SELL')),
    order_id              TEXT NOT NULL,
    user_id               TEXT NOT NULL,
    account_id            TEXT NOT NULL REFERENCES trading_accounts(id) ON DELETE CASCADE,
    instrument_id         TEXT NOT NULL,
    exchange_id           TEXT NOT NULL CHECK (exchange_id IN ('NSE-SIM', 'US-SIM')),
    symbol                TEXT NOT NULL,
    currency              TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    reservation_id        TEXT NOT NULL DEFAULT '',
    quantity              BIGINT NOT NULL CHECK (quantity > 0),
    price_minor           BIGINT NOT NULL CHECK (price_minor > 0),
    notional_minor        BIGINT NOT NULL CHECK (notional_minor > 0),
    realized_pnl_minor    BIGINT NOT NULL DEFAULT 0,
    ledger_settlement_id  TEXT NOT NULL DEFAULT '',
    ledger_transaction_id TEXT NOT NULL DEFAULT '',
    status                TEXT NOT NULL CHECK (status IN ('PENDING', 'POSITION_DEBITED', 'SETTLED', 'FAILED')),
    attempts              INT NOT NULL DEFAULT 0,
    last_error            TEXT NOT NULL DEFAULT '',
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    settled_at            TIMESTAMPTZ,
    UNIQUE (trade_id, side)
);

ALTER TABLE trade_settlements DROP CONSTRAINT IF EXISTS trade_settlements_status_check;
ALTER TABLE trade_settlements
    ADD CONSTRAINT trade_settlements_status_check
    CHECK (status IN ('PENDING', 'POSITION_DEBITED', 'SETTLED', 'FAILED'));

CREATE INDEX IF NOT EXISTS ix_trade_settlements_user_settled
    ON trade_settlements (user_id, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_trade_settlements_order
    ON trade_settlements (order_id);

CREATE INDEX IF NOT EXISTS ix_trade_settlements_status
    ON trade_settlements (status, created_at ASC);

CREATE TABLE IF NOT EXISTS processed_events (
    consumer_group TEXT NOT NULL,
    event_id       TEXT NOT NULL,
    topic          TEXT NOT NULL,
    event_type     TEXT NOT NULL,
    aggregate_id   TEXT NOT NULL DEFAULT '',
    processed_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (consumer_group, event_id)
);

CREATE TABLE IF NOT EXISTS portfolio_snapshots (
    id                    TEXT PRIMARY KEY,
    user_id               TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    account_id            TEXT NOT NULL REFERENCES trading_accounts(id) ON DELETE CASCADE,
    currency              TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    cash_available_minor  BIGINT NOT NULL,
    cash_reserved_minor   BIGINT NOT NULL,
    cash_total_minor      BIGINT NOT NULL,
    holdings_market_minor BIGINT NOT NULL,
    total_equity_minor    BIGINT NOT NULL,
    realized_pnl_minor    BIGINT NOT NULL,
    unrealized_pnl_minor  BIGINT NOT NULL,
    positions_snapshot    JSONB NOT NULL DEFAULT '[]'::jsonb,
    captured_at           TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS ix_portfolio_snapshots_user_time
    ON portfolio_snapshots (user_id, currency, captured_at DESC);

CREATE TABLE IF NOT EXISTS portfolio_outbox (
    id              TEXT PRIMARY KEY,
    event_id        TEXT NOT NULL UNIQUE,
    topic           TEXT NOT NULL,
    partition_key   TEXT NOT NULL,
    event_type      TEXT NOT NULL,
    aggregate_id    TEXT NOT NULL,
    payload         JSONB NOT NULL,
    status          TEXT NOT NULL CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED', 'DEAD_LETTER')),
    retry_count     INT NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error      TEXT NOT NULL DEFAULT '',
    locked_by       TEXT NOT NULL DEFAULT '',
    locked_until    TIMESTAMPTZ,
    published_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE portfolio_outbox
    ADD COLUMN IF NOT EXISTS locked_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS locked_until TIMESTAMPTZ;
ALTER TABLE portfolio_outbox
    DROP CONSTRAINT IF EXISTS portfolio_outbox_status_check;
ALTER TABLE portfolio_outbox
    ADD CONSTRAINT portfolio_outbox_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED', 'DEAD_LETTER'));

CREATE INDEX IF NOT EXISTS ix_portfolio_outbox_pending
    ON portfolio_outbox (next_attempt_at ASC)
    WHERE status = 'PENDING';

CREATE INDEX IF NOT EXISTS ix_portfolio_outbox_pending_lease
    ON portfolio_outbox (partition_key, created_at ASC, id ASC)
    WHERE status IN ('PENDING', 'FAILED');

CREATE TABLE IF NOT EXISTS portfolio_reconciliations (
    id                  TEXT PRIMARY KEY,
    run_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    status              TEXT NOT NULL CHECK (status IN ('CLEAN', 'DISCREPANCY_FOUND', 'REPAIRED')),
    checked_trades      BIGINT NOT NULL DEFAULT 0,
    checked_positions   BIGINT NOT NULL DEFAULT 0,
    checked_orders      BIGINT NOT NULL DEFAULT 0,
    discrepancy_count   BIGINT NOT NULL DEFAULT 0,
    repaired_count      BIGINT NOT NULL DEFAULT 0,
    report              JSONB NOT NULL DEFAULT '{}'::jsonb
);

CREATE TABLE IF NOT EXISTS notifications (
    id              TEXT PRIMARY KEY,
    user_id         TEXT NOT NULL,
    event_id        TEXT NOT NULL,
    event_type      TEXT NOT NULL,
    channel         TEXT NOT NULL CHECK (channel IN ('EMAIL', 'PUSH', 'IN_APP')),
    title           TEXT NOT NULL,
    body            TEXT NOT NULL,
    severity        TEXT NOT NULL CHECK (severity IN ('INFO', 'SUCCESS', 'WARNING', 'CRITICAL')),
    payload         JSONB NOT NULL DEFAULT '{}'::jsonb,
    delivery_status TEXT NOT NULL CHECK (delivery_status IN ('QUEUED', 'SENT', 'FAILED', 'DEAD_LETTERED')),
    attempts        INT NOT NULL DEFAULT 0,
    last_error      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    sent_at         TIMESTAMPTZ,
    UNIQUE (user_id, event_id, channel)
);

CREATE INDEX IF NOT EXISTS ix_notifications_user_created
    ON notifications (user_id, created_at DESC);

CREATE TABLE IF NOT EXISTS deadletter_records (
    id              TEXT PRIMARY KEY,
    transport       TEXT NOT NULL CHECK (transport IN ('KAFKA', 'RABBITMQ')),
    source_name     TEXT NOT NULL,
    event_id        TEXT NOT NULL DEFAULT '',
    aggregate_id    TEXT NOT NULL DEFAULT '',
    error_message   TEXT NOT NULL,
    raw_payload     TEXT NOT NULL,
    status          TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'REDRIVEN', 'DISCARDED')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    resolved_at     TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS ix_deadletter_records_status
    ON deadletter_records (status, created_at DESC);
