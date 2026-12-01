# Architecture Diagrams

All diagrams are [Mermaid](https://mermaid.js.org/) and render on GitHub. They describe the system as implemented in the
repository (ports and topic names are taken from the code and `docker-compose*.yml`).

## 1. System context & containers

```mermaid
flowchart LR
  user([Trader / browser])
  admin([Operator])

  subgraph edge[Edge]
    web["web (Next.js)<br/>:3000"]
    gw["api-gateway<br/>:8080 REST + WS"]
  end

  subgraph market[Market simulation]
    inst["instrument-service<br/>:8081 / :9081"]
    eng["market-engine<br/>:8082 / :9082"]
    mdapi["market-data-api<br/>:8083 / :9083"]
    madmin["market-admin-service<br/>:8084"]
  end

  subgraph trading[Trading platform]
    usr["user-service<br/>:8085 / :9085"]
    led["ledger-service<br/>:8086 / :9086"]
    ord["order-service<br/>:8087 / :9087"]
    mat["matching-engine<br/>:8088 / :9088"]
    pf["portfolio-service<br/>:8089 / :9089"]
    ntf["notification-service<br/>:8090"]
  end

  ana["analytics-service (C++20)<br/>:8091"]

  subgraph data[State & messaging]
    pg[("PostgreSQL<br/>tickr_market_sim / tickr_trading / tickr_ledger")]
    mongo[("MongoDB<br/>tickr_analytics")]
    redis[("Redis<br/>cache only")]
    kafka{{"Kafka"}}
    rmq{{"RabbitMQ"}}
  end

  subgraph obs[Observability]
    prom["Prometheus"] --> graf["Grafana"]
    jaeger["Jaeger (OTLP)"]
  end

  user --> web
  user -- "REST / WebSocket" --> gw
  web -- "same-origin proxy /gw/*" --> gw
  admin --> web
  web -- "server-side proxy /admin-api/*<br/>(X-Admin-API-Key)" --> madmin

  gw --> usr & ord & pf & ntf & ana & mdapi
  gw -- gRPC --> led & mat & mdapi
  ord -- gRPC --> led & mat & mdapi
  pf -- gRPC --> led & mdapi
  usr -- gRPC --> led
  madmin -- gRPC --> eng & inst
  mdapi -- gRPC --> inst
  ana -- "HTTP (read-only)" --> mdapi

  eng -- "market.*" --> kafka
  kafka -- "market.*" --> mdapi
  kafka -- "market.*" --> mat
  ord -- "order_outbox" --> kafka
  mat -- "matching_outbox" --> kafka
  pf -- "portfolio_outbox" --> kafka
  led -- "ledger_outbox" --> kafka
  kafka -- "trading.*" --> gw & pf & ntf
  pf & ntf --> rmq

  usr & ord & mat & pf & ntf --> pg
  led --> pg
  inst & eng & mdapi --> pg
  eng & mdapi & pf --> redis
  ana --> mongo

  prom -. scrapes /metrics .-> gw & ord & mat & pf & led & ana
  gw & ord & mat & pf -. OTLP .-> jaeger
```

## 2. Order lifecycle (happy path, BUY LIMIT that fills)

```mermaid
sequenceDiagram
  autonumber
  participant B as Browser
  participant G as api-gateway
  participant O as order-service
  participant L as ledger-service
  participant M as matching-engine
  participant K as Kafka
  participant P as portfolio-service
  participant N as notification-service

  B->>G: POST /api/v1/orders (Bearer JWT, Idempotency-Key)
  G->>G: verify JWT, strip client identity headers, set X-Verified-User-ID
  G->>O: proxy
  O->>O: validate + pre-trade risk + idempotency (order_idempotency_keys)
  O->>L: ReserveFunds (double-entry, FOR UPDATE ordering)
  O->>M: EnqueueCommand(SUBMIT)
  O-->>B: 201 order {status: OPEN}
  M->>M: per-instrument actor: price-time match, durable command + trade log
  M->>K: matching_outbox -> trading.trades.executed
  K->>P: trade event (dedup via processed_events)
  P->>L: SettleTrade / CreditTradeProceeds (idempotent)
  P->>P: update position, avg cost, realized P&L (trade_settlements: PENDING -> SETTLED)
  P->>K: portfolio_outbox -> trading.positions.updated
  K->>G: trading.* events
  G-->>B: WS /ws/v1/orders + /ws/v1/portfolio (user-isolated)
  K->>N: execution event
  N->>N: RabbitMQ notifications.push / .email (retry -> DLQ)
```

## 3. Failure & recovery paths

```mermaid
flowchart TB
  subgraph matching[matching-engine crash]
    c1[SIGKILL] --> c2[container restart] --> c3[load latest order_book_snapshot] --> c4[replay matching_commands after snapshot] --> c5[book identical to pre-crash]
  end
  subgraph settle[settlement failure]
    s1[ledger unavailable] --> s2[trade_settlements stays PENDING / attempts++] --> s3[retry on startup + POST /portfolio/reconcile] --> s4[SETTLED, drift = 0]
  end
  subgraph dup[duplicate / out-of-order delivery]
    d1[Kafka redelivery] --> d2[processed_events dedup key] --> d3[no double settlement]
    d4[SELL fill before BUY fill] --> d5[ApplySellFill rejects: position untouched] --> d6[left PENDING, retried after BUY settles]
  end
  subgraph dlq[poison message]
    q1[consumer fails N times] --> q2[RabbitMQ DLX -> &lt;queue&gt;.dlq / Kafka -> system.deadletter.events] --> q3[deadletter_records PENDING + alert] --> q4[dlqredrive after fix] --> q5[REDRIVEN]
  end
```

## 4. Deployment topologies

```mermaid
flowchart LR
  subgraph compose[Docker Compose: docker-compose.yml + docker-compose.app.yml]
    direction TB
    cweb[web :3000] --- cgw[api-gateway :8080]
    cgw --- csvc[10 internal services — not published]
    csvc --- cinfra[(postgres · mongodb · redis · kafka · rabbitmq)]
    cprom[prometheus :9090] --- cgraf[grafana :3001]
    cjaeger[jaeger :16686]
  end
  subgraph k8s[kind: deployments/k8s/tickr.yaml — namespace tickr]
    direction TB
    kweb[web NodePort 30000] --- kgw[api-gateway NodePort 30080]
    kgw --- ksvc[Deployments + ClusterIP Services]
    ksvc --- kinfra[(StatefulSets: postgres · mongodb · redis · kafka · rabbitmq)]
    knp[NetworkPolicy: only gateway/monitoring/web reach header-trusting services]
    kjobs[Jobs: migrate · kafka-init · rabbitmq-init]
  end
```
