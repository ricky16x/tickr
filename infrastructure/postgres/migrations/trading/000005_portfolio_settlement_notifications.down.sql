DROP TABLE IF EXISTS deadletter_records;
DROP TABLE IF EXISTS notifications;
DROP TABLE IF EXISTS portfolio_reconciliations;
DROP TABLE IF EXISTS portfolio_outbox;
DROP TABLE IF EXISTS portfolio_snapshots;
DROP TABLE IF EXISTS processed_events;
DROP TABLE IF EXISTS trade_settlements;
ALTER TABLE positions DROP COLUMN IF EXISTS realized_pnl_minor;
ALTER TABLE positions DROP COLUMN IF EXISTS total_cost_minor;
