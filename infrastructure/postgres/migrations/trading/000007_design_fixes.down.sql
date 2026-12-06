DROP INDEX IF EXISTS ix_portfolio_outbox_pending_lease;
ALTER TABLE portfolio_outbox
    DROP CONSTRAINT IF EXISTS portfolio_outbox_status_check,
    ADD CONSTRAINT portfolio_outbox_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED')),
    DROP COLUMN IF EXISTS locked_until,
    DROP COLUMN IF EXISTS locked_by;

DROP INDEX IF EXISTS ix_matching_outbox_pending_lease;
ALTER TABLE matching_outbox
    DROP CONSTRAINT IF EXISTS matching_outbox_status_check,
    ADD CONSTRAINT matching_outbox_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED')),
    DROP COLUMN IF EXISTS locked_until,
    DROP COLUMN IF EXISTS locked_by;

DROP INDEX IF EXISTS ix_order_outbox_pending_lease;
ALTER TABLE order_outbox
    DROP CONSTRAINT IF EXISTS order_outbox_status_check,
    ADD CONSTRAINT order_outbox_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED')),
    DROP COLUMN IF EXISTS locked_until,
    DROP COLUMN IF EXISTS locked_by;

ALTER TABLE order_idempotency_keys
    DROP COLUMN IF EXISTS attempt;

DROP INDEX IF EXISTS ix_order_book_snapshots_inst_ord;
ALTER TABLE order_book_snapshots
    DROP COLUMN IF EXISTS last_log_ordinal;

DROP INDEX IF EXISTS ux_matching_commands_inst_seq;
ALTER TABLE matching_commands
    DROP CONSTRAINT IF EXISTS matching_commands_sequence_number_check,
    ADD CONSTRAINT matching_commands_sequence_number_check CHECK (sequence_number > 0),
    ADD CONSTRAINT matching_commands_instrument_id_sequence_number_key UNIQUE (instrument_id, sequence_number);
