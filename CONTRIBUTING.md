# Contributing to TICKR

Thank you for contributing to TICKR. Because TICKR spans distributed Go services, a C++20 analytics engine, and a Next.js financial terminal, clear communication and focused changes matter as much as the code itself.

## Pull Request Guidelines

### Keep PRs Reasonable and Focused
- **One logical change per PR.** Split large features, infrastructure changes, and refactors into small, reviewable PRs that leave the repository building and passing tests at every step.
- **Avoid unrelated drive-by edits.** Keep formatting or cleanup changes separate from behavioral fixes or new features.
- **Stay within scope.** Do not mix speculative future-phase scaffolding into unrelated bug fixes or feature PRs.

### State the Problem Clearly
Every pull request should make it immediately obvious to a reviewer *why* the change exists before showing *how* it works:
1. **Problem Statement:** Describe the exact bug, gap, race condition, or requirement being addressed, along with steps to reproduce or observed failure behavior when fixing an issue.
2. **Approach & Trade-offs:** Summarize the chosen design, alternatives considered, and any assumptions or edge cases.
3. **Scope & Impact:** Call out affected services, database migrations, Protobuf/event contracts, or configuration changes.
4. **Verification:** Paste the exact commands run and actual results observed (never claim checks passed without running them).

## Engineering Standards

1. **Product Boundaries:** TICKR is strictly a local-first paper trading and synthetic market simulation platform—never integrate real exchanges, brokerage APIs, or external live market feeds.
2. **Database Ownership:**
   - **PostgreSQL** owns all authoritative transactional, order, trade, position, and double-entry ledger state.
   - **MongoDB** owns flexible analytical documents (`backtest_runs`, `strategy_definitions`, `simulation_scenarios`, `analytics_reports`, `strategy_comparisons`) only.
   - **Redis** is strictly a non-authoritative cache and coordination layer.
3. **Financial Precision:** Always represent authoritative monetary values using integer minor units (`pkg/money`) or fixed-point decimal strings at API boundaries—never use floating-point arithmetic for financial balances or accounting.
4. **Migrations & Contracts:** Every schema change requires a reversible migration under `infrastructure/postgres/migrations/`, and cross-service contract changes belong in `shared/proto/` or `shared/events/`.
5. **Architecture Decision Records:** Document significant architectural choices and trade-offs under [docs/adr/](docs/adr/0000-template.md).

## Before Opening a PR

Run the workspace build, test, and lint checks and include the results in your PR description:

```bash
make build
make test
make lint
```

If your changes affect Docker Compose, databases, or message brokers, also verify:

```bash
make verify-infra
make migrate
```
