"use client";
import { useMemo, useState } from "react";
import type { ReconciliationReport } from "@/types";
import { api } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useFetch, useLiveAccountsSummary, useLivePositions, useReloadOnEvents } from "@/lib/hooks";
import { CURRENCY_SYMBOL, formatDecimal, toBigInt } from "@/lib/money";
import { ActionButton, Async, DataTable, ErrorState, Pane, Pnl, RequireAuthNotice, Seg, Toast, fmtTime, statusBadge, useToast } from "@/components/ui";
import EquityCurve from "@/features/portfolio/EquityCurve";

export default function PortfolioPage() {
  const { accessToken } = useAuth();
  const en = !!accessToken;
  const [currency, setCurrency] = useState<"INR" | "USD">("INR");
  const [toast, show] = useToast();
  const [recon, setRecon] = useState<ReconciliationReport | null>(null);
  const [busy, setBusy] = useState<"snap" | "recon" | null>(null);

  const summary = useFetch((s) => api.portfolioSummary(s), [accessToken], { enabled: en, refreshMs: 2500 });
  const positions = useFetch((s) => api.positions(s), [accessToken], { enabled: en, refreshMs: 2500 });
  const trades = useFetch((s) => api.trades({ limit: 100 }, s), [accessToken], { enabled: en, refreshMs: 3000 });
  const perf = useFetch((s) => api.performance({ currency, limit: 500 }, s), [accessToken, currency], { enabled: en, refreshMs: 10000 });
  const reloadAll = () => [summary, positions, trades].forEach((q) => q.reload());
  useReloadOnEvents("portfolio", reloadAll);
  useReloadOnEvents("orders", reloadAll);

  const liveAllPositions = useLivePositions(positions.data?.positions);
  const liveAccounts = useLiveAccountsSummary(summary.data?.accounts, liveAllPositions);
  const acct = liveAccounts.find((a) => a.currency === currency);
  const sym = CURRENCY_SYMBOL[currency] ?? "";
  const posRows = useMemo(() => liveAllPositions.filter((p) => p.currency === currency), [liveAllPositions, currency]);
  const tradeRows = useMemo(() => (trades.data?.trades ?? []).filter((t) => t.currency === currency), [trades.data, currency]);

  async function run(kind: "snap" | "recon") {
    setBusy(kind);
    try {
      if (kind === "snap") {
        const r = await api.captureSnapshot();
        show(`Captured ${r.snapshots_created} snapshot(s)`);
        perf.reload();
      } else {
        const r = await api.reconcile();
        setRecon(r);
        show(`Reconciliation ${r.status}: ${r.discrepancy_count} discrepancies, ${r.repaired_count} repaired`, r.discrepancy_count ? "error" : "ok");
        reloadAll();
      }
    } catch (e: unknown) {
      show((e as Error)?.message ?? "Operation failed", "error");
    } finally {
      setBusy(null);
    }
  }

  if (!en) return <RequireAuthNotice what="the portfolio" />;
  return (
    <div className="flex min-h-full flex-col gap-px bg-line">
      <div className="flex flex-wrap items-center gap-2 bg-surface px-2 py-1">
        <Seg label="Currency" options={["INR", "USD"] as const} value={currency} onChange={setCurrency} />
        <ActionButton type="button" variant="primary" loading={busy === "snap"} disabled={!!busy} onClick={() => void run("snap")}>
          {busy === "snap" ? "Capturing…" : "Capture snapshot"}
        </ActionButton>
        <ActionButton type="button" loading={busy === "recon"} disabled={!!busy} onClick={() => void run("recon")}>
          {busy === "recon" ? "Reconciling…" : "Reconcile"}
        </ActionButton>
        <span className="inline-flex items-center gap-1.5 text-[11px] text-up">
          <span className="inline-block h-1.5 w-1.5 bg-up dot-live" aria-hidden="true" />
          Live mark-to-market
        </span>
        <div className="ml-auto">
          <Toast toast={toast} />
        </div>
      </div>

      <Pane title={`Account · ${currency}`}>
        <Async state={summary} isEmpty={() => !acct} empty={`No ${currency} account found`}>
          {() =>
            acct && (
              <dl className="grid grid-cols-2 gap-x-6 gap-y-1 p-2 sm:grid-cols-4 lg:grid-cols-8">
                {(
                  [
                    ["Total equity", acct.total_equity],
                    ["Cash total", acct.cash_total],
                    ["Cash available", acct.cash_available],
                    ["Cash reserved", acct.cash_reserved],
                    ["Holdings value", acct.holdings_market_value],
                    ["Cost basis", acct.total_cost_basis],
                  ] as const
                ).map(([k, v]) => (
                  <div key={k}>
                    <dt className="text-fg-faint text-[10.5px] uppercase tracking-wider">{k}</dt>
                    <dd className="num !text-left text-[13px]">
                      {sym}
                      {formatDecimal(v)}
                    </dd>
                  </div>
                ))}
                <div>
                  <dt className="text-fg-faint text-[10.5px] uppercase tracking-wider">Realized P&amp;L</dt>
                  <dd className="text-[13px]">
                    <Pnl value={acct.realized_pnl} />
                  </dd>
                </div>
                <div>
                  <dt className="text-fg-faint text-[10.5px] uppercase tracking-wider">Unrealized P&amp;L</dt>
                  <dd className="text-[13px]">
                    <Pnl value={acct.unrealized_pnl} />
                  </dd>
                </div>
              </dl>
            )
          }
        </Async>
      </Pane>

      {recon && (
        <Pane
          title="Last reconciliation"
          right={
            <button type="button" className="btn !h-5" onClick={() => setRecon(null)}>
              Dismiss
            </button>
          }
        >
          <div className="p-2 font-mono text-[11.5px]">
            run {recon.run_id} · {statusBadge(recon.status)} · trades {recon.checked_trades} · positions {recon.checked_positions} · orders{" "}
            {recon.checked_orders} · discrepancies {recon.discrepancy_count} · repaired {recon.repaired_count}
            {recon.details != null && (
              <pre className="mt-1 max-h-32 overflow-auto text-fg-dim">
                {typeof recon.details === "string" ? recon.details : JSON.stringify(recon.details, null, 1)}
              </pre>
            )}
          </div>
        </Pane>
      )}

      <Pane title="Equity curve & cumulative return" bodyClass="!overflow-hidden" className="h-[340px]">
        {perf.error && !perf.data ? (
          <ErrorState error={perf.error} onRetry={perf.reload} />
        ) : perf.data && !(perf.data.snapshots ?? []).length ? (
          <div className="p-3 text-fg-faint">No snapshots yet for {currency}. Use “Capture snapshot” to record valuation points.</div>
        ) : (
          <EquityCurve snapshots={perf.data?.snapshots ?? []} />
        )}
      </Pane>

      <div className="grid flex-1 gap-px bg-line xl:grid-cols-2">
        <Pane title={`Holdings (${posRows.length})`}>
          <Async state={positions} isEmpty={() => !posRows.length} empty="No holdings">
            {() => (
              <DataTable
                rows={posRows}
                rowKey={(p) => p.instrument_id}
                columns={[
                  { key: "symbol", label: "Symbol", render: (p) => <span className="font-mono">{p.symbol}</span> },
                  { key: "total_quantity", label: "Qty", align: "r" },
                  { key: "available_quantity", label: "Avail", align: "r" },
                  { key: "avg_cost", label: "Avg cost", align: "r", render: (p) => formatDecimal(p.avg_cost), sort: (p) => toBigInt(p.avg_cost_minor) },
                  {
                    key: "market_price",
                    label: "Mark",
                    align: "r",
                    render: (p) => formatDecimal(p.market_price),
                    sort: (p) => toBigInt(p.market_price_minor),
                  },
                  {
                    key: "market_value",
                    label: "Value",
                    align: "r",
                    render: (p) => formatDecimal(p.market_value),
                    sort: (p) => toBigInt(p.market_value_minor),
                  },
                  { key: "realized_pnl", label: "Realized", align: "r", render: (p) => <Pnl value={p.realized_pnl} />, sort: (p) => toBigInt(p.realized_pnl_minor) },
                  {
                    key: "unrealized_pnl",
                    label: "Unrealized",
                    align: "r",
                    render: (p) => <Pnl value={p.unrealized_pnl} />,
                    sort: (p) => toBigInt(p.unrealized_pnl_minor),
                  },
                ]}
              />
            )}
          </Async>
        </Pane>
        <Pane title={`Settled trades (${trades.data?.total ?? tradeRows.length})`}>
          <Async state={trades} isEmpty={() => !tradeRows.length} empty="No trades yet">
            {() => (
              <DataTable
                rows={tradeRows}
                rowKey={(t) => t.trade_id}
                initialSort={{ key: "executed_at", dir: "desc" }}
                columns={[
                  { key: "executed_at", label: "Executed", render: (t) => <span className="font-mono text-fg-dim">{fmtTime(t.executed_at, { date: true })}</span> },
                  { key: "symbol", label: "Symbol", render: (t) => <span className="font-mono">{t.symbol}</span> },
                  { key: "side", label: "Side", render: (t) => <span className={t.side === "BUY" ? "up" : "down"}>{t.side}</span> },
                  { key: "quantity", label: "Qty", align: "r" },
                  { key: "price", label: "Price", align: "r", render: (t) => formatDecimal(t.price), sort: (t) => toBigInt(t.price_minor) },
                  { key: "notional", label: "Notional", align: "r", render: (t) => formatDecimal(t.notional), sort: (t) => toBigInt(t.notional_minor) },
                  { key: "realized_pnl", label: "Realized", align: "r", render: (t) => <Pnl value={t.realized_pnl} />, sort: (t) => toBigInt(t.realized_pnl_minor) },
                  { key: "settlement_status", label: "Settle", render: (t) => statusBadge(t.settlement_status) },
                ]}
              />
            )}
          </Async>
        </Pane>
      </div>
    </div>
  );
}
