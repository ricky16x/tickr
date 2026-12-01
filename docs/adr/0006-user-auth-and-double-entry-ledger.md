# ADR-0006: User Authentication, RBAC, and Double-Entry Ledger Architecture

- **Status:** Accepted
- **Date:** 2026-12-01

## Context

Phase 4 introduces user identities, sessions, RBAC roles, simulated trading accounts (`INR` and `USD`), and an authoritative double-entry financial ledger (`ledger-service`) that future order execution and settlement phases depend upon.

## Decision

1. **Authoritative Isolation (`tickr_trading` vs `tickr_ledger`)**:
   - `user-service` exclusively owns `users`, `roles` (`USER`, `ADMIN`), `user_roles`, `refresh_tokens`, `user_preferences`, and `trading_accounts` in `tickr_trading`.
   - `ledger-service` exclusively owns `ledger_accounts` (`SYSTEM_CAPITAL`, `SYSTEM_SETTLEMENT`, `SYSTEM_FEE`, `USER_AVAILABLE`, `USER_RESERVED`), `ledger_transactions`, immutable `ledger_entries` (guarded by PostgreSQL triggers rejecting `UPDATE`/`DELETE`), `fund_reservations`, `settlement_records`, `ledger_audit`, and `reconciliation_runs` in `tickr_ledger`.
2. **Authentication & Security Controls**:
   - Passwords are hashed using memory-hard **Argon2id** (`golang.org/x/crypto/argon2`) stored as salted PHC strings, with dummy-hash verification on missing accounts for constant-time anti-enumeration.
   - Short-lived **HS256** access JWTs (`pkg/auth.TokenManager`) are paired with 256-bit opaque refresh tokens stored strictly as **SHA-256 digests** in PostgreSQL, with atomic rotation and reuse-triggered session family revocation.
   - Public registration always forces the `USER` role; privilege claims from request payloads or client headers (`X-User-ID`, `X-User-Roles`) are rejected or stripped at `api-gateway`.
   - `api-gateway` derives account ownership (`OwnerUserId`) strictly from the verified JWT subject (`sub`) on `/api/v1/account/balance` and `/api/v1/users/me`.
3. **Fixed-Point Double-Entry Accounting & Concurrency**:
   - All financial amounts use `int64` minor units (`pkg/money`, scale=2) and decimal strings in REST JSON responses (`"100000.00"`).
   - Multi-account row locks are acquired in sorted deterministic `ledger_account_id` order (`SELECT ... FOR UPDATE`) to eliminate deadlocks under concurrent reservations.
   - Partial settlement, release, expiry, idempotency keys, compensating reversals (`USER_RESERVED` settlements refund cleanly to `USER_AVAILABLE`), and full ledger reconciliation (`Reconcile`) enforce strict double-entry conservation (`SUM(DEBIT) == SUM(CREDIT)` and `USER_RESERVED == SUM(active remaining_amount_minor)`).

## Consequences

- No money is ever created or destroyed outside explicit balanced transactions against `SYSTEM_*` accounts, and historical entries remain append-only.
- Concurrency races under overspending pressure are prevented at the PostgreSQL lock boundary without requiring application-wide mutexes.
