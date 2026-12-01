-- Phase 1A baseline migration marker for tickr_market_sim.
-- Domain tables (markets, instruments, sessions, candles, events) belong to Phase 2.
CREATE TABLE IF NOT EXISTS schema_migrations_info (
    id INTEGER PRIMARY KEY,
    domain TEXT NOT NULL,
    initialized_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO schema_migrations_info (id, domain)
VALUES (1, 'market_simulation')
ON CONFLICT (id) DO NOTHING;
