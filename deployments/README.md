# Deployment Artifacts

Container build specifications, Docker Compose orchestration, Kubernetes manifests, and observability provisioning.

| Path | Contents |
|---|---|
| [`../docker-compose.yml`](../docker-compose.yml) | Stateful infrastructure: PostgreSQL, MongoDB, Redis, Kafka (+topic init), RabbitMQ (+queue init) |
| [`../docker-compose.app.yml`](../docker-compose.app.yml) | Application stack overlay: database migration job, 11 Go services, C++20 analytics service, Next.js workstation, Prometheus, Grafana, Jaeger, `kafka-exporter`, `postgres-exporter` |
| [`docker/`](docker/) | `Dockerfile.go-service` (parameterized multi-stage Go build), `Dockerfile.analytics` (C++20), `Dockerfile.web` (Next.js standalone), `migrate.sh` |
| [`k8s/`](k8s/) | `tickr.yaml` (single-file Kubernetes deployment generated via `generate.py`) and `kind-config.yaml` |
| [`../infrastructure/observability/`](../infrastructure/observability/) | Prometheus scrape configs and alert rules, Grafana datasources/dashboards, `postgres-exporter` custom metric queries |

## Docker Compose

```bash
cp .env.example .env
make app-up
make app-ps
```

- **Published Host Ports**: `3000` (Web UI), `8080` (API Gateway REST & WebSocket), `3001` (Grafana), `9090` (Prometheus), `16686` (Jaeger), alongside infrastructure ports configured in `docker-compose.yml`. Internal service HTTP/gRPC ports remain confined to `tickr-network` (refer to [Security Audit](../docs/security/audit.md)).
- **Required Environment Variables**: `JWT_SECRET`, `ADMIN_API_KEY`, and `ADMIN_JWT_SECRET`.
- **Container Security**: Go and Next.js containers run as non-root `UID 10001` on `alpine` with static binaries; C++20 analytics runs on `debian:bookworm-slim` as non-root `UID 10001`. Next.js `/gw/*` and `/admin-api/*` rewrites are bound at image build time via `TICKR_GATEWAY_URL` and `TICKR_ADMIN_URL`.

## Kubernetes (`kind`)

```bash
make k8s-up          # Builds and loads tickr/*:local images into kind, applies deployments/k8s/tickr.yaml
make k8s-down        # Deletes the local kind cluster
make k8s-generate    # Regenerates deployments/k8s/tickr.yaml from repository sources
```

The Kubernetes manifest provisions a dedicated `tickr` namespace, `ConfigMap`/`Secret` definitions (development defaults), persistent `StatefulSet` deployments for PostgreSQL/MongoDB/Redis/Kafka/RabbitMQ, one-shot setup `Job` resources (`migrate`, `kafka-init`, `rabbitmq-init`), hardened `Deployment` + `Service` definitions (`runAsNonRoot`, `readOnlyRootFilesystem`, dropped capabilities, `RuntimeDefault` seccomp, health probes, resource bounds), `NodePort` exposures (`3000`, `8080`, `3001`, `9090`), and a `NetworkPolicy` isolating internal header-trusting services.

## Manifest & Consistency Validation

Run offline manifest consistency checks with:

```bash
make validate-deployments
```

This validates Kubernetes `Service` selectors and `targetPort` mappings, `ConfigMap`/`Secret` references, pod security context and probe enforcement, Compose-to-Kubernetes port parity, and Prometheus scrape target coverage across all services.
