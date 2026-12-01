# API & Service Contracts

- **Public REST API**: Versioned under `/api/v1/*` via `api-gateway` and `market-data-api`.
- **WebSockets**: `/ws/v1/market`, `/ws/v1/orders`, `/ws/v1/portfolio`.
- **Internal gRPC Contracts (`shared/proto/`)**:
  - `MarketDataService` ([market_data.proto](../../shared/proto/market/v1/market_data.proto))
  - `OrderService` ([order.proto](../../shared/proto/order/v1/order.proto))
  - `MatchingService` ([matching.proto](../../shared/proto/matching/v1/matching.proto))
  - `LedgerService` ([ledger.proto](../../shared/proto/ledger/v1/ledger.proto))
  - `AnalyticsService` ([analytics.proto](../../shared/proto/analytics/v1/analytics.proto))
