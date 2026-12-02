#!/usr/bin/env python3
"""Offline consistency checks for the deployment artifacts (no Docker/kubectl needed).

Checks docker-compose.app.yml, deployments/k8s/tickr.yaml, Prometheus targets and the Grafana dashboard:
  * every Kubernetes Service selects at least one workload and targets a declared container port
  * every ConfigMap/Secret/volume reference resolves
  * workloads running as app containers set resources, probes and a restricted securityContext
  * Compose and Kubernetes agree on each service's HTTP port, and Prometheus scrapes all of them
  * Dockerfile build args / paths referenced from Compose exist
Exit code 1 on any failure.
"""
import json, pathlib, sys, yaml

ROOT = pathlib.Path(__file__).resolve().parents[1]
errors = []


def err(msg):
    errors.append(msg)


k8s = [d for d in yaml.safe_load_all((ROOT / "deployments/k8s/tickr.yaml").read_text()) if d]
by_kind = {}
for d in k8s:
    by_kind.setdefault(d["kind"], {})[d["metadata"]["name"]] = d

cms = by_kind.get("ConfigMap", {})
secrets = by_kind.get("Secret", {})
workloads = {**by_kind.get("Deployment", {}), **by_kind.get("StatefulSet", {})}

# --- Services -> workloads/ports
for name, s in by_kind["Service"].items():
    sel = s["spec"]["selector"]
    matches = [w for w in workloads.values() if all(w["spec"]["template"]["metadata"]["labels"].get(k) == v for k, v in sel.items())]
    if not matches:
        err(f"Service {name}: selector {sel} matches no workload")
        continue
    declared = {p["containerPort"] for w in matches for c in w["spec"]["template"]["spec"]["containers"] for p in c.get("ports", [])}
    for p in s["spec"]["ports"]:
        if p["targetPort"] not in declared:
            err(f"Service {name}: targetPort {p['targetPort']} not exposed by its pods ({sorted(declared)})")

# --- references
for name, w in list(workloads.items()) + [(n, j) for n, j in by_kind.get("Job", {}).items()]:
    spec = w["spec"]["template"]["spec"]
    for v in spec.get("volumes", []):
        if "configMap" in v and v["configMap"]["name"] not in cms:
            err(f"{name}: volume references missing ConfigMap {v['configMap']['name']}")
    for c in spec.get("containers", []) + spec.get("initContainers", []):
        for e in c.get("env", []):
            ref = e.get("valueFrom", {}).get("secretKeyRef")
            if ref:
                if ref["name"] not in secrets:
                    err(f"{name}: missing Secret {ref['name']}")
                elif ref["key"] not in secrets[ref["name"]]["stringData"]:
                    err(f"{name}: Secret key {ref['key']} not defined")
        for ef in c.get("envFrom", []):
            if ef["configMapRef"]["name"] not in cms:
                err(f"{name}: envFrom missing ConfigMap {ef['configMapRef']['name']}")
        for m in c.get("volumeMounts", []):
            if m["name"] not in {v["name"] for v in spec.get("volumes", [])} | {t["metadata"]["name"] for t in w["spec"].get("volumeClaimTemplates", [])}:
                err(f"{name}: volumeMount {m['name']} has no volume")

# --- hardening on app workloads
for name, w in by_kind["Deployment"].items():
    if w["metadata"]["labels"].get("tickr.io/role") not in ("backend", "gateway", "web"):
        continue
    for c in w["spec"]["template"]["spec"]["containers"]:
        sc = c.get("securityContext", {})
        if not sc.get("runAsNonRoot") or sc.get("allowPrivilegeEscalation") is not False or "ALL" not in sc.get("capabilities", {}).get("drop", []):
            err(f"{name}: container not hardened (runAsNonRoot/allowPrivilegeEscalation/drop ALL)")
        for k in ("readinessProbe", "livenessProbe", "startupProbe", "resources"):
            if k not in c:
                err(f"{name}: missing {k}")

# --- Compose vs Kubernetes ports, Prometheus targets
compose = yaml.safe_load((ROOT / "docker-compose.app.yml").read_text())
http_ports = {}
for name, svc in compose["services"].items():
    hc = svc.get("healthcheck", {}).get("test", [])
    for part in hc:
        if isinstance(part, str) and "127.0.0.1:" in part:
            http_ports[name] = int(part.split("127.0.0.1:")[1].split("/")[0])
    b = svc.get("build")
    if b:
        df = ROOT / b["dockerfile"]
        if not df.exists():
            err(f"compose {name}: Dockerfile {b['dockerfile']} missing")
        sd = (b.get("args") or {}).get("SERVICE_DIR")
        if sd and not (ROOT / sd / "cmd/server/main.go").exists():
            err(f"compose {name}: SERVICE_DIR {sd} has no cmd/server/main.go")
for name, port in http_ports.items():
    k = by_kind["Service"].get(name)
    if not k:
        err(f"{name} present in compose but not in Kubernetes")
        continue
    if port not in {p["port"] for p in k["spec"]["ports"]}:
        err(f"{name}: compose http port {port} not in k8s Service ports")

prom = yaml.safe_load((ROOT / "infrastructure/observability/prometheus/prometheus.yml").read_text())
targets = {t for j in prom["scrape_configs"] for sc in j["static_configs"] for t in sc["targets"]}
for name, port in http_ports.items():
    if name not in ("web",) and f"{name}:{port}" not in targets:
        err(f"Prometheus does not scrape {name}:{port}")

dash = json.loads((ROOT / "infrastructure/observability/grafana/dashboards/tickr-overview.json").read_text())
if len(dash["panels"]) < 10:
    err("Grafana dashboard unexpectedly small")

if errors:
    print("FAIL")
    print("\n".join(" - " + e for e in errors))
    sys.exit(1)
print(f"OK: {len(k8s)} k8s objects, {len(compose['services'])} compose services, {len(targets)} scrape targets, {len(dash['panels'])} dashboard panels")
