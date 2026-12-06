import type { NextRequest } from "next/server";

export const dynamic = "force-dynamic";

const PORTS = new Set(Array.from({ length: 12 }, (_, i) => String(8080 + i))); // 8080..8091
const KINDS = new Set(["readyz", "metrics"]);
const DEFAULT_HOST = process.env.TICKR_OBS_HOST || "127.0.0.1";
const HOSTS: Record<string, string> = Object.fromEntries(
  (process.env.TICKR_OBS_HOSTS || "")
    .split(",")
    .map((p) => p.trim().split("="))
    .filter((kv): kv is [string, string] => kv.length === 2 && PORTS.has(kv[0])),
);

export async function GET(_req: NextRequest, { params }: { params: Promise<{ port: string; kind: string }> }) {
  const { port, kind } = await params;
  if (!PORTS.has(port) || !KINDS.has(kind)) {
    return Response.json({ error: "unsupported target" }, { status: 400 });
  }
  const started = Date.now();
  try {
    const res = await fetch(`http://${HOSTS[port] ?? DEFAULT_HOST}:${port}/${kind}`, {
      signal: AbortSignal.timeout(2500),
      cache: "no-store",
    });
    const body = await res.text();
    return Response.json({ ok: res.ok, status: res.status, ms: Date.now() - started, body: body.slice(0, 400_000) });
  } catch (e: unknown) {
    const err = e as { name?: string };
    return Response.json({
      ok: false,
      status: 0,
      ms: Date.now() - started,
      error: err?.name === "TimeoutError" ? "timeout" : "unreachable",
    });
  }
}
