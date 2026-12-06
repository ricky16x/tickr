#!/usr/bin/env python3
"""Generate deployments/k8s/tickr.yaml (single-file local Kubernetes deployment).

Run from the repository root:  python3 deployments/k8s/generate.py
The output is committed so `kubectl apply -f deployments/k8s/tickr.yaml` needs no tooling.
Everything that must stay in sync with the repo (SQL migrations, init scripts, Prometheus config,
dashboards) is inlined from its source of truth, so re-run this after changing any of them.
"""
import json, pathlib, yaml

ROOT = pathlib.Path(__file__).resolve().parents[2]
NS = "tickr"
LABEL = {"app.kubernetes.io/part-of": "tickr"}


class Lit(str):
    pass


yaml.add_representer(Lit, lambda d, s: d.represent_scalar("tag:yaml.org,2002:str", str(s), style="|"))
yaml.SafeDumper.add_representer(Lit, lambda d, s: d.represent_scalar("tag:yaml.org,2002:str", str(s), style="|"))

docs = []


def add(d):
    docs.append(d)


def meta(name, role=None, extra=None):
    labels = {"app.kubernetes.io/name": name, **LABEL}
    if role:
        labels["tickr.io/role"] = role
    labels.update(extra or {})
    return {"name": name, "namespace": NS, "labels": labels}


def read(rel):
    return Lit((ROOT / rel).read_text())


# ------------------------------------------------------------------ namespace, config, secrets
add({"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": NS, "labels": LABEL}})

add({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("tickr-config"), "data": {
    "TICKR_ENV": "development", "TICKR_LOG_LEVEL": "info", "TICKR_SHUTDOWN_TIMEOUT": "10s",
    "KAFKA_BROKERS": "kafka:9092", "REDIS_ADDR": "redis:6379",
    "OTEL_ENABLED": "true", "OTEL_EXPORTER_OTLP_ENDPOINT": "jaeger:4318",
}})
# Development credentials only. Replace (or use sealed/external secrets) for anything beyond a local cluster.
add({"apiVersion": "v1", "kind": "Secret", "metadata": meta("tickr-secrets"), "type": "Opaque", "stringData": {
    "POSTGRES_USER": "tickr", "POSTGRES_PASSWORD": "tickr_dev_password",
    "MONGO_USER": "tickr", "MONGO_PASSWORD": "tickr_dev_password",
    "RABBITMQ_USER": "tickr", "RABBITMQ_PASS": "tickr_dev_password",
    "JWT_SECRET": "tickr-dev-jwt-secret-change-in-production-2026",
    "ADMIN_API_KEY": "tickr_local_admin_key", "ADMIN_JWT_SECRET": "tickr_local_admin_jwt_secret",
    "RABBITMQ_URL": "amqp://tickr:tickr_dev_password@rabbitmq:5672/",
    "MARKET_DSN": "postgres://tickr:tickr_dev_password@postgres:5432/tickr_market_sim?sslmode=disable",
    "TRADING_DSN": "postgres://tickr:tickr_dev_password@postgres:5432/tickr_trading?sslmode=disable",
    "LEDGER_DSN": "postgres://tickr:tickr_dev_password@postgres:5432/tickr_ledger?sslmode=disable",
    "MONGO_URI": "mongodb://tickr:tickr_dev_password@mongodb:27017/?authSource=admin",
    "GRAFANA_ADMIN_PASSWORD": "tickr_dev_password",
}})


def secret_env(name, key=None):
    return {"name": name, "valueFrom": {"secretKeyRef": {"name": "tickr-secrets", "key": key or name}}}


def sc(read_only=True):
    return {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": read_only, "runAsNonRoot": True,
            "capabilities": {"drop": ["ALL"]}, "seccompProfile": {"type": "RuntimeDefault"}}


def svc(name, ports, selector=None, type_="ClusterIP", node_ports=None):
    ps = []
    for pname, port in ports:
        p = {"name": pname, "port": port, "targetPort": port}
        if node_ports and pname in node_ports:
            p["nodePort"] = node_ports[pname]
        ps.append(p)
    return {"apiVersion": "v1", "kind": "Service", "metadata": meta(name),
            "spec": {"type": type_, "selector": selector or {"app.kubernetes.io/name": name}, "ports": ps}}


