-- Phase 5: Order Management, Risk, Securities Reservations, and Transactional Outbox Schema (tickr_trading)

CREATE TABLE IF NOT EXISTS orders (
    id                        TEXT PRIMARY KEY,
    user_id                   TEXT NOT NULL REFERENCES users(id),
    account_id                TEXT NOT NULL REFERENCES trading_accounts(id),
    exchange_id               TEXT NOT NULL CHECK (exchange_id IN ('NSE-SIM', 'US-SIM')),
    symbol                    TEXT NOT NULL,
    instrument_id             TEXT NOT NULL,
    side                      TEXT NOT NULL CHECK (side IN ('BUY', 'SELL')),
    order_type                TEXT NOT NULL CHECK (order_type IN ('MARKET', 'LIMIT', 'STOP_MARKET', 'STOP_LIMIT')),
    time_in_force             TEXT NOT NULL DEFAULT 'DAY' CHECK (time_in_force IN ('DAY', 'GTC', 'IOC')),
    currency                  TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    quantity                  BIGINT NOT NULL CHECK (quantity > 0),
    filled_quantity           BIGINT NOT NULL DEFAULT 0 CHECK (filled_quantity >= 0),
    remaining_quantity        BIGINT NOT NULL CHECK (remaining_quantity >= 0),
    limit_price_minor         BIGINT CHECK (limit_price_minor IS NULL OR limit_price_minor > 0),
    stop_price_minor          BIGINT CHECK (stop_price_minor IS NULL OR stop_price_minor > 0),
    avg_fill_price_minor      BIGINT NOT NULL DEFAULT 0 CHECK (avg_fill_price_minor >= 0),
    cumulative_notional_minor BIGINT NOT NULL DEFAULT 0 CHECK (cumulative_notional_minor >= 0),
    status                    TEXT NOT NULL CHECK (
        status IN (
            'PENDING_VALIDATION',
            'ACCEPTED',
            'OPEN',
            'PARTIALLY_FILLED',
            'FILLED',
            'PENDING_CANCEL',
            'CANCELLED',
            'REJECTED',
            'EXPIRED'
        )
    ),
    rejection_reason          TEXT NOT NULL DEFAULT '',
    reservation_id            TEXT NOT NULL DEFAULT '',
    reserved_amount_minor     BIGINT NOT NULL DEFAULT 0 CHECK (reserved_amount_minor >= 0),
    idempotency_key           TEXT NOT NULL,
    correlation_id            TEXT NOT NULL DEFAULT '',
    expires_at                TIMESTAMPTZ,
    created_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_orders_quantity_conservation CHECK (filled_quantity + remaining_quantity = quantity)
);

CREATE INDEX IF NOT EXISTS ix_orders_user_created
    ON orders (user_id, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_orders_account_created
    ON orders (account_id, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_orders_instrument_status
    ON orders (instrument_id, status);

CREATE INDEX IF NOT EXISTS ix_orders_status_created
    ON orders (status, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_orders_open_active
    ON orders (instrument_id, status)
    WHERE status IN ('PENDING_VALIDATION', 'ACCEPTED', 'OPEN', 'PARTIALLY_FILLED', 'PENDING_CANCEL');

CREATE TABLE IF NOT EXISTS order_events (
    id             TEXT PRIMARY KEY,
    order_id       TEXT NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
    event_sequence BIGINT NOT NULL CHECK (event_sequence > 0),
    from_status    TEXT NOT NULL,
    to_status      TEXT NOT NULL,
    reason         TEXT NOT NULL DEFAULT '',
    actor          TEXT NOT NULL DEFAULT 'order-service',
    metadata       JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (order_id, event_sequence)
);

CREATE INDEX IF NOT EXISTS ix_order_events_order_seq
    ON order_events (order_id, event_sequence ASC);

CREATE TABLE IF NOT EXISTS order_idempotency_keys (
    user_id          TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    idempotency_key  TEXT NOT NULL,
    request_hash     TEXT NOT NULL,
    order_id         TEXT REFERENCES orders(id) ON DELETE SET NULL,
    processing_state TEXT NOT NULL CHECK (processing_state IN ('IN_PROGRESS', 'COMPLETED', 'FAILED')),
    attempt          INT NOT NULL DEFAULT 1,
    response_status  INT NOT NULL DEFAULT 0,
    response_payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, idempotency_key)
);

ALTER TABLE order_idempotency_keys
    ADD COLUMN IF NOT EXISTS attempt INT NOT NULL DEFAULT 1;

CREATE INDEX IF NOT EXISTS ix_order_idempotency_created
    ON order_idempotency_keys (created_at DESC);

-- Authoritative holdings & securities reservations used for SELL risk validation and holds.
-- Phase 7 settlement updates total_quantity / avg_cost_minor and consumes settled reservations.
CREATE TABLE IF NOT EXISTS positions (
    account_id        TEXT NOT NULL REFERENCES trading_accounts(id) ON DELETE CASCADE,
    user_id           TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    instrument_id     TEXT NOT NULL,
    exchange_id       TEXT NOT NULL CHECK (exchange_id IN ('NSE-SIM', 'US-SIM')),
    symbol            TEXT NOT NULL,
    currency          TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    total_quantity    BIGINT NOT NULL DEFAULT 0 CHECK (total_quantity >= 0),
    reserved_quantity BIGINT NOT NULL DEFAULT 0 CHECK (reserved_quantity >= 0 AND reserved_quantity <= total_quantity),
    avg_cost_minor    BIGINT NOT NULL DEFAULT 0 CHECK (avg_cost_minor >= 0),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (account_id, instrument_id)
);

CREATE INDEX IF NOT EXISTS ix_positions_user
    ON positions (user_id, instrument_id);

CREATE TABLE IF NOT EXISTS security_reservations (
    id                 TEXT PRIMARY KEY,
    idempotency_key    TEXT NOT NULL UNIQUE,
    account_id         TEXT NOT NULL REFERENCES trading_accounts(id) ON DELETE CASCADE,
    user_id            TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    instrument_id      TEXT NOT NULL,
    reference_id       TEXT NOT NULL,
    original_quantity  BIGINT NOT NULL CHECK (original_quantity > 0),
    remaining_quantity BIGINT NOT NULL CHECK (remaining_quantity >= 0),
    settled_quantity   BIGINT NOT NULL DEFAULT 0 CHECK (settled_quantity >= 0),
    status             TEXT NOT NULL CHECK (status IN ('ACTIVE', 'PARTIALLY_SETTLED', 'SETTLED', 'RELEASED', 'EXPIRED')),
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_sec_res_qty CHECK (remaining_quantity + settled_quantity <= original_quantity)
);

CREATE INDEX IF NOT EXISTS ix_security_reservations_account_inst
    ON security_reservations (account_id, instrument_id, status);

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

CREATE TABLE IF NOT EXISTS order_outbox (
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

ALTER TABLE order_outbox
    ADD COLUMN IF NOT EXISTS locked_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS locked_until TIMESTAMPTZ;
ALTER TABLE order_outbox DROP CONSTRAINT IF EXISTS order_outbox_status_check;
ALTER TABLE order_outbox
    ADD CONSTRAINT order_outbox_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED', 'DEAD_LETTER'));

CREATE INDEX IF NOT EXISTS ix_order_outbox_pending
    ON order_outbox (next_attempt_at ASC)
    WHERE status = 'PENDING';

CREATE INDEX IF NOT EXISTS ix_order_outbox_pending_lease
    ON order_outbox (partition_key, created_at ASC, id ASC)
    WHERE status IN ('PENDING', 'FAILED');
