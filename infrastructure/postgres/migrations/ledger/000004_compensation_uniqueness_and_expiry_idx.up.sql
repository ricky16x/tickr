-- Bug fixes: prevent duplicate compensation transactions per original transaction
-- and index active expiring fund reservations for background expiry sweep.

CREATE UNIQUE INDEX IF NOT EXISTS ux_ledger_transactions_reversed_tx
    ON ledger_transactions (reversed_transaction_id)
    WHERE reversed_transaction_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS ix_fund_reservations_due_expiry
    ON fund_reservations (expires_at ASC)
    WHERE status = 'ACTIVE' AND expires_at IS NOT NULL;
