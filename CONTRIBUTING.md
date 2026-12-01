# Contributing to TICKR

## Engineering Standards

1. **Incremental Development**: Implement only the authorized development phase.
2. **Database Ownership**:
   - PostgreSQL owns all authoritative transactional, order, trade, position, and ledger state.
   - MongoDB owns flexible analytical documents only.
   - Redis is non-authoritative cache/coordination only.
3. **Financial Precision**: Always use integer minor units (`pkg/money`) for monetary math; never use floats for accounting.
4. **Verification Before Reporting**: Run `make test`, `make lint`, and `make build` before marking any change complete.
5. **Architecture Decision Records**: Document significant architectural choices under `docs/adr/`.
