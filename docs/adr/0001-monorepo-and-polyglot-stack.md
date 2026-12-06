# ADR-0001: Monorepo Structure and Polyglot Stack

- **Status:** Accepted
- **Date:** 2026-12-01

## Context

TICKR spans distributed backend microservices, low-overhead numerical backtesting/analytics, and a rich financial-terminal frontend. Managing service contracts, shared libraries, and local orchestration across separate repositories introduces version drift.

## Decision

Use a single monorepo organized into:
- Go workspace (`go.work`) covering `pkg/` and microservices in `apps/market-simulation/` and `apps/trading-platform/`.
- C++20 CMake project in `apps/analytics-service/` with GoogleTest/CTest and sanitizers.
- Next.js 15 + React 19 + strict TypeScript (`strict: true`) npm workspace in `frontend/trading-dashboard/`.
- Shared Protocol Buffer and event contracts in `shared/`.

## Consequences

- Cross-language gRPC/event contracts live in one repository and evolve atomically.
- Build and test pipelines are unified via the root `Makefile`.
