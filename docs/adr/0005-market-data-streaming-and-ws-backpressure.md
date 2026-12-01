# ADR-0005: Market Data Streaming, Aggregation, and WebSocket Backpressure

- **Status:** Accepted
- **Date:** 2026-12-01

## Context

Phase 3 connects `market-engine` (the single source of synthetic market simulation events) to downstream APIs and interactive clients without duplicating simulation logic or letting slow WebSocket clients stall live quote distribution.

## Decision

1. **Single Authoritative Producer**: `market-engine` remains the sole generator of simulated ticks, synthetic quotes, order books, candles, scenario changes, and session transitions on Kafka (`market.*` topics).
2. **Aggregation & Distribution (`market-data-api`)**: `market-data-api` runs a Kafka consumer group (`market-data-api-v1`) using manual offset commits after processing, validates `Envelope` versions, updates thread-safe sequence-checked aggregators (`QuoteAggregator`, `CandleAggregator` supporting `1m`/`5m`/`15m`/`30m`/`1h`/`1d` in exchange timezones, and `OrderBookManager`), writes versioned TTL-bounded keys into Redis, fans out live events to internal gRPC `StreamQuotes` subscribers, and routes malformed/repeatedly failing payloads to `system.deadletter.events`.
3. **Graceful Cache Degradation**: When Redis is unavailable, `market-data-api` falls back seamlessly to PostgreSQL (`tickr_market_sim`) for reads and continues live gRPC streaming without crashing.
4. **WebSocket Backpressure Isolation (`api-gateway`)**: `api-gateway` relays `MarketDataService/StreamQuotes` into an in-memory `ws.Hub` serving `/ws/v1/market`. Each connection owns a bounded outbound queue (`64` messages), heartbeats (`Ping`/`Pong`), and subscription filters; saturated slow clients have excess messages dropped or are disconnected cleanly without blocking fast subscribers or upstream Kafka consumption.

## Consequences

- Downstream consumers observe consistent, monotonically ordered market updates per instrument.
- Transient Redis restarts cause higher read latency but zero market data outage.
- Reconnecting clients automatically recover current quotes and order books via REST snapshot endpoints before resuming `/ws/v1/market`.
