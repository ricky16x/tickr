"use client";
import { useEffect, useRef, useState, type ReactNode } from "react";
import type { PromRates, PromSnapshot } from "@/lib/prom";
import { api } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useFetch, useNow, usePrivateEvents, useSocketStats } from "@/lib/hooks";
import { parseProm, rates, snapshot } from "@/lib/prom";
import { type ManagedSocket, type SocketStats, marketSocket, ordersSocket, portfolioSocket } from "@/lib/ws";
import { Async, DataTable, Empty, Pane, fmtTime, statusBadge } from "@/components/ui";
import { Sparkline } from "@/components/charts";

export const SERVICES: ReadonlyArray<readonly [number, string]> = [
  [8080, "api-gateway"],
  [8081, "instrument-service"],
  [8082, "market-engine"],
  [8083, "market-data-api"],
  [8084, "market-admin-service"],
  [8085, "user-service"],
  [8086, "ledger-service"],
  [8087, "order-service"],
  [8088, "matching-engine"],
  [8089, "portfolio-service"],
  [8090, "notification-service"],
  [8091, "analytics-service"],
];
const POLL_MS = 3000;
const HISTORY = 60;

interface ProbePayload {
  ok: boolean;
  status: number;
  ms: number;
  body?: string;
  error?: string;
}

interface ServiceRowState {
  ready: ProbePayload | null;
  metricsOk: boolean;
  snap: PromSnapshot | null;
  rate: PromRates;
  h: {
    rps: Array<number | null>;
    lat: Array<number | null>;
    kafka: Array<number | null>;
    rss: Array<number | null>;
  };
}

async function probe(port: number, kind: "readyz" | "metrics", signal: AbortSignal): Promise<ProbePayload> {
  const r = await fetch(`/api/obs/${port}/${kind}`, { signal, cache: "no-store" });
  return (await r.json()) as ProbePayload;
}

function usePolling(): Record<number, ServiceRowState> {
  const [rows, setRows] = useState<Record<number, ServiceRowState>>({});
  const hist = useRef<
    Record<
      number,
      {
        snap: PromSnapshot | null;
        rps: Array<number | null>;
        lat: Array<number | null>;
        kafka: Array<number | null>;
        rss: Array<number | null>;
      }
    >
  >({});

  useEffect(() => {
    let alive = true;
    const ac = new AbortController();
    async function tick() {
      const results = await Promise.all(
        SERVICES.map(async ([port]): Promise<[number, ProbePayload | null, ProbePayload | null]> => {
          try {
            const [ready, metrics] = await Promise.all([probe(port, "readyz", ac.signal), probe(port, "metrics", ac.signal)]);
            return [port, ready, metrics];
          } catch {
            return [port, null, null];
          }
        }),
      );
      if (!alive) return;
      const next: Record<number, ServiceRowState> = {};
      for (const [port, ready, metrics] of results) {
        const h = (hist.current[port] ??= { snap: null, rps: [], lat: [], kafka: [], rss: [] });
        let snap: PromSnapshot | null = null;
        if (metrics?.ok && metrics.body) snap = snapshot(parseProm(metrics.body), Date.now());
        const r = rates(h.snap, snap);
        const push = (arr: Array<number | null>, v: number | null) => {
          arr.push(v);
          if (arr.length > HISTORY) arr.shift();
        };
        push(h.rps, r.rps);
        push(h.lat, r.avgMs);
        push(h.kafka, r.kafkaPs);
        push(h.rss, snap?.rss ?? null);
        h.snap = snap ?? h.snap;
        next[port] = {
          ready,
          metricsOk: !!metrics?.ok,
          snap,
          rate: r,
          h: { rps: [...h.rps], lat: [...h.lat], kafka: [...h.kafka], rss: [...h.rss] },
        };
      }
      setRows(next);
    }
    void tick();
    const id = setInterval(() => void tick(), POLL_MS);
    return () => {
      alive = false;
      ac.abort();
      clearInterval(id);
    };
  }, []);
  return rows;
}

const fmt = (v: number | null | undefined, d = 1) => (v === null || v === undefined ? "n/a" : v.toFixed(d));

