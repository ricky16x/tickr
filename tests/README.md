# Platform Test Suites

Cross-service and system-level test suites:

- `integration/`: End-to-end service and database integration tests.
- `contract/`: REST, gRPC, and event-schema contract tests.
- `e2e/`: Frontend and full-platform end-to-end tests.
- `load/`: Dependency-free Node load + integrity test (`loadtest.mjs`) used by `scripts/verify-phase10.sh`; reports land in `tests/load/results/` (git-ignored).
