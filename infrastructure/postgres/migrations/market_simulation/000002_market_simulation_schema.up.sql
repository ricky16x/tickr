-- Phase 2: Market Simulation Schema (tickr_market_sim)

CREATE TABLE IF NOT EXISTS markets (
    exchange_id   TEXT PRIMARY KEY,
    name          TEXT NOT NULL,
    currency      TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    timezone      TEXT NOT NULL,
    session_open  TIME NOT NULL,
    session_close TIME NOT NULL,
    status        TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'MAINTENANCE', 'DISABLED')),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS instruments (
    id                    TEXT PRIMARY KEY,
    exchange_id           TEXT NOT NULL REFERENCES markets(exchange_id),
    symbol                TEXT NOT NULL,
    name                  TEXT NOT NULL,
    sector                TEXT NOT NULL,
    currency              TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    tick_size_minor       BIGINT NOT NULL CHECK (tick_size_minor > 0),
    lot_size              BIGINT NOT NULL CHECK (lot_size > 0),
    base_price_minor      BIGINT NOT NULL CHECK (base_price_minor > 0),
    volatility_annual_bps INTEGER NOT NULL CHECK (volatility_annual_bps > 0),
    drift_annual_bps      INTEGER NOT NULL,
    trading_status        TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (trading_status IN ('ACTIVE', 'HALTED', 'SUSPENDED')),
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (exchange_id, symbol)
);

CREATE INDEX IF NOT EXISTS ix_instruments_exchange_status
    ON instruments (exchange_id, trading_status);

CREATE TABLE IF NOT EXISTS market_sessions (
    exchange_id  TEXT PRIMARY KEY REFERENCES markets(exchange_id),
    state        TEXT NOT NULL CHECK (state IN ('PRE_OPEN', 'OPEN', 'HALTED', 'CLOSED')),
    logical_time TIMESTAMPTZ NOT NULL,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS simulation_scenarios (
    scenario_code         TEXT PRIMARY KEY CHECK (
        scenario_code IN ('NORMAL', 'BULL_MARKET', 'BEAR_MARKET', 'HIGH_VOLATILITY', 'MARKET_CRASH', 'RECOVERY_RALLY')
    ),
    name                  TEXT NOT NULL,
    description           TEXT NOT NULL,
    drift_offset_bps      INTEGER NOT NULL,
    volatility_multiplier DOUBLE PRECISION NOT NULL CHECK (volatility_multiplier > 0),
    spread_multiplier     DOUBLE PRECISION NOT NULL CHECK (spread_multiplier > 0),
    liquidity_multiplier  DOUBLE PRECISION NOT NULL CHECK (liquidity_multiplier > 0),
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS simulation_configs (
    id               TEXT PRIMARY KEY,
    status           TEXT NOT NULL CHECK (status IN ('STOPPED', 'RUNNING', 'PAUSED')),
    speed_multiplier DOUBLE PRECISION NOT NULL CHECK (speed_multiplier > 0),
    tick_interval_ms INTEGER NOT NULL CHECK (tick_interval_ms > 0),
    active_scenario  TEXT NOT NULL REFERENCES simulation_scenarios(scenario_code),
    prng_seed        BIGINT NOT NULL,
    tick_sequence    BIGINT NOT NULL DEFAULT 0,
    logical_time     TIMESTAMPTZ NOT NULL,
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Partitioned high-volume historical tick table by logical_time
CREATE TABLE IF NOT EXISTS price_ticks (
    tick_id       TEXT NOT NULL,
    exchange_id   TEXT NOT NULL,
    symbol        TEXT NOT NULL,
    tick_sequence BIGINT NOT NULL,
    logical_time  TIMESTAMPTZ NOT NULL,
    price_minor   BIGINT NOT NULL CHECK (price_minor > 0),
    bid_minor     BIGINT NOT NULL CHECK (bid_minor > 0),
    ask_minor     BIGINT NOT NULL CHECK (ask_minor > 0),
    volume        BIGINT NOT NULL CHECK (volume >= 0),
    scenario_code TEXT NOT NULL,
    recorded_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (exchange_id, symbol, tick_sequence, logical_time)
) PARTITION BY RANGE (logical_time);

CREATE TABLE IF NOT EXISTS price_ticks_2026 PARTITION OF price_ticks
    FOR VALUES FROM ('2026-01-01T00:00:00Z') TO ('2027-01-01T00:00:00Z');

CREATE TABLE IF NOT EXISTS price_ticks_2027 PARTITION OF price_ticks
    FOR VALUES FROM ('2027-01-01T00:00:00Z') TO ('2028-01-01T00:00:00Z');

CREATE TABLE IF NOT EXISTS price_ticks_default PARTITION OF price_ticks DEFAULT;

CREATE INDEX IF NOT EXISTS ix_price_ticks_symbol_time
    ON price_ticks (exchange_id, symbol, logical_time DESC);

CREATE INDEX IF NOT EXISTS ix_price_ticks_symbol_seq
    ON price_ticks (exchange_id, symbol, tick_sequence DESC);

CREATE TABLE IF NOT EXISTS candles (
    exchange_id   TEXT NOT NULL,
    symbol        TEXT NOT NULL,
    interval_code TEXT NOT NULL CHECK (interval_code IN ('1m', '5m', '15m', '30m', '1h', '1d')),
    open_time     TIMESTAMPTZ NOT NULL,
    open_minor    BIGINT NOT NULL CHECK (open_minor > 0),
    high_minor    BIGINT NOT NULL CHECK (high_minor > 0),
    low_minor     BIGINT NOT NULL CHECK (low_minor > 0),
    close_minor   BIGINT NOT NULL CHECK (close_minor > 0),
    volume        BIGINT NOT NULL CHECK (volume >= 0),
    tick_count    INTEGER NOT NULL CHECK (tick_count > 0),
    PRIMARY KEY (exchange_id, symbol, interval_code, open_time)
);

ALTER TABLE candles DROP CONSTRAINT IF EXISTS candles_interval_code_check;
ALTER TABLE candles ADD CONSTRAINT candles_interval_code_check
    CHECK (interval_code IN ('1m', '5m', '15m', '30m', '1h', '1d'));

CREATE INDEX IF NOT EXISTS ix_candles_lookup
    ON candles (exchange_id, symbol, interval_code, open_time DESC);

CREATE TABLE IF NOT EXISTS market_events (
    event_id     TEXT PRIMARY KEY,
    event_type   TEXT NOT NULL,
    exchange_id  TEXT NOT NULL,
    symbol       TEXT NOT NULL DEFAULT '',
    actor_id     TEXT NOT NULL DEFAULT 'system',
    payload      JSONB NOT NULL DEFAULT '{}'::jsonb,
    logical_time TIMESTAMPTZ NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS ix_market_events_exchange_created
    ON market_events (exchange_id, created_at DESC);
