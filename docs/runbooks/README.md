# Local Infrastructure Runbook

> Full-stack operation, observability, alerts and incident playbooks: see [operations.md](operations.md).

## Start Infrastructure

```bash
cp .env.example .env   # if not already present
make dev               # starts PostgreSQL, MongoDB, Redis, Kafka, RabbitMQ + init jobs
```

## Verify Health & Connectivity

```bash
make verify-infra
make migrate
./scripts/verify-phase3-phase4.sh
./scripts/verify-phase5-phase6.sh
./scripts/verify-phase7.sh
```

## Stop Infrastructure

```bash
make down              # stops containers while preserving persistent volumes
```

To wipe local volumes and reset databases from scratch:

```bash
docker compose down -v
```