def probe_http(path, port, **kw):
    return {"httpGet": {"path": path, "port": port}, **kw}


# ------------------------------------------------------------------ stateful infrastructure
def statefulset(name, image, ports, env=None, volume_mounts=None, volumes=None, storage="1Gi", data_path=None,
                command=None, args=None, readiness=None, extra_pvc_mounts=None, resources=None):
    c = {"name": name, "image": image, "ports": [{"name": n, "containerPort": p} for n, p in ports]}
    if env: c["env"] = env
    if command: c["command"] = command
    if args: c["args"] = args
    mounts = list(volume_mounts or [])
    if data_path: mounts.append({"name": "data", "mountPath": data_path})
    if mounts: c["volumeMounts"] = mounts
    if readiness: c["readinessProbe"] = readiness
    c["resources"] = resources or {"requests": {"cpu": "100m", "memory": "256Mi"}, "limits": {"memory": "1Gi"}}
    spec = {"replicas": 1, "serviceName": name, "selector": {"matchLabels": {"app.kubernetes.io/name": name}},
            "template": {"metadata": {"labels": {"app.kubernetes.io/name": name, **LABEL, "tickr.io/role": "infra"}},
                         "spec": {"containers": [c]}}}
    if volumes: spec["template"]["spec"]["volumes"] = volumes
    if data_path:
        spec["volumeClaimTemplates"] = [{"metadata": {"name": "data"}, "spec": {
            "accessModes": ["ReadWriteOnce"], "resources": {"requests": {"storage": storage}}}}]
    return {"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": meta(name, "infra"), "spec": spec}


add({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("postgres-init"),
     "data": {"01-init-databases.sql": read("infrastructure/postgres/init/01-init-databases.sql")}})
add(statefulset("postgres", "postgres:16-bookworm", [("pg", 5432)],
    env=[secret_env("POSTGRES_USER"), secret_env("POSTGRES_PASSWORD"), {"name": "POSTGRES_DB", "value": "tickr"},
         {"name": "PGDATA", "value": "/var/lib/postgresql/data/pgdata"}],
    volume_mounts=[{"name": "init", "mountPath": "/docker-entrypoint-initdb.d"}],
    volumes=[{"name": "init", "configMap": {"name": "postgres-init"}}], data_path="/var/lib/postgresql/data", storage="5Gi",
    readiness={"exec": {"command": ["sh", "-c", "pg_isready -U $POSTGRES_USER -d tickr"]}, "periodSeconds": 5, "initialDelaySeconds": 5}))
add(svc("postgres", [("pg", 5432)]))

add({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("mongodb-init"),
     "data": {"01-init-collections.js": read("infrastructure/mongodb/init/01-init-collections.js")}})
add(statefulset("mongodb", "mongo:7", [("mongo", 27017)],
    env=[{"name": "MONGO_INITDB_ROOT_USERNAME", "valueFrom": {"secretKeyRef": {"name": "tickr-secrets", "key": "MONGO_USER"}}},
         {"name": "MONGO_INITDB_ROOT_PASSWORD", "valueFrom": {"secretKeyRef": {"name": "tickr-secrets", "key": "MONGO_PASSWORD"}}},
         {"name": "MONGO_DATABASE", "value": "tickr_analytics"}],
    volume_mounts=[{"name": "init", "mountPath": "/docker-entrypoint-initdb.d"}],
    volumes=[{"name": "init", "configMap": {"name": "mongodb-init"}}], data_path="/data/db", storage="2Gi",
    readiness={"tcpSocket": {"port": 27017}, "periodSeconds": 5, "initialDelaySeconds": 10}))
add(svc("mongodb", [("mongo", 27017)]))

