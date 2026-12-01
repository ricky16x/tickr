# ADR-0004: Fixed-Point Integer Minor-Unit Monetary Representation

- **Status:** Accepted
- **Date:** 2026-12-01

## Context

IEEE-754 binary floating-point types introduce rounding errors that violate double-entry ledger invariants (`sum(debits) == sum(credits)`).

## Decision

All authoritative prices, balances, reservations, and ledger entries are represented as signed 64-bit integer minor units (`int64`, scale = 2: paise for `INR`, cents for `USD`), implemented in `pkg/money` and `shared/proto/common/v1/money.proto`. Public JSON payloads serialize monetary values as decimal strings.

## Consequences

- Eliminates floating-point representation drift in accounting and matching.
- Arithmetic operations must guard explicitly against currency mismatches and `int64` overflow.
