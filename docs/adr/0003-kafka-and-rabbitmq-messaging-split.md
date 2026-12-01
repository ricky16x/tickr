# ADR-0003: Kafka and RabbitMQ Messaging Split

- **Status:** Accepted
- **Date:** 2026-12-01

## Context

TICKR requires both high-throughput ordered event streaming (market ticks, order lifecycle, trade executions) and durable background task queues (email/push notifications, PDF/CSV report generation, periodic snapshots, backfills, reconciliation).

## Decision

- Use **Apache Kafka** (KRaft) for immutable, replayable domain event streams (`market.*`, `trading.*`, `system.*`), partitioned by instrument/aggregate ID where ordering is required.
- Use **RabbitMQ** for background task processing (`notifications.*`, `reports.generate`, `portfolio.snapshots`, `analytics.backfill`, `system.reconciliation`) with durable queues, manual acknowledgements, publisher confirms, and dead-letter exchanges (`tickr.dlx`).
- Synchronous order submission uses REST/gRPC rather than Kafka.

## Consequences

- Consumers must be idempotent and expect at-least-once delivery.
- Infrastructure initializes all 15 Kafka topics and 6 RabbitMQ queues (+ DLQs) declaratively on startup.
