# Security Review (Phase 10)

Scope: authentication, header trust / identity propagation, RBAC, input validation, secrets, browser surface, containers and
Kubernetes defaults. Method: code review of the paths below plus automated regression tests where a behaviour is testable
offline. **No external penetration test was performed**, and nothing here was exercised against a running Docker stack
(Docker was not available in the environment where this review was written).

## Summary

| ID | Severity | Status | Finding |
|----|----------|--------|---------|
| F-1 | High (prod) | **Fixed** | Five services silently fell back to a public, hard-coded `JWT_SECRET` in every environment |
| F-2 | Medium | Mitigated, residual risk documented | `portfolio-service`, `notification-service`, `analytics-service` trust `X-Verified-User-ID` from any caller that can reach their port |
| F-3 | Low | Open | WebSocket access token is passed in the query string (`?token=`) |
| F-4 | Low | Open | No request-body size limit / read-write timeouts at the gateway proxy layer |
| F-5 | Low | Open | `/ws/v1/*` upgrader accepts any `Origin` (`CheckOrigin` returns true) |
| F-6 | Low | Open (by design for now) | Frontend keeps access + refresh tokens in `localStorage` |
| F-7 | Info | Accepted | `npm audit`: PostCSS advisories bundled inside `next@15` (build-time CSS only) |
| F-8 | — | **Fixed** | Browser hardening headers/CSP were absent on the Next.js app |
| F-9 | — | Fixed | Admin credential flow in the UI could not work and implied JWT reuse |
| F-10 | Low | Open | Admin actions are not attributed to the acting identity (engine records events with a hard-coded actor `admin`) |

## What was verified and is sound

* **JWT verification** (`pkg/auth`): HS256 is pinned both through `WithValidMethods` and an explicit method check; issuer,
  expiry, `typ=access` and subject are enforced. New regression test `pkg/auth/jwt_security_test.go` proves that `alg=none`,
  HS384/HS512, wrong issuer, `typ=refresh`, expired, wrong-key, empty and garbage tokens are all rejected.
* **Passwords / sessions** (`user-service`): Argon2id with constant-time comparison; refresh tokens are stored as SHA-256 hashes,
  rotated atomically, and reuse of a revoked token invalidates active sessions; login/registration are rate-limited via Redis;
  error messages are anti-enumeration (`TestUserHTTPAuthLifecycleRBACAndAntiEnumeration`).
* **Identity propagation** (`api-gateway`): inbound `X-User-ID`, `X-Verified-User-ID` and `X-User-Roles` are deleted before proxying
  and `X-Verified-User-ID` is set only from the verified JWT `sub` (`sanitizeReverseProxy`, covered by `gateway_test.go`).
  Private routes (`/api/v1/orders*`, `/portfolio*`, `/notifications*`, `/analytics*`, `/ws/v1/orders`, `/ws/v1/portfolio`,
  `/account/balance`, `/users/me`) require a valid JWT; `/api/v1/admin/users/*` additionally requires the `ADMIN` role.
* **Admin plane** (`market-admin-service`): fail-closed (503 when no credential is configured), `X-Admin-API-Key` compared with
  `subtle.ConstantTimeCompare`, separate `ADMIN_JWT_SECRET`, `role=admin` claim required. The frontend sends the
  key only to this service, through a server-side proxy, and keeps it in `sessionStorage` (cleared when the tab closes).
* **Input validation**: order JSON is bounded (64 KiB) and strictly typed; side/type/TIF enums, whole-number quantity,
  tick-size and lot-size alignment, and exact decimal price parsing (`money.ParseDecimal`) are enforced server-side; the UI repeats
  the same checks but is not relied on. Analytics bodies are capped at 2 MiB with a bounded connection queue.
* **SQL injection**: all store code uses parameterised pgx queries; a search for SQL built with `fmt.Sprintf`/string
  concatenation found none.
* **XSS surface (frontend)**: no `dangerouslySetInnerHTML`, `innerHTML` or `eval`; all backend strings are rendered as React text.
* **Money integrity**: authoritative amounts are integer minor units end to end; the UI parses decimal strings with `BigInt` and never
  does float arithmetic on balances, prices or P&L (`src/lib/money.js`, unit-tested).

## Findings in detail

### F-1 — Public fallback JWT secret (fixed)

`user-service`, `api-gateway`, `order-service`, `portfolio-service` and `notification-service` each replaced an empty `JWT_SECRET`
with the string `tickr-dev-jwt-secret-change-in-production-2026`, which is published in this repository. Anyone could mint valid
tokens for any user (including `ADMIN` in services that trust the roles claim) on a deployment where the variable was forgotten.

*Fix:* `config.CheckSecret(env, name, value)` (`pkg/config/secrets.go`). When `TICKR_ENV` is `production`, `prod`, `staging` or `stage`
the service **refuses to start** if the secret is shorter than 32 characters or contains a sample marker (`change-in-production`,
`tickr_local_`, `tickr_dev_`, `password`, …). It is wired into the five JWT services and into `market-admin-service`
(`ADMIN_API_KEY`, `ADMIN_JWT_SECRET`). Development behaviour is unchanged. Tests: `pkg/config/secrets_test.go`.
`docker-compose.app.yml` additionally fails fast (`${JWT_SECRET:?…}`) when the variable is unset instead of using a fallback.

