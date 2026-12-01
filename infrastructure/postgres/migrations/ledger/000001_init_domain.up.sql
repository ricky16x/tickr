-- Phase 1A baseline migration marker for tickr_ledger.
-- Domain tables (ledger_accounts, ledger_transactions, ledger_entries, reservations, settlements) belong to Phase 4.
CREATE TABLE IF NOT EXISTS schema_migrations_info (
    id INTEGER PRIMARY KEY,
    domain TEXT NOT NULL,
    initialized_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO schema_migrations_info (id, domain)
VALUES (1, 'ledger')
ON CONFLICT (id) DO NOTHING;
