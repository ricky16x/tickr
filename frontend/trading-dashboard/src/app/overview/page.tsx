"use client";
import Link from "next/link";
import { useEffect, useState } from "react";
import { api } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useAllQuotes, useFetch, useLiveAccountsSummary, useLivePositions, useMarketSubscription, usePrivateEvents, useReloadOnEvents } from "@/lib/hooks";
import { useInstruments } from "@/lib/instruments";
import { CURRENCY_SYMBOL, formatDecimal, minorToDecimal, toBigInt } from "@/lib/money";
import { seedQuotes } from "@/lib/ws";
import { Async, DataTable, Empty, ErrorState, Pane, Pnl, RequireAuthNotice, Seg, fmtTime, statusBadge } from "@/components/ui";
import EquityCurve from "@/features/portfolio/EquityCurve";

function Movers() {
  const { list } = useInstruments();
  const quotes = useAllQuotes();
  const key = list.map((i) => i.symbol).join(",");
  useMarketSubscription("quotes", list.map((i) => i.symbol));
  useEffect(() => {
    if (key) void seedQuotes(key.split(","), (s) => api.quote(s), minorToDecimal);
  }, [key]);
  const rows = list
    .map((i) => ({ ...i, q: quotes.get(i.symbol) }))
    .filter((r): r is typeof r & { q: NonNullable<typeof r.q> } => !!r.q && !Number.isNaN(Number(r.q.changePct)))
    .sort((x, y) => Math.abs(Number(y.q.changePct)) - Math.abs(Number(x.q.changePct)))
    .slice(0, 8);
  if (!rows.length) return <Empty>Waiting for quotes…</Empty>;
  return (
    <table className="tbl">
      <tbody>
        {rows.map((r) => {
          const n = Number(r.q.changePct);
          return (
            <tr key={r.id}>
              <td className="font-mono">
                <Link className="hover:underline" href={`/trading?symbol=${r.symbol}&exchange=${r.exchange_id}`}>
                  {r.symbol}
                </Link>
              </td>
              <td className="r num">{formatDecimal(r.q.last)}</td>
              <td className={`r num ${n > 0 ? "up" : n < 0 ? "down" : "flat"}`}>
                {n > 0 ? "+" : ""}
                {r.q.changePct}%
              </td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

export default function OverviewPage() {
  const { accessToken } = useAuth();
  const en = !!accessToken;
  const [currency, setCurrency] = useState<"INR" | "USD">("INR");
  const summary = useFetch((s) => api.portfolioSummary(s), [accessToken], { enabled: en, refreshMs: 3000 });
  const positions = useFetch((s) => api.positions(s), [accessToken], { enabled: en, refreshMs: 3000 });
  const perf = useFetch((s) => api.performance({ currency, limit: 500 }, s), [accessToken, currency], { enabled: en });
  const notes = useFetch((s) => api.notifications({ limit: 10 }, s), [accessToken], { enabled: en, refreshMs: 15000 });
  const sessions = useFetch((s) => api.sessions(s), [], { refreshMs: 3000 });
  const reloadPF = () => {
    summary.reload();
    positions.reload();
  };
  useReloadOnEvents("portfolio", reloadPF);
  useReloadOnEvents("orders", reloadPF);
  const livePositions = useLivePositions(positions.data?.positions);
  const liveAccounts = useLiveAccountsSummary(summary.data?.accounts, livePositions);
  const { riskAlerts } = usePrivateEvents();

  return (
    <div className="grid min-h-full gap-px bg-line lg:grid-cols-[minmax(0,1fr)_340px]">
      <div className="grid gap-px bg-line grid-rows-[auto_minmax(320px,1fr)_auto]">
        <Pane title="Accounts">
          {!en ? (
            <RequireAuthNotice what="account equity" />
          ) : (
            <Async state={summary} isEmpty={() => !(liveAccounts ?? []).length} empty="No trading accounts">
              {() => (
                <DataTable
                  rows={liveAccounts}
                  rowKey={(a) => a.account_id}
                  columns={[
                    { key: "currency", label: "Ccy" },
                    {
                      key: "total_equity",
                      label: "Net equity",
                      align: "r",
                      render: (a) => `${CURRENCY_SYMBOL[a.currency] ?? ""}${formatDecimal(a.total_equity)}`,
                      sort: (a) => toBigInt(a.total_equity_minor),
                    },
                    {
                      key: "cash_available",
                      label: "Cash avail.",
                      align: "r",
                      render: (a) => formatDecimal(a.cash_available),
                      sort: (a) => toBigInt(a.cash_available_minor),
                    },
                    {
                      key: "cash_reserved",
                      label: "Reserved",
                      align: "r",
                      render: (a) => formatDecimal(a.cash_reserved),
                      sort: (a) => toBigInt(a.cash_reserved_minor),
                    },
                    {
                      key: "holdings_market_value",
                      label: "Holdings",
                      align: "r",
                      render: (a) => formatDecimal(a.holdings_market_value),
                      sort: (a) => toBigInt(a.holdings_market_minor),
                    },
                    {
                      key: "realized_pnl",
                      label: "Realized",
                      align: "r",
                      render: (a) => <Pnl value={a.realized_pnl} />,
                      sort: (a) => toBigInt(a.realized_pnl_minor),
                    },
                    {
                      key: "unrealized_pnl",
                      label: "Unrealized",
                      align: "r",
                      render: (a) => <Pnl value={a.unrealized_pnl} />,
                      sort: (a) => toBigInt(a.unrealized_pnl_minor),
                    },
                    { key: "open_positions_count", label: "Pos", align: "r" },
                  ]}
                />
              )}
            </Async>
          )}
        </Pane>
        <Pane
          title="Equity curve & cumulative return"
          right={<Seg label="Currency" options={["INR", "USD"] as const} value={currency} onChange={setCurrency} />}
          bodyClass="!overflow-hidden"
        >
          {!en ? (
            <RequireAuthNotice what="the equity curve" />
          ) : perf.data && !(perf.data.snapshots ?? []).length ? (
            <div className="p-3 text-fg-faint">
              No valuation snapshots yet. Capture one from{" "}
              <Link className="text-accent underline" href="/portfolio">
                Portfolio
              </Link>
              .
            </div>
          ) : perf.error && !perf.data ? (
            <ErrorState error={perf.error} onRetry={perf.reload} />
          ) : (
            <EquityCurve snapshots={perf.data?.snapshots ?? []} />
          )}
        </Pane>
        <Pane title="Recent notifications">
          {!en ? (
            <RequireAuthNotice what="notifications" />
          ) : (
            <Async state={notes} isEmpty={(d) => !(d.notifications ?? []).length} empty="No notifications yet">
              {(d) => (
                <DataTable
                  rows={d.notifications}
                  rowKey={(n) => n.id}
                  columns={[
                    { key: "created_at", label: "Time", render: (n) => <span className="font-mono text-fg-dim">{fmtTime(n.created_at, { date: true })}</span> },
                    { key: "title", label: "Title" },
                    { key: "channel", label: "Channel" },
                    { key: "delivery_status", label: "Delivery", render: (n) => statusBadge(n.delivery_status) },
                  ]}
                />
              )}
            </Async>
          )}
        </Pane>
      </div>
      <div className="grid gap-px bg-line grid-rows-[auto_auto_1fr]">
        <Pane title="Market sessions">
          <Async state={sessions} isEmpty={(d) => !(d.sessions ?? []).length} empty="No session data">
            {(d) => (
              <table className="tbl">
                <tbody>
                  {d.sessions.map((s) => (
                    <tr key={s.exchange_id}>
                      <td>{s.exchange_id}</td>
                      <td className="text-fg-dim">
                        {s.session_open}–{s.session_close}
                      </td>
                      <td className="r">{statusBadge(s.state)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </Async>
        </Pane>
        <Pane
          title="Top movers"
          right={
            <Link className="text-accent" href="/markets">
              All markets
            </Link>
          }
        >
          <Movers />
        </Pane>
        <Pane title={`Risk alerts (live, ${riskAlerts.length})`}>
          {en ? (
            riskAlerts.length ? (
              <ul className="divide-y divide-line">
                {riskAlerts.slice(0, 8).map((a, i) => (
                  <li key={a.event_id ?? i} className="px-2 py-1">
                    <span className="font-mono text-fg-dim">{fmtTime(a.timestamp)}</span>{" "}
                    {String(a.data?.message ?? a.data?.reason ?? a.data?.alert_type ?? "risk alert")}
                  </li>
                ))}
              </ul>
            ) : (
              <Empty>No alerts received this session</Empty>
            )
          ) : (
            <RequireAuthNotice what="risk alerts" />
          )}
        </Pane>
      </div>
    </div>
  );
}
