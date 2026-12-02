# Local Infrastructure Runbook

> Full-stack operation, observability, alerting, and incident recovery playbooks: [operations.md](operations.md).

## Start Infrastructure

```bash
cp .env.example .env   # If not already configured
make dev               # Starts PostgreSQL, MongoDB, Redis, Kafka, and RabbitMQ with topic/queue initialization
```

## Verify Connectivity, Schema & Integration

```bash
make verify-infra
make migrate
make verify-static
make verify-integration
```

For full-stack containerized startup and live verification:

```bash
make app-up
make app-ps
make verify-live
```

## Stop Infrastructure

```bash
make down              # Stops infrastructure containers while preserving persistent volumes
make app-down          # Stops full application + observability Compose stack
```

To wipe local volumes and reinitialize databases from scratch:

```bash
docker compose -f docker-compose.yml -f docker-compose.app.yml down -v
```
