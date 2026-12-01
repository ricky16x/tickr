DROP TABLE IF EXISTS ledger_outbox;
DROP INDEX IF EXISTS ix_settlement_records_reference;
ALTER TABLE settlement_records DROP COLUMN IF EXISTS trading_account_id;
ALTER TABLE settlement_records DROP COLUMN IF EXISTS settlement_type;
