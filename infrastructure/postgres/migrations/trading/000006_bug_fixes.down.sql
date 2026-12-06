DROP INDEX IF EXISTS ix_order_release_tasks_pending;
DROP TABLE IF EXISTS order_release_tasks;

ALTER TABLE trade_settlements
    DROP CONSTRAINT IF EXISTS trade_settlements_status_check;

ALTER TABLE trade_settlements
    ADD CONSTRAINT trade_settlements_status_check
    CHECK (status IN ('PENDING', 'SETTLED', 'FAILED'));

DROP INDEX IF EXISTS ix_matching_commands_ordinal;
ALTER TABLE matching_commands
    DROP COLUMN IF EXISTS log_ordinal;
