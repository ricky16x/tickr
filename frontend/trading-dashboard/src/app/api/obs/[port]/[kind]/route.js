// Server-side probe for the System Observatory. The browser cannot call each
// service's /readyz and /metrics directly (no CORS, different ports), so this
// route fetches them from localhost-only allow-listed ports and relays the text.
export const dynamic = "force-dynamic";

const PORTS = new Set(Array.from({ length: 12 }, (_, i) => String(8080 + i))); // 8080..8091
const KINDS = new Set(["readyz", "metrics"]);
const DEFAULT_HOST = process.env.TICKR_OBS_HOST || "127.0.0.1";
// Optional per-port host map for container networks, e.g. "8080=api-gateway,8081=instrument-service".
const HOSTS = Object.fromEntries(
  (process.env.TICKR_OBS_HOSTS || "")
    .split(",")
    .map((p) => p.trim().split("="))
    .filter((kv) => kv.length === 2 && PORTS.has(kv[0])),
);

export async function GET(_req, { params }) {
  const { port, kind } = await params;
  if (!PORTS.has(port) || !KINDS.has(kind)) {
    return Response.json({ error: "unsupported target" }, { status: 400 });
  }
  const started = Date.now();
  try {
    const res = await fetch(`http://${HOSTS[port] ?? DEFAULT_HOST}:${port}/${kind}`, { signal: AbortSignal.timeout(2500), cache: "no-store" });
    const body = await res.text();
    return Response.json({ ok: res.ok, status: res.status, ms: Date.now() - started, body: body.slice(0, 400_000) });
  } catch (e) {
    return Response.json({ ok: false, status: 0, ms: Date.now() - started, error: e?.name === "TimeoutError" ? "timeout" : "unreachable" });
  }
}
