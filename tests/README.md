# Platform Test Suites

Cross-service, contract, and load-verification test suites:

- `integration/`: Cross-service and database integration suites.
- `contract/`: REST, gRPC, and event-schema validation tests.
- `e2e/`: Full-platform end-to-end verification workflows.
- `load/`: Dependency-free Node.js load and financial invariant suite (`loadtest.mjs`), executed via `make load-test` and `make verify-live`. Reports are written to `tests/load/results/` (gitignored).
