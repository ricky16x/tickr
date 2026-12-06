-- Phase 4: Authoritative Double-Entry Financial Ledger Schema (tickr_ledger)

CREATE TABLE IF NOT EXISTS ledger_accounts (
    id                 TEXT PRIMARY KEY,
    trading_account_id TEXT NOT NULL DEFAULT '',
    owner_user_id      TEXT NOT NULL,
    account_type       TEXT NOT NULL CHECK (
        account_type IN ('SYSTEM_CAPITAL', 'SYSTEM_SETTLEMENT', 'USER_AVAILABLE', 'USER_RESERVED')
    ),
    currency           TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    normal_balance     TEXT NOT NULL CHECK (normal_balance IN ('DEBIT', 'CREDIT')),
    balance_minor      BIGINT NOT NULL DEFAULT 0,
    status             TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'FROZEN', 'CLOSED')),
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_user_cash_non_negative CHECK (
        account_type NOT IN ('USER_AVAILABLE', 'USER_RESERVED') OR balance_minor >= 0
    )
);

CREATE INDEX IF NOT EXISTS ix_ledger_accounts_owner_cur
    ON ledger_accounts (owner_user_id, currency);
CREATE INDEX IF NOT EXISTS ix_ledger_accounts_trading_acct
    ON ledger_accounts (trading_account_id, account_type);

