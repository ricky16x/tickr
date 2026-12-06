-- Phase 6: Matching Engine Durable Commands, Trades, Event Log, Snapshots, and Outbox (tickr_trading)

CREATE TABLE IF NOT EXISTS matching_commands (
    command_id      TEXT PRIMARY KEY,
    instrument_id   TEXT NOT NULL,
    order_id        TEXT NOT NULL,
    command_type    TEXT NOT NULL CHECK (command_type IN ('SUBMIT', 'CANCEL', 'MODIFY', 'EXPIRE', 'PRICE_TICK', 'SYNTHETIC_BOOK')),
    sequence_number BIGINT NOT NULL CHECK (sequence_number >= 0),
    log_ordinal     BIGSERIAL,
    payload         JSONB NOT NULL DEFAULT '{}'::jsonb,
    result_payload  JSONB NOT NULL DEFAULT '{}'::jsonb,
    processed_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE matching_commands
    ADD COLUMN IF NOT EXISTS log_ordinal BIGSERIAL;
ALTER TABLE matching_commands
    DROP CONSTRAINT IF EXISTS matching_commands_sequence_number_check;
ALTER TABLE matching_commands
    ADD CONSTRAINT matching_commands_sequence_number_check CHECK (sequence_number >= 0);
ALTER TABLE matching_commands
    DROP CONSTRAINT IF EXISTS matching_commands_instrument_id_sequence_number_key;

CREATE UNIQUE INDEX IF NOT EXISTS ux_matching_commands_inst_seq
    ON matching_commands (instrument_id, sequence_number)
    WHERE sequence_number > 0;

CREATE INDEX IF NOT EXISTS ix_matching_commands_ordinal
    ON matching_commands (instrument_id, log_ordinal ASC);

CREATE INDEX IF NOT EXISTS ix_matching_commands_order
    ON matching_commands (order_id);

CREATE TABLE IF NOT EXISTS trades (
    trade_id           TEXT PRIMARY KEY,
    instrument_id      TEXT NOT NULL,
    exchange_id        TEXT NOT NULL CHECK (exchange_id IN ('NSE-SIM', 'US-SIM')),
    symbol             TEXT NOT NULL,
    currency           TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    match_sequence     BIGINT NOT NULL CHECK (match_sequence > 0),
    price_minor        BIGINT NOT NULL CHECK (price_minor > 0),
    quantity           BIGINT NOT NULL CHECK (quantity > 0),
    buy_order_id       TEXT NOT NULL,
    sell_order_id      TEXT NOT NULL,
    buyer_user_id      TEXT NOT NULL DEFAULT '',
    seller_user_id     TEXT NOT NULL DEFAULT '',
    buyer_account_id   TEXT NOT NULL DEFAULT '',
    seller_account_id  TEXT NOT NULL DEFAULT '',
    buy_reservation_id TEXT NOT NULL DEFAULT '',
    sell_reservation_id TEXT NOT NULL DEFAULT '',
    aggressor_side     TEXT NOT NULL CHECK (aggressor_side IN ('BUY', 'SELL')),
    counterparty_type  TEXT NOT NULL CHECK (counterparty_type IN ('USER_TO_USER', 'SYNTHETIC')),
    liquidity_role     TEXT NOT NULL CHECK (liquidity_role IN ('USER', 'SYNTHETIC_BID', 'SYNTHETIC_ASK')),
    correlation_id     TEXT NOT NULL DEFAULT '',
    executed_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (instrument_id, match_sequence)
);

CREATE INDEX IF NOT EXISTS ix_trades_instrument_executed
    ON trades (instrument_id, executed_at DESC);

CREATE INDEX IF NOT EXISTS ix_trades_buy_order
    ON trades (buy_order_id);

CREATE INDEX IF NOT EXISTS ix_trades_sell_order
    ON trades (sell_order_id);

CREATE TABLE IF NOT EXISTS matching_events (
    id             TEXT PRIMARY KEY,
    instrument_id  TEXT NOT NULL,
    event_sequence BIGINT NOT NULL CHECK (event_sequence > 0),
    command_id     TEXT NOT NULL,
    order_id       TEXT NOT NULL DEFAULT '',
    event_type     TEXT NOT NULL,
    payload        JSONB NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (instrument_id, event_sequence)
);

CREATE INDEX IF NOT EXISTS ix_matching_events_inst_seq
    ON matching_events (instrument_id, event_sequence ASC);

CREATE TABLE IF NOT EXISTS order_book_snapshots (
    id               TEXT PRIMARY KEY,
    instrument_id    TEXT NOT NULL,
    last_sequence    BIGINT NOT NULL CHECK (last_sequence >= 0),
    last_log_ordinal BIGINT NOT NULL DEFAULT 0,
    snapshot_payload JSONB NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE order_book_snapshots
    ADD COLUMN IF NOT EXISTS last_log_ordinal BIGINT NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS ix_order_book_snapshots_inst_seq
    ON order_book_snapshots (instrument_id, last_sequence DESC);

CREATE INDEX IF NOT EXISTS ix_order_book_snapshots_inst_ord
    ON order_book_snapshots (instrument_id, last_log_ordinal DESC, last_sequence DESC);

CREATE TABLE IF NOT EXISTS matching_outbox (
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

ALTER TABLE matching_outbox
    ADD COLUMN IF NOT EXISTS locked_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS locked_until TIMESTAMPTZ;
ALTER TABLE matching_outbox
    DROP CONSTRAINT IF EXISTS matching_outbox_status_check;
ALTER TABLE matching_outbox
    ADD CONSTRAINT matching_outbox_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED', 'DEAD_LETTER'));

CREATE INDEX IF NOT EXISTS ix_matching_outbox_pending
    ON matching_outbox (next_attempt_at ASC)
    WHERE status = 'PENDING';

CREATE INDEX IF NOT EXISTS ix_matching_outbox_pending_lease
    ON matching_outbox (partition_key, created_at ASC, id ASC)
    WHERE status IN ('PENDING', 'FAILED');