### F-2 — Internal services trust `X-Verified-User-ID`

`portfolio-service`, `notification-service` and `analytics-service` authenticate the caller by the header the gateway injects
(`portfolio-service` additionally accepts a Bearer JWT if the header is absent). A client that can reach those ports directly can
act as any user (read their portfolio, trigger `reconcile`, create strategies).

*Mitigations delivered:* the Compose application overlay publishes **only** the web UI, gateway, Prometheus, Grafana and Jaeger — no
internal service port is bound on the host. `deployments/k8s/tickr.yaml` includes a `NetworkPolicy`
(`restrict-header-trusting-services`) that lets only pods labelled `tickr.io/role` ∈ {`gateway`, `monitoring`, `web`} reach the HTTP
ports of `portfolio`, `notification`, `analytics`, `order` and `user` services. NetworkPolicy is **only enforced by a CNI that
implements it** (Calico, Cilium); the default kind CNI does not — see the runbook.
*Residual risk:* a compromised pod in an allowed role, or a flat network without enforcement, still permits impersonation.
*Recommended follow-up:* have the gateway forward the original `Authorization` header and let each service verify the JWT (the
code path already exists in `portfolio-service`), or sign the injected header with an HMAC shared between gateway and services.

### F-3 — WebSocket token in the query string

Browsers cannot set `Authorization` on a WebSocket handshake, so the UI uses `?token=<access JWT>` (the gateway also accepts the
header for non-browser clients). Query strings can be captured in proxy and access logs. Exposure window is the access-token TTL
(15 minutes by default). *Follow-up:* short-lived single-use WS tickets minted by an authenticated REST call.

### F-4 — Gateway body limits and timeouts

`order-service` and `user-service` cap JSON at 64 KiB and `analytics-service` at 2 MiB, but the gateway itself does not wrap proxied
bodies in `http.MaxBytesReader`, and the shared HTTP runner (`pkg/health`) sets only `ReadHeaderTimeout` (5 s). Slow-body clients can
hold gateway connections. *Follow-up:* add `MaxBytesReader` and `ReadTimeout`/`IdleTimeout` (not `WriteTimeout`, which would break
WebSockets) to the gateway.

### F-5 — Cross-origin WebSocket upgrades

`CheckOrigin` always returns true. Because credentials are bearer tokens (never cookies) a hostile page cannot ride an existing
session, and market channels are public, so the practical risk is low. *Follow-up:* allow-list origins via configuration.

### F-6 — Tokens in `localStorage`

Any XSS could exfiltrate them. Mitigations in place: strict CSP (`default-src 'self'`, no remote script hosts, `frame-ancestors 'none'`),
no HTML injection sinks, 15-minute access tokens with rotation on refresh. The CSP still needs `'unsafe-inline'` for Next.js bootstrap
scripts. *Follow-up:* a same-origin BFF that stores the refresh token in an `HttpOnly; SameSite=Strict` cookie.

### F-7 — Dependency advisories

`npm audit` reports four PostCSS advisories (XSS in stringify output and `sourceMappingURL` handling) via the copy of PostCSS bundled
in `next@15`. PostCSS runs only at build time on this repository's own CSS; no untrusted CSS is processed. The only remedy is the
breaking upgrade to Next 16, so it is recorded as accepted. `govulncheck` was not available; run it in CI for the Go modules.

### F-10 — Admin actions are not attributed to the acting identity

The auth middleware attaches the acting identity (`api-key-admin` or the JWT `sub`) to the request context, but no handler in
`market-admin-service` records it. `market-engine` does write `market_events` rows (for example `SIMULATION_RESET`), but with the
hard-coded actor `"admin"`, so start/stop/scenario/shock/reset cannot be traced to a specific key or admin user. *Follow-up:* pass the
actor through the gRPC request metadata, store it in `market_events`, and emit a `system.audit.events` envelope.

### F-8 / F-9 — Frontend hardening

`next.config.mjs` now sends `Content-Security-Policy`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`,
`Referrer-Policy: no-referrer` and a restrictive `Permissions-Policy`. The admin page previously implied it could fall back to the
user's JWT; user tokens are signed with a different secret and are never accepted by `market-admin-service`, so that path was removed.

## Container and cluster posture

* Images: multi-stage builds, non-root UID 10001, no shell tools beyond `wget` (health checks); Go binaries are static (`CGO_ENABLED=0`).
* Kubernetes: `runAsNonRoot`, `allowPrivilegeEscalation: false`, all capabilities dropped, `seccompProfile: RuntimeDefault`,
  read-only root filesystem for every Go service, resource requests/limits, readiness/liveness/startup probes
  (`scripts/validate-deployments.py` enforces these for application workloads).
* Secrets in `deployments/k8s/tickr.yaml` and `.env.example` are **development values**. Replace them (external secrets, sealed
  secrets, or `kubectl create secret`) for anything other than a local cluster, and set `TICKR_ENV=production` so F-1 protection engages.

## Re-running the checks

```bash
./scripts/verify-phase10.sh static   # JWT forgery tests, production-secret guard, deployment hardening lint
(cd pkg && go test ./auth/... ./config/...)
npm audit --prefix . 2>&1 | head
```
