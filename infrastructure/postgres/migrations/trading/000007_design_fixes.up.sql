-- Design fixes: allow seq=0 commands cleanly with log_ordinal, snapshot ordinal cutoff,
-- outbox lease/DLQ columns, and idempotency attempt tracking.

ALTER TABLE matching_commands
    DROP CONSTRAINT IF EXISTS matching_commands_sequence_number_check;

ALTER TABLE matching_commands
    ADD CONSTRAINT matching_commands_sequence_number_check CHECK (sequence_number >= 0);

ALTER TABLE matching_commands
    DROP CONSTRAINT IF EXISTS matching_commands_instrument_id_sequence_number_key;

CREATE UNIQUE INDEX IF NOT EXISTS ux_matching_commands_inst_seq
    ON matching_commands (instrument_id, sequence_number)
    WHERE sequence_number > 0;

ALTER TABLE order_book_snapshots
    ADD COLUMN IF NOT EXISTS last_log_ordinal BIGINT NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS ix_order_book_snapshots_inst_ord
    ON order_book_snapshots (instrument_id, last_log_ordinal DESC, last_sequence DESC);

ALTER TABLE order_idempotency_keys
    ADD COLUMN IF NOT EXISTS attempt INT NOT NULL DEFAULT 1;

ALTER TABLE order_outbox
    ADD COLUMN IF NOT EXISTS locked_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS locked_until TIMESTAMPTZ;

ALTER TABLE order_outbox
    DROP CONSTRAINT IF EXISTS order_outbox_status_check;

ALTER TABLE order_outbox
    ADD CONSTRAINT order_outbox_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED', 'DEAD_LETTER'));

CREATE INDEX IF NOT EXISTS ix_order_outbox_pending_lease
    ON order_outbox (partition_key, created_at ASC, id ASC)
    WHERE status IN ('PENDING', 'FAILED');

ALTER TABLE matching_outbox
    ADD COLUMN IF NOT EXISTS locked_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS locked_until TIMESTAMPTZ;

ALTER TABLE matching_outbox
    DROP CONSTRAINT IF EXISTS matching_outbox_status_check;

ALTER TABLE matching_outbox
    ADD CONSTRAINT matching_outbox_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED', 'DEAD_LETTER'));

CREATE INDEX IF NOT EXISTS ix_matching_outbox_pending_lease
    ON matching_outbox (partition_key, created_at ASC, id ASC)
    WHERE status IN ('PENDING', 'FAILED');

ALTER TABLE portfolio_outbox
    ADD COLUMN IF NOT EXISTS locked_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS locked_until TIMESTAMPTZ;

ALTER TABLE portfolio_outbox
    DROP CONSTRAINT IF EXISTS portfolio_outbox_status_check;

ALTER TABLE portfolio_outbox
    ADD CONSTRAINT portfolio_outbox_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED', 'DEAD_LETTER'));

CREATE INDEX IF NOT EXISTS ix_portfolio_outbox_pending_lease
    ON portfolio_outbox (partition_key, created_at ASC, id ASC)
    WHERE status IN ('PENDING', 'FAILED');