function readiness(ready?: ProbePayload | null) {
  if (!ready) return <span className="badge">probing</span>;
  if (ready.error) {
    return (
      <span className="badge bad" title={ready.error}>
        unreachable
      </span>
    );
  }
  return (
    <span className={`badge ${ready.ok ? "ok" : "bad"}`} title={`HTTP ${ready.status} in ${ready.ms}ms`}>
      {ready.ok ? "ready" : `not ready (${ready.status})`}
    </span>
  );
}

function Stat({ socket, f }: { socket: ManagedSocket; f: (s: SocketStats) => ReactNode }) {
  const s = useSocketStats(socket);
  return <>{f(s)}</>;
}

function StreamHealth() {
  const now = useNow(1000);
  const feeds = (
    [
      ["Market", marketSocket],
      ["Orders", ordersSocket],
      ["Portfolio", portfolioSocket],
    ] as const
  ).map(([name, socket]) => ({ name, socket }));

  return (
    <DataTable
      rows={feeds}
      rowKey={(r) => r.name}
      columns={[
        { key: "name", label: "Stream", sortable: false },
        {
          key: "state",
          label: "State",
          sortable: false,
          render: (r) => (
            <Stat
              socket={r.socket}
              f={(s) => (
                <span className={`badge ${s.state === "open" ? "ok" : s.state === "reconnecting" || s.state === "connecting" ? "warn" : ""}`}>
                  {s.state}
                </span>
              )}
            />
          ),
        },
        { key: "rate", label: "msg/s", align: "r", sortable: false, render: (r) => <Stat socket={r.socket} f={(s) => s.msgPerSec} /> },
        { key: "batch", label: "Last batch", align: "r", sortable: false, render: (r) => <Stat socket={r.socket} f={(s) => s.lastBatch} /> },
        {
          key: "age",
          label: "Last msg age",
          align: "r",
          sortable: false,
          render: (r) => <Stat socket={r.socket} f={(s) => (s.lastMessageAt ? `${Math.max(0, Math.round((now - s.lastMessageAt) / 1000))}s` : "—")} />,
        },
        { key: "rc", label: "Reconnects", align: "r", sortable: false, render: (r) => <Stat socket={r.socket} f={(s) => s.reconnects} /> },
      ]}
    />
  );
}