-- System accounts for balanced double-entry accounting (including sharded settlement buckets)
INSERT INTO ledger_accounts (id, trading_account_id, owner_user_id, account_type, currency, normal_balance, balance_minor)
VALUES
    ('SYSTEM:INR:CAPITAL',      'SYSTEM', 'SYSTEM', 'SYSTEM_CAPITAL',    'INR', 'DEBIT',  0),
    ('SYSTEM:USD:CAPITAL',      'SYSTEM', 'SYSTEM', 'SYSTEM_CAPITAL',    'USD', 'DEBIT',  0),
    ('SYSTEM:INR:SETTLEMENT',   'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'INR', 'CREDIT', 0),
    ('SYSTEM:USD:SETTLEMENT',   'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'USD', 'CREDIT', 0),
    ('SYSTEM:INR:SETTLEMENT:0', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'INR', 'CREDIT', 0),
    ('SYSTEM:INR:SETTLEMENT:1', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'INR', 'CREDIT', 0),
    ('SYSTEM:INR:SETTLEMENT:2', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'INR', 'CREDIT', 0),
    ('SYSTEM:INR:SETTLEMENT:3', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'INR', 'CREDIT', 0),
    ('SYSTEM:INR:SETTLEMENT:4', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'INR', 'CREDIT', 0),
    ('SYSTEM:INR:SETTLEMENT:5', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'INR', 'CREDIT', 0),
    ('SYSTEM:INR:SETTLEMENT:6', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'INR', 'CREDIT', 0),
    ('SYSTEM:INR:SETTLEMENT:7', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'INR', 'CREDIT', 0),
    ('SYSTEM:USD:SETTLEMENT:0', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'USD', 'CREDIT', 0),
    ('SYSTEM:USD:SETTLEMENT:1', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'USD', 'CREDIT', 0),
    ('SYSTEM:USD:SETTLEMENT:2', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'USD', 'CREDIT', 0),
    ('SYSTEM:USD:SETTLEMENT:3', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'USD', 'CREDIT', 0),
    ('SYSTEM:USD:SETTLEMENT:4', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'USD', 'CREDIT', 0),
    ('SYSTEM:USD:SETTLEMENT:5', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'USD', 'CREDIT', 0),
    ('SYSTEM:USD:SETTLEMENT:6', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'USD', 'CREDIT', 0),
    ('SYSTEM:USD:SETTLEMENT:7', 'SYSTEM', 'SYSTEM', 'SYSTEM_SETTLEMENT', 'USD', 'CREDIT', 0)
ON CONFLICT (id) DO NOTHING;

CREATE TABLE IF NOT EXISTS ledger_transactions (
    id                      TEXT PRIMARY KEY,
    idempotency_key         TEXT NOT NULL UNIQUE,
    transaction_type        TEXT NOT NULL CHECK (
        transaction_type IN ('INITIAL_FUNDING', 'RESERVATION', 'RELEASE', 'EXPIRY', 'SETTLEMENT', 'COMPENSATION')
    ),
    reference_id            TEXT NOT NULL,
    correlation_id          TEXT NOT NULL DEFAULT '',
    actor_id                TEXT NOT NULL,
    currency                TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    status                  TEXT NOT NULL DEFAULT 'POSTED' CHECK (status IN ('POSTED')),
    description             TEXT NOT NULL DEFAULT '',
    reversed_transaction_id TEXT REFERENCES ledger_transactions(id),
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS ix_ledger_transactions_ref
    ON ledger_transactions (reference_id);
CREATE UNIQUE INDEX IF NOT EXISTS ux_ledger_transactions_reversed_tx
    ON ledger_transactions (reversed_transaction_id)
    WHERE reversed_transaction_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS ledger_entries (
    id                TEXT PRIMARY KEY,
    transaction_id    TEXT NOT NULL REFERENCES ledger_transactions(id),
    ledger_account_id TEXT NOT NULL REFERENCES ledger_accounts(id),
    entry_type        TEXT NOT NULL CHECK (entry_type IN ('DEBIT', 'CREDIT')),
    amount_minor      BIGINT NOT NULL CHECK (amount_minor > 0),
    currency          TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS ix_ledger_entries_tx
    ON ledger_entries (transaction_id);
CREATE INDEX IF NOT EXISTS ix_ledger_entries_account
    ON ledger_entries (ledger_account_id, created_at);

-- Immutability triggers: posted ledger transactions and entries must never be altered or deleted.
CREATE OR REPLACE FUNCTION prevent_posted_ledger_mutation()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'posted ledger records are immutable; use a compensating transaction';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_immutable_ledger_entries ON ledger_entries;
CREATE TRIGGER trg_immutable_ledger_entries
    BEFORE UPDATE OR DELETE ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION prevent_posted_ledger_mutation();

DROP TRIGGER IF EXISTS trg_immutable_ledger_transactions ON ledger_transactions;
CREATE TRIGGER trg_immutable_ledger_transactions
    BEFORE UPDATE OR DELETE ON ledger_transactions
    FOR EACH ROW EXECUTE FUNCTION prevent_posted_ledger_mutation();

CREATE TABLE IF NOT EXISTS fund_reservations (
    id                      TEXT PRIMARY KEY,
    idempotency_key         TEXT NOT NULL UNIQUE,
    trading_account_id      TEXT NOT NULL,
    owner_user_id           TEXT NOT NULL,
    reference_id            TEXT NOT NULL,
    currency                TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    original_amount_minor   BIGINT NOT NULL CHECK (original_amount_minor > 0),
    remaining_amount_minor  BIGINT NOT NULL CHECK (remaining_amount_minor >= 0),
    settled_amount_minor    BIGINT NOT NULL DEFAULT 0 CHECK (settled_amount_minor >= 0),
    status                  TEXT NOT NULL CHECK (
        status IN ('ACTIVE', 'PARTIALLY_SETTLED', 'SETTLED', 'RELEASED', 'EXPIRED')
    ),
    expires_at              TIMESTAMPTZ,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_reservation_amounts CHECK (remaining_amount_minor + settled_amount_minor <= original_amount_minor)
);

CREATE INDEX IF NOT EXISTS ix_fund_reservations_account_status
    ON fund_reservations (trading_account_id, status);
CREATE INDEX IF NOT EXISTS ix_fund_reservations_due_expiry
    ON fund_reservations (expires_at ASC)
    WHERE status = 'ACTIVE' AND expires_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS settlement_records (
    id                    TEXT PRIMARY KEY,
    idempotency_key       TEXT NOT NULL UNIQUE,
    reservation_id        TEXT REFERENCES fund_reservations(id),
    ledger_transaction_id TEXT NOT NULL REFERENCES ledger_transactions(id),
    reference_id          TEXT NOT NULL,
    amount_minor          BIGINT NOT NULL CHECK (amount_minor > 0),
    currency              TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    settlement_type       TEXT NOT NULL DEFAULT 'RESERVATION_DEBIT'
        CHECK (settlement_type IN ('RESERVATION_DEBIT', 'PROCEEDS_CREDIT')),
    trading_account_id    TEXT NOT NULL DEFAULT '',
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE settlement_records
    ALTER COLUMN reservation_id DROP NOT NULL;
ALTER TABLE settlement_records
    ADD COLUMN IF NOT EXISTS settlement_type TEXT NOT NULL DEFAULT 'RESERVATION_DEBIT'
        CHECK (settlement_type IN ('RESERVATION_DEBIT', 'PROCEEDS_CREDIT'));
ALTER TABLE settlement_records
    ADD COLUMN IF NOT EXISTS trading_account_id TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS ix_settlement_records_reference
    ON settlement_records (reference_id, settlement_type);

CREATE TABLE IF NOT EXISTS ledger_outbox (
    id              TEXT PRIMARY KEY,
    event_id        TEXT NOT NULL UNIQUE,
    topic           TEXT NOT NULL,
    partition_key   TEXT NOT NULL,
    event_type      TEXT NOT NULL,
    aggregate_id    TEXT NOT NULL,
    payload         JSONB NOT NULL,
    status          TEXT NOT NULL CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED', 'DEAD_LETTER')),
    retry_count     INT NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error      TEXT NOT NULL DEFAULT '',
    locked_by       TEXT NOT NULL DEFAULT '',
    locked_until    TIMESTAMPTZ,
    published_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE ledger_outbox
    ADD COLUMN IF NOT EXISTS locked_by TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS locked_until TIMESTAMPTZ;
ALTER TABLE ledger_outbox DROP CONSTRAINT IF EXISTS ledger_outbox_status_check;
ALTER TABLE ledger_outbox
    ADD CONSTRAINT ledger_outbox_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'FAILED', 'DEAD_LETTER'));

CREATE INDEX IF NOT EXISTS ix_ledger_outbox_pending
    ON ledger_outbox (next_attempt_at ASC)
    WHERE status = 'PENDING';
CREATE INDEX IF NOT EXISTS ix_ledger_outbox_pending_lease
    ON ledger_outbox (partition_key, created_at ASC, id ASC)
    WHERE status IN ('PENDING', 'FAILED');

CREATE TABLE IF NOT EXISTS ledger_audit (
    id                 TEXT PRIMARY KEY,
    transaction_id     TEXT,
    trading_account_id TEXT NOT NULL,
    operation_type     TEXT NOT NULL,
    amount_minor       BIGINT NOT NULL,
    currency           TEXT NOT NULL CHECK (currency IN ('INR', 'USD')),
    correlation_id     TEXT NOT NULL DEFAULT '',
    actor_id           TEXT NOT NULL,
    reference_id       TEXT NOT NULL DEFAULT '',
    status             TEXT NOT NULL,
    details            JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS ix_ledger_audit_account_created
    ON ledger_audit (trading_account_id, created_at DESC);

CREATE TABLE IF NOT EXISTS reconciliation_runs (
    id                   TEXT PRIMARY KEY,
    run_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    status               TEXT NOT NULL CHECK (status IN ('CLEAN', 'DISCREPANCY_FOUND')),
    checked_transactions BIGINT NOT NULL,
    checked_accounts     BIGINT NOT NULL,
    discrepancy_count    BIGINT NOT NULL,
    report               JSONB NOT NULL DEFAULT '{}'::jsonb
);