add({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("redis-conf"), "data": {"redis.conf": read("infrastructure/redis/redis.conf")}})
add(statefulset("redis", "redis:7.4-bookworm", [("redis", 6379)], command=["redis-server", "/usr/local/etc/redis/redis.conf"],
    volume_mounts=[{"name": "conf", "mountPath": "/usr/local/etc/redis"}], volumes=[{"name": "conf", "configMap": {"name": "redis-conf"}}],
    data_path="/data", storage="1Gi", readiness={"exec": {"command": ["redis-cli", "ping"]}, "periodSeconds": 5},
    resources={"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"memory": "256Mi"}}))
add(svc("redis", [("redis", 6379)]))

add(statefulset("kafka", "apache/kafka:3.9.0", [("client", 9092), ("controller", 9093)],
    env=[{"name": "KAFKA_NODE_ID", "value": "1"}, {"name": "KAFKA_PROCESS_ROLES", "value": "broker,controller"},
         {"name": "KAFKA_LISTENERS", "value": "PLAINTEXT://:9092,CONTROLLER://:9093"},
         {"name": "KAFKA_ADVERTISED_LISTENERS", "value": "PLAINTEXT://kafka:9092"},
         {"name": "KAFKA_CONTROLLER_LISTENER_NAMES", "value": "CONTROLLER"},
         {"name": "KAFKA_LISTENER_SECURITY_PROTOCOL_MAP", "value": "CONTROLLER:PLAINTEXT,PLAINTEXT:PLAINTEXT"},
         {"name": "KAFKA_CONTROLLER_QUORUM_VOTERS", "value": "1@localhost:9093"},
         {"name": "KAFKA_LOG_DIRS", "value": "/var/lib/kafka/data"},
         {"name": "KAFKA_OFFSETS_TOPIC_REPLICATION_FACTOR", "value": "1"},
         {"name": "KAFKA_TRANSACTION_STATE_LOG_REPLICATION_FACTOR", "value": "1"},
         {"name": "KAFKA_TRANSACTION_STATE_LOG_MIN_ISR", "value": "1"},
         {"name": "KAFKA_GROUP_INITIAL_REBALANCE_DELAY_MS", "value": "0"},
         {"name": "KAFKA_NUM_PARTITIONS", "value": "3"}, {"name": "KAFKA_AUTO_CREATE_TOPICS_ENABLE", "value": "false"},
         {"name": "CLUSTER_ID", "value": "MkU3OEVBNTcwNTJENDM2Qk"}],
    data_path="/var/lib/kafka/data", storage="5Gi", readiness={"tcpSocket": {"port": 9092}, "periodSeconds": 5, "initialDelaySeconds": 20},
    resources={"requests": {"cpu": "200m", "memory": "512Mi"}, "limits": {"memory": "1536Mi"}}))
add(svc("kafka", [("client", 9092)]))

add({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("rabbitmq-conf"), "data": {"rabbitmq.conf": read("infrastructure/rabbitmq/rabbitmq.conf")}})
add(statefulset("rabbitmq", "rabbitmq:3.13-management-alpine", [("amqp", 5672), ("mgmt", 15672), ("prom", 15692)],
    env=[{"name": "RABBITMQ_DEFAULT_USER", "valueFrom": {"secretKeyRef": {"name": "tickr-secrets", "key": "RABBITMQ_USER"}}},
         {"name": "RABBITMQ_DEFAULT_PASS", "valueFrom": {"secretKeyRef": {"name": "tickr-secrets", "key": "RABBITMQ_PASS"}}}],
    volume_mounts=[{"name": "conf", "mountPath": "/etc/rabbitmq/rabbitmq.conf", "subPath": "rabbitmq.conf"}],
    volumes=[{"name": "conf", "configMap": {"name": "rabbitmq-conf"}}], data_path="/var/lib/rabbitmq", storage="1Gi",
    readiness={"exec": {"command": ["rabbitmq-diagnostics", "-q", "ping"]}, "periodSeconds": 10, "initialDelaySeconds": 20}))
add(svc("rabbitmq", [("amqp", 5672), ("mgmt", 15672), ("prom", 15692)]))

# ------------------------------------------------------------------ one-shot jobs
for domain in ("market_simulation", "trading", "ledger"):
    files = sorted((ROOT / "infrastructure/postgres/migrations" / domain).glob("*.up.sql"))
    add({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta(f"migrations-{domain.replace('_', '-')}"),
         "data": {f.name: Lit(f.read_text()) for f in files}})
add({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("tickr-scripts"), "data": {
    "migrate.sh": read("deployments/docker/migrate.sh"),
    "init-kafka-topics.sh": read("scripts/init-kafka-topics.sh"),
    "init-rabbitmq.sh": read("scripts/init-rabbitmq.sh")}})


def job(name, image, command, env, mounts, volumes):
    return {"apiVersion": "batch/v1", "kind": "Job", "metadata": meta(name, "job"), "spec": {
        "backoffLimit": 30, "template": {"metadata": {"labels": {"app.kubernetes.io/name": name, **LABEL, "tickr.io/role": "job"}},
        "spec": {"restartPolicy": "OnFailure", "containers": [{"name": name, "image": image, "command": command, "env": env, "volumeMounts": mounts}],
                 "volumes": volumes}}}}


add(job("migrate", "postgres:16-bookworm", ["/bin/sh", "-c", "until pg_isready -h postgres -U $PGUSER; do sleep 2; done; exec /bin/sh /scripts/migrate.sh"],
        [{"name": "PGHOST", "value": "postgres"}, secret_env("PGUSER", "POSTGRES_USER"), secret_env("PGPASSWORD", "POSTGRES_PASSWORD")],
        [{"name": "scripts", "mountPath": "/scripts"}] + [{"name": f"m-{d}", "mountPath": f"/migrations/{d}"} for d in ("market_simulation", "trading", "ledger")],
        [{"name": "scripts", "configMap": {"name": "tickr-scripts"}}] +
        [{"name": f"m-{d}", "configMap": {"name": f"migrations-{d.replace('_', '-')}"}} for d in ("market_simulation", "trading", "ledger")]))
add(job("kafka-init", "apache/kafka:3.9.0", ["/bin/bash", "-c", "until /opt/kafka/bin/kafka-broker-api-versions.sh --bootstrap-server kafka:9092 >/dev/null 2>&1; do sleep 2; done; exec /bin/bash /scripts/init-kafka-topics.sh"],
        [{"name": "KAFKA_BOOTSTRAP_SERVER", "value": "kafka:9092"}], [{"name": "scripts", "mountPath": "/scripts"}],
        [{"name": "scripts", "configMap": {"name": "tickr-scripts"}}]))
add(job("rabbitmq-init", "rabbitmq:3.13-management-alpine", ["/bin/sh", "/scripts/init-rabbitmq.sh"],
        [{"name": "RABBITMQ_HOST", "value": "rabbitmq"}, {"name": "RABBITMQ_MGMT_PORT", "value": "15672"},
         secret_env("RABBITMQ_DEFAULT_USER", "RABBITMQ_USER"), secret_env("RABBITMQ_DEFAULT_PASS", "RABBITMQ_PASS")],
        [{"name": "scripts", "mountPath": "/scripts"}], [{"name": "scripts", "configMap": {"name": "tickr-scripts"}}]))

# ------------------------------------------------------------------ application services
DB_WAIT = {"market": ("tickr_market_sim", "instruments"), "trading": ("tickr_trading", "trade_settlements"), "ledger": ("tickr_ledger", "ledger_outbox")}
SERVICES = {
    # name: (http, grpc, role, db, env)
    "instrument-service": (8081, 9081, "backend", "market", [("TICKR_HTTP_ADDR", ":8081"), ("TICKR_GRPC_ADDR", ":9081")], [secret_env("POSTGRES_DSN", "MARKET_DSN")]),
    "market-engine": (8082, 9082, "backend", "market", [("TICKR_HTTP_ADDR", ":8082"), ("TICKR_GRPC_ADDR", ":9082")], [secret_env("POSTGRES_DSN", "MARKET_DSN")]),
    "market-data-api": (8083, 9083, "backend", "market", [("TICKR_HTTP_ADDR", ":8083"), ("TICKR_GRPC_ADDR", ":9083")], [secret_env("POSTGRES_DSN", "MARKET_DSN")]),
    "market-admin-service": (8084, None, "backend", None, [("TICKR_HTTP_ADDR", ":8084"), ("TICKR_GRPC_ADDR", ":9084"),
        ("INSTRUMENT_SERVICE_GRPC_ADDR", "instrument-service:9081"), ("MARKET_ENGINE_GRPC_ADDR", "market-engine:9082")], [secret_env("ADMIN_API_KEY"), secret_env("ADMIN_JWT_SECRET")]),
    "user-service": (8085, 9085, "backend", "trading", [("USER_HTTP_ADDR", ":8085"), ("USER_GRPC_LISTEN_ADDR", ":9085"), ("LEDGER_GRPC_ADDR", "ledger-service:9086"),
        ("JWT_ACCESS_TTL", "2m"), ("JWT_REFRESH_TTL", "168h"), ("INITIAL_FUNDING_INR_MINOR", "10000000"), ("INITIAL_FUNDING_USD_MINOR", "1000000")],
        [secret_env("USER_POSTGRES_DSN", "TRADING_DSN"), secret_env("JWT_SECRET")]),
    "ledger-service": (8086, 9086, "backend", "ledger", [("LEDGER_HTTP_ADDR", ":8086"), ("LEDGER_GRPC_LISTEN_ADDR", ":9086")], [secret_env("LEDGER_POSTGRES_DSN", "LEDGER_DSN")]),
    "order-service": (8087, 9087, "backend", "trading", [("ORDER_HTTP_ADDR", ":8087"), ("ORDER_GRPC_LISTEN_ADDR", ":9087"), ("LEDGER_GRPC_ADDR", "ledger-service:9086"),
        ("MARKET_DATA_GRPC_ADDR", "market-data-api:9083"), ("MATCHING_GRPC_ADDR", "matching-engine:9088"), ("PORTFOLIO_GRPC_ADDR", "portfolio-service:9089")], [secret_env("TRADING_POSTGRES_DSN", "TRADING_DSN"), secret_env("JWT_SECRET")]),
    "matching-engine": (8088, 9088, "backend", "trading", [("MATCHING_HTTP_ADDR", ":8088"), ("MATCHING_GRPC_LISTEN_ADDR", ":9088")], [secret_env("TRADING_POSTGRES_DSN", "TRADING_DSN")]),
    "portfolio-service": (8089, 9089, "backend", "trading", [("PORTFOLIO_HTTP_ADDR", ":8089"), ("PORTFOLIO_GRPC_LISTEN_ADDR", ":9089"), ("LEDGER_GRPC_ADDR", "ledger-service:9086"),
        ("MARKET_DATA_GRPC_ADDR", "market-data-api:9083")], [secret_env("TRADING_POSTGRES_DSN", "TRADING_DSN"), secret_env("JWT_SECRET")]),
    "notification-service": (8090, None, "backend", "trading", [("NOTIFICATION_HTTP_ADDR", ":8090")], [secret_env("TRADING_POSTGRES_DSN", "TRADING_DSN"), secret_env("JWT_SECRET")]),
    "api-gateway": (8080, None, "gateway", None, [("GATEWAY_HTTP_ADDR", ":8080"), ("MARKET_DATA_GRPC_ADDR", "market-data-api:9083"), ("MARKET_DATA_HTTP_URL", "http://market-data-api:8083"),
        ("USER_SERVICE_HTTP_URL", "http://user-service:8085"), ("ORDER_SERVICE_HTTP_URL", "http://order-service:8087"), ("PORTFOLIO_SERVICE_HTTP_URL", "http://portfolio-service:8089"),
        ("NOTIFICATION_SERVICE_HTTP_URL", "http://notification-service:8090"), ("ANALYTICS_SERVICE_HTTP_URL", "http://analytics-service:8091"),
        ("LEDGER_GRPC_ADDR", "ledger-service:9086"), ("MATCHING_GRPC_ADDR", "matching-engine:9088")], [secret_env("JWT_SECRET")]),
}
RES = {"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"memory": "256Mi"}}


def deployment(name, image, http, role, env, init=None, readiness_path="/readyz", ro=True, replicas=1, extra_ports=None, resources=RES):
    ports = [{"name": "http", "containerPort": http}] + [{"name": n, "containerPort": p} for n, p in (extra_ports or [])]
    c = {"name": name, "image": image, "imagePullPolicy": "IfNotPresent", "ports": ports, "env": env,
         "envFrom": [{"configMapRef": {"name": "tickr-config"}}] if name != "web" and name != "analytics-service" else [],
         "readinessProbe": probe_http(readiness_path, http, periodSeconds=5, timeoutSeconds=2, failureThreshold=3),
         "livenessProbe": probe_http("/healthz" if name not in ("web", "analytics-service") else readiness_path, http, periodSeconds=10, timeoutSeconds=2, failureThreshold=6, initialDelaySeconds=15),
         "startupProbe": probe_http(readiness_path, http, periodSeconds=3, failureThreshold=60),
         "resources": resources, "securityContext": sc(ro)}
    if not c["envFrom"]: del c["envFrom"]
    podspec = {"containers": [c], "securityContext": {"runAsNonRoot": True, "runAsUser": 10001, "runAsGroup": 10001}, "terminationGracePeriodSeconds": 30}
    if init: podspec["initContainers"] = [init]
    return {"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta(name, role), "spec": {
        "replicas": replicas, "selector": {"matchLabels": {"app.kubernetes.io/name": name}},
        "strategy": {"type": "RollingUpdate", "rollingUpdate": {"maxUnavailable": 0, "maxSurge": 1}},
        "template": {"metadata": {"labels": {"app.kubernetes.io/name": name, **LABEL, "tickr.io/role": role},
                                  "annotations": {"prometheus.io/scrape": "true", "prometheus.io/port": str(http), "prometheus.io/path": "/metrics"}},
                     "spec": podspec}}}


def wait_db(key):
    db, table = DB_WAIT[key]
    return {"name": "wait-for-schema", "image": "postgres:16-bookworm",
            "command": ["sh", "-c", f"until psql -h postgres -U $PGUSER -d {db} -tAc 'SELECT 1 FROM {table} LIMIT 1' >/dev/null 2>&1; do echo waiting for {db}.{table}; sleep 3; done"],
            "env": [secret_env("PGUSER", "POSTGRES_USER"), secret_env("PGPASSWORD", "POSTGRES_PASSWORD")],
            "securityContext": {"allowPrivilegeEscalation": False, "capabilities": {"drop": ["ALL"]}, "runAsUser": 999, "runAsNonRoot": True}}


for name, (http, grpc, role, db, plain, secrets) in SERVICES.items():
    env = [{"name": k, "value": v} for k, v in plain] + secrets
    if name in ("portfolio-service", "notification-service"): env.append(secret_env("RABBITMQ_URL"))
    # services that publish/consume rabbit tasks also get the URL
    if name in ("order-service", "matching-engine", "ledger-service", "market-data-api"): env.append(secret_env("RABBITMQ_URL"))
    add(deployment(name, f"tickr/{name}:local", http, role, env, init=wait_db(db) if db else None, extra_ports=[("grpc", grpc)] if grpc else None))
    ports = [("http", http)] + ([("grpc", grpc)] if grpc else [])
    if name == "api-gateway":
        add(svc(name, ports, type_="NodePort", node_ports={"http": 30080}))
    else:
        add(svc(name, ports))

add(deployment("analytics-service", "tickr/analytics-service:local", 8091, "backend",
    [{"name": "ANALYTICS_HTTP_ADDR", "value": ":8091"}, {"name": "MONGO_DATABASE", "value": "tickr_analytics"},
     {"name": "MARKET_DATA_HTTP_URL", "value": "http://market-data-api:8083"}, secret_env("MONGO_URI")],
    resources={"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"memory": "512Mi"}}))
add(svc("analytics-service", [("http", 8091)]))

hosts = ",".join(f"{p}={n}" for n, (p, *_r) in SERVICES.items()) + ",8091=analytics-service"
add(deployment("web", "tickr/web:local", 3000, "web",
    [{"name": "TICKR_OBS_HOSTS", "value": hosts}, {"name": "PORT", "value": "3000"}, {"name": "HOSTNAME", "value": "0.0.0.0"}],
    readiness_path="/login", ro=False, resources={"requests": {"cpu": "50m", "memory": "128Mi"}, "limits": {"memory": "512Mi"}}))
add(svc("web", [("http", 3000)], type_="NodePort", node_ports={"http": 30000}))

# ------------------------------------------------------------------ observability
prom_cfg = (ROOT / "infrastructure/observability/prometheus/prometheus.yml").read_text()
prom_cfg = prom_cfg  # same static targets: short service names resolve inside the namespace
add({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("prometheus-config"), "data": {
    "prometheus.yml": Lit(prom_cfg), "rules.yml": read("infrastructure/observability/prometheus/rules.yml")}})
add({"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta("prometheus", "monitoring"), "spec": {
    "replicas": 1, "selector": {"matchLabels": {"app.kubernetes.io/name": "prometheus"}},
    "template": {"metadata": {"labels": {"app.kubernetes.io/name": "prometheus", **LABEL, "tickr.io/role": "monitoring"}}, "spec": {
        "containers": [{"name": "prometheus", "image": "prom/prometheus:v2.55.1",
                        "args": ["--config.file=/etc/prometheus/prometheus.yml", "--storage.tsdb.retention.time=3d", "--web.enable-lifecycle"],
                        "ports": [{"name": "http", "containerPort": 9090}], "volumeMounts": [{"name": "cfg", "mountPath": "/etc/prometheus"}],
                        "readinessProbe": probe_http("/-/ready", 9090), "resources": {"requests": {"cpu": "100m", "memory": "256Mi"}, "limits": {"memory": "1Gi"}}}],
        "volumes": [{"name": "cfg", "configMap": {"name": "prometheus-config"}}]}}}})
add(svc("prometheus", [("http", 9090)], type_="NodePort", node_ports={"http": 30090}))

add({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("postgres-exporter-queries"),
     "data": {"queries.yml": read("infrastructure/observability/postgres-exporter/queries.yml")}})
add({"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta("postgres-exporter", "monitoring"), "spec": {
    "replicas": 1, "selector": {"matchLabels": {"app.kubernetes.io/name": "postgres-exporter"}},
    "template": {"metadata": {"labels": {"app.kubernetes.io/name": "postgres-exporter", **LABEL, "tickr.io/role": "monitoring"}}, "spec": {
        "containers": [{"name": "exporter", "image": "quay.io/prometheuscommunity/postgres-exporter:v0.16.0",
            "env": [{"name": "PG_EXPORTER_EXTEND_QUERY_PATH", "value": "/queries.yml"},
                    {"name": "PG_USER", "valueFrom": {"secretKeyRef": {"name": "tickr-secrets", "key": "POSTGRES_USER"}}},
                    {"name": "PG_PASSWORD", "valueFrom": {"secretKeyRef": {"name": "tickr-secrets", "key": "POSTGRES_PASSWORD"}}},
                    {"name": "DATA_SOURCE_NAME", "value": "postgresql://$(PG_USER):$(PG_PASSWORD)@postgres:5432/tickr_trading?sslmode=disable"}],
            "ports": [{"name": "http", "containerPort": 9187}], "volumeMounts": [{"name": "q", "mountPath": "/queries.yml", "subPath": "queries.yml"}],
            "resources": {"requests": {"cpu": "20m", "memory": "32Mi"}, "limits": {"memory": "128Mi"}}}],
        "volumes": [{"name": "q", "configMap": {"name": "postgres-exporter-queries"}}]}}}})
add(svc("postgres-exporter", [("http", 9187)]))
add({"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta("kafka-exporter", "monitoring"), "spec": {
    "replicas": 1, "selector": {"matchLabels": {"app.kubernetes.io/name": "kafka-exporter"}},
    "template": {"metadata": {"labels": {"app.kubernetes.io/name": "kafka-exporter", **LABEL, "tickr.io/role": "monitoring"}}, "spec": {
        "containers": [{"name": "exporter", "image": "danielqsj/kafka-exporter:v1.8.0", "args": ["--kafka.server=kafka:9092"],
                        "ports": [{"name": "http", "containerPort": 9308}], "resources": {"requests": {"cpu": "20m", "memory": "32Mi"}, "limits": {"memory": "128Mi"}}}]}}}})
add(svc("kafka-exporter", [("http", 9308)]))
add({"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta("jaeger", "monitoring"), "spec": {
    "replicas": 1, "selector": {"matchLabels": {"app.kubernetes.io/name": "jaeger"}},
    "template": {"metadata": {"labels": {"app.kubernetes.io/name": "jaeger", **LABEL, "tickr.io/role": "monitoring"}}, "spec": {
        "containers": [{"name": "jaeger", "image": "jaegertracing/all-in-one:1.62.0", "env": [{"name": "COLLECTOR_OTLP_ENABLED", "value": "true"}],
                        "ports": [{"name": "ui", "containerPort": 16686}, {"name": "otlp-http", "containerPort": 4318}],
                        "resources": {"requests": {"cpu": "50m", "memory": "128Mi"}, "limits": {"memory": "512Mi"}}}]}}}})
add(svc("jaeger", [("ui", 16686), ("otlp-http", 4318)]))

add({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("grafana-provisioning"), "data": {
    "prometheus.yml": read("infrastructure/observability/grafana/provisioning/datasources/prometheus.yml"),
    "dashboards.yml": read("infrastructure/observability/grafana/provisioning/dashboards/dashboards.yml")}})
add({"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta("grafana-dashboards"),
     "data": {"tickr-overview.json": read("infrastructure/observability/grafana/dashboards/tickr-overview.json")}})
add({"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta("grafana", "monitoring"), "spec": {
    "replicas": 1, "selector": {"matchLabels": {"app.kubernetes.io/name": "grafana"}},
    "template": {"metadata": {"labels": {"app.kubernetes.io/name": "grafana", **LABEL, "tickr.io/role": "monitoring"}}, "spec": {
        "containers": [{"name": "grafana", "image": "grafana/grafana:11.3.0",
            "env": [{"name": "GF_SECURITY_ADMIN_USER", "value": "admin"}, secret_env("GF_SECURITY_ADMIN_PASSWORD", "GRAFANA_ADMIN_PASSWORD"),
                    {"name": "GF_USERS_ALLOW_SIGN_UP", "value": "false"}, {"name": "GF_AUTH_ANONYMOUS_ENABLED", "value": "false"}],
            "ports": [{"name": "http", "containerPort": 3000}],
            "volumeMounts": [{"name": "d", "mountPath": "/etc/grafana/provisioning/datasources/prometheus.yml", "subPath": "prometheus.yml"},
                             {"name": "d", "mountPath": "/etc/grafana/provisioning/dashboards/dashboards.yml", "subPath": "dashboards.yml"},
                             {"name": "dash", "mountPath": "/var/lib/grafana/dashboards"}],
            "readinessProbe": probe_http("/api/health", 3000), "resources": {"requests": {"cpu": "50m", "memory": "128Mi"}, "limits": {"memory": "512Mi"}}}],
        "volumes": [{"name": "d", "configMap": {"name": "grafana-provisioning"}}, {"name": "dash", "configMap": {"name": "grafana-dashboards"}}]}}}})
add(svc("grafana", [("http", 3000)], type_="NodePort", node_ports={"http": 30001}))

# ------------------------------------------------------------------ network policy
# portfolio/notification/analytics trust the gateway-injected X-Verified-User-ID, and order/user verify JWTs but still
# should only be reachable through the gateway. Their HTTP ports accept traffic only from gateway/monitoring/web pods.
# NOTE: NetworkPolicy needs a CNI that enforces it (Calico/Cilium); the default kind CNI ignores it.
for pol, names, ports in (
    ("restrict-header-trusting-services", ["portfolio-service", "notification-service", "analytics-service", "order-service", "user-service"], None),
):
    add({"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta(pol), "spec": {
        "podSelector": {"matchExpressions": [{"key": "app.kubernetes.io/name", "operator": "In", "values": names}]},
        "policyTypes": ["Ingress"],
        "ingress": [
            {"from": [{"podSelector": {"matchExpressions": [{"key": "tickr.io/role", "operator": "In", "values": ["gateway", "monitoring", "web"]}]}}]},
            {"from": [{"podSelector": {"matchLabels": LABEL}}], "ports": [{"port": 9085}, {"port": 9087}, {"port": 9089}]},
        ]}})

out = "# GENERATED by deployments/k8s/generate.py — do not edit by hand.\n" + "---\n".join(yaml.safe_dump(d, sort_keys=False, width=120) for d in docs)
(ROOT / "deployments/k8s/tickr.yaml").write_text(out)
print(f"wrote deployments/k8s/tickr.yaml ({len(docs)} objects)")
