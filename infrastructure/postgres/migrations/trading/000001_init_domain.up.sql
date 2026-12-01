-- Phase 1A baseline migration marker for tickr_trading.
-- Domain tables (users, accounts, orders, trades, positions, outbox) belong to Phases 4-6.
CREATE TABLE IF NOT EXISTS schema_migrations_info (
    id INTEGER PRIMARY KEY,
    domain TEXT NOT NULL,
    initialized_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO schema_migrations_info (id, domain)
VALUES (1, 'trading')
ON CONFLICT (id) DO NOTHING;
