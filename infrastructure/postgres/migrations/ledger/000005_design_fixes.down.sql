DROP INDEX IF EXISTS ix_ledger_outbox_pending_lease;
ALTER TABLE ledger_outbox
    DROP CONSTRAINT IF EXISTS ledger_outbox_status_check,
    ADD CONSTRAINT ledger_outbox_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED')),
    DROP COLUMN IF EXISTS locked_until,
    DROP COLUMN IF EXISTS locked_by;