export default function Observatory() {
  const rows = usePolling();
  const { accessToken } = useAuth();
  const { riskAlerts } = usePrivateEvents();
  const notes = useFetch((s) => api.notifications({ limit: 50 }, s), [accessToken], { enabled: !!accessToken, refreshMs: 10000 });
  const [focus, setFocus] = useState(8080);
  const f = rows[focus];
  const ready = SERVICES.filter(([p]) => rows[p]?.ready?.ok).length;

  return (
    <div className="grid min-h-full gap-3 p-3">
      <Pane title={`Service readiness · ${ready}/${SERVICES.length} ready · polled every ${POLL_MS / 1000}s from /readyz and /metrics`}>
        {Object.keys(rows).length > 0 && ready < SERVICES.length && (
          <p className="border-b border-line px-2 py-1.5 text-fg-dim">
            <span className="badge bad mr-2">unreachable</span>
            means the dashboard server could not connect to that service port (it is not running, or is not on the network this server runs on).{" "}
            <span className="badge bad mr-2">not ready</span>means it answered but its readiness check failed. Start the full stack with{" "}
            <span className="font-mono text-fg">make app-up</span> to bring every service up.
          </p>
        )}
        <table className="tbl">
          <thead>
            <tr>
              <th>Service</th>
              <th>Port</th>
              <th>/readyz</th>
              <th className="r">Req/s</th>
              <th className="r">Avg latency ms</th>
              <th className="r">Kafka pub/s</th>
              <th className="r">Goroutines</th>
              <th className="r">RSS MB</th>
              <th>Req/s (last {HISTORY} samples)</th>
            </tr>
          </thead>
          <tbody>
            {SERVICES.map(([port, name]) => {
              const r = rows[port];
              return (
                <tr
                  key={port}
                  aria-selected={focus === port || undefined}
                  className="cursor-pointer"
                  tabIndex={0}
                  onClick={() => setFocus(port)}
                  onKeyDown={(e) => e.key === "Enter" && setFocus(port)}
                >
                  <td className="font-mono">{name}</td>
                  <td className="text-fg-faint">{port}</td>
                  <td>{readiness(r?.ready)}</td>
                  <td className="r num">{fmt(r?.rate.rps, 2)}</td>
                  <td className="r num">{fmt(r?.rate.avgMs, 2)}</td>
                  <td className="r num">{fmt(r?.rate.kafkaPs, 2)}</td>
                  <td className="r num">{r?.snap?.goroutines ?? "n/a"}</td>
                  <td className="r num">{r?.snap?.rss ? (r.snap.rss / 1048576).toFixed(0) : "n/a"}</td>
                  <td className="w-48">{r?.metricsOk ? <Sparkline values={r.h.rps} /> : <span className="text-fg-faint">metrics unavailable</span>}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </Pane>

      <div className="grid gap-3 lg:grid-cols-3">
        {(
          [
            ["rps", "Requests / s"],
            ["lat", "Avg latency (ms)"],
            ["rss", "Resident memory (MB)"],
          ] as const
        ).map(([k, label]) => (
          <Pane key={k} title={`${SERVICES.find(([p]) => p === focus)?.[1]} · ${label}`}>
            <div className="p-2">
              {f?.metricsOk && f.h[k].some((v) => v !== null) ? (
                <Sparkline values={f.h[k]} height={64} />
              ) : (
                <Empty>{f ? "No data yet — metric unavailable or still sampling" : "Loading…"}</Empty>
              )}
              <div className="num mt-1 text-fg-dim">latest {k === "rss" ? fmt(f?.h.rss.at(-1) == null ? null : f.h.rss.at(-1)! / 1048576, 0) : fmt(f?.h[k].at(-1), 2)}</div>
            </div>
          </Pane>
        ))}
      </div>

      <div className="grid gap-3 xl:grid-cols-2">
        <Pane title="WebSocket stream health">
          <StreamHealth />
        </Pane>
        <Pane title={`Risk alerts (live, ${riskAlerts.length})`}>
          {!accessToken ? (
            <Empty>Sign in to receive risk alerts.</Empty>
          ) : !riskAlerts.length ? (
            <Empty>No risk alerts received since this page loaded.</Empty>
          ) : (
            <ul className="divide-y divide-line">
              {riskAlerts.slice(0, 20).map((a, i) => (
                <li key={a.event_id ?? i} className="px-2 py-1">
                  <span className="font-mono text-fg-dim">{fmtTime(a.timestamp)}</span>{" "}
                  <span className="font-mono text-fg-faint">{JSON.stringify(a.data).slice(0, 160)}</span>
                </li>
              ))}
            </ul>
          )}
        </Pane>
      </div>

      <Pane title="Notification delivery audit">
        {!accessToken ? (
          <Empty>Sign in to view notification delivery history.</Empty>
        ) : (
          <Async state={notes} isEmpty={(d) => !(d.notifications ?? []).length} empty="No notifications recorded">
            {(d) => (
              <DataTable
                rows={d.notifications}
                rowKey={(n) => n.id}
                initialSort={{ key: "created_at", dir: "desc" }}
                columns={[
                  { key: "created_at", label: "Created", render: (n) => <span className="font-mono text-fg-dim">{fmtTime(n.created_at, { date: true })}</span> },
                  { key: "event_type", label: "Event" },
                  { key: "channel", label: "Channel" },
                  { key: "severity", label: "Severity" },
                  { key: "title", label: "Title" },
                  { key: "delivery_status", label: "Delivery", render: (n) => statusBadge(n.delivery_status) },
                  { key: "attempts", label: "Attempts", align: "r" },
                  { key: "last_error", label: "Last error", render: (n) => <span className="text-down">{n.last_error ?? ""}</span> },
                ]}
              />
            )}
          </Async>
        )}
      </Pane>
    </div>
  );
}
