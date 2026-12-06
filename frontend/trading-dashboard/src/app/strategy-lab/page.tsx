"use client";
import { useState, type InputHTMLAttributes, type ReactNode } from "react";
import type { BacktestMetrics, BacktestRun, RegimeResponse, RiskMetricsResponse, StrategyComparison } from "@/types";
import { api } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useFetch } from "@/lib/hooks";
import { useInstruments } from "@/lib/instruments";
import { Async, DataTable, Empty, Pane, RequireAuthNotice, Seg, Toast, useToast } from "@/components/ui";
import { ComparisonChart, type ComparisonMetricConfig } from "@/components/charts";
import BacktestChart from "@/features/strategy/BacktestChart";

const INTERVALS = ["1m", "5m", "15m", "30m", "1h", "1d"] as const;

interface StrategyForm {
  name: string;
  strategy_type: "MA_CROSSOVER" | "RSI_MEAN_REVERSION";
  fast_period: string;
  slow_period: string;
  use_ema: boolean;
  rsi_period: string;
  rsi_oversold: string;
  rsi_overbought: string;
  initial_capital: string;
  position_size_pct: string;
  fee_bps: string;
  slippage_bps: string;
  stop_loss_pct: string;
  take_profit_pct: string;
  symbol: string;
  interval: string;
  limit: string;
}

const DEFAULTS: StrategyForm = {
  name: "",
  strategy_type: "MA_CROSSOVER",
  fast_period: "10",
  slow_period: "30",
  use_ema: false,
  rsi_period: "14",
  rsi_oversold: "30",
  rsi_overbought: "70",
  initial_capital: "100000",
  position_size_pct: "50",
  fee_bps: "5",
  slippage_bps: "2",
  stop_loss_pct: "0",
  take_profit_pct: "0",
  symbol: "",
  interval: "5m",
  limit: "500",
};

const NUM_FIELDS: Record<StrategyForm["strategy_type"], ReadonlyArray<readonly [keyof StrategyForm, string]>> = {
  MA_CROSSOVER: [
    ["fast_period", "Fast period"],
    ["slow_period", "Slow period"],
  ],
  RSI_MEAN_REVERSION: [
    ["rsi_period", "RSI period"],
    ["rsi_oversold", "Oversold"],
    ["rsi_overbought", "Overbought"],
  ],
};

const COMMON: ReadonlyArray<readonly [keyof StrategyForm, string]> = [
  ["initial_capital", "Initial capital"],
  ["position_size_pct", "Position size %"],
  ["fee_bps", "Fee (bps)"],
  ["slippage_bps", "Slippage (bps)"],
  ["stop_loss_pct", "Stop loss %"],
  ["take_profit_pct", "Take profit %"],
];

function buildPayload(f: StrategyForm): Record<string, unknown> {
  const n = (k: keyof StrategyForm) => Number(f[k]);
  const p: Record<string, unknown> = {
    strategy_type: f.strategy_type,
    initial_capital: n("initial_capital"),
    position_size_pct: n("position_size_pct"),
    fee_bps: n("fee_bps"),
    slippage_bps: n("slippage_bps"),
    stop_loss_pct: n("stop_loss_pct"),
    take_profit_pct: n("take_profit_pct"),
  };
  if (f.strategy_type === "MA_CROSSOVER") {
    Object.assign(p, { fast_period: n("fast_period"), slow_period: n("slow_period"), use_ema: f.use_ema });
  } else {
    Object.assign(p, { rsi_period: n("rsi_period"), rsi_oversold: n("rsi_oversold"), rsi_overbought: n("rsi_overbought") });
  }
  return p;
}

function validate(f: StrategyForm, needSymbol: boolean): Partial<Record<keyof StrategyForm, string>> {
  const e: Partial<Record<keyof StrategyForm, string>> = {};
  const pos = (k: keyof StrategyForm, label: string) => {
    const v = Number(f[k]);
    if (!Number.isFinite(v) || v <= 0) e[k] = `${label} must be > 0`;
  };
  const nonneg = (k: keyof StrategyForm, label: string) => {
    const v = Number(f[k]);
    if (!Number.isFinite(v) || v < 0) e[k] = `${label} must be ≥ 0`;
  };
  pos("initial_capital", "Capital");
  if (!(Number(f.position_size_pct) > 0 && Number(f.position_size_pct) <= 100)) e.position_size_pct = "Between 0 and 100";
  (["fee_bps", "slippage_bps", "stop_loss_pct", "take_profit_pct"] as const).forEach((k) => nonneg(k, "Value"));
  if (f.strategy_type === "MA_CROSSOVER") {
    pos("fast_period", "Fast");
    pos("slow_period", "Slow");
    if (!e.fast_period && !e.slow_period && Number(f.fast_period) >= Number(f.slow_period)) e.fast_period = "Fast must be < slow";
  } else {
    pos("rsi_period", "Period");
    if (!(Number(f.rsi_oversold) < Number(f.rsi_overbought))) e.rsi_oversold = "Oversold must be < overbought";
  }
  if (needSymbol && !f.symbol) e.symbol = "Pick a symbol";
  if (needSymbol && !(Number(f.limit) >= 2 && Number(f.limit) <= 5000)) e.limit = "2–5000 candles";
  return e;
}

function Metric({ k, v, tone }: { k: string; v: ReactNode; tone?: string }) {
  return (
    <div>
      <dt className="text-fg-faint text-[10.5px] uppercase tracking-wider">{k}</dt>
      <dd className={`num !text-left text-[13px] ${tone ?? ""}`}>{v}</dd>
    </div>
  );
}

const f2 = (v: number | null | undefined, suf = "") =>
  v === null || v === undefined || Number.isNaN(Number(v)) ? "—" : `${Number(v).toFixed(2)}${suf}`;
const tone = (v: number | null | undefined) => (Number(v) > 0 ? "up" : Number(v) < 0 ? "down" : "");

function Metrics({ m }: { m: BacktestMetrics }) {
  return (
    <dl className="grid grid-cols-2 gap-x-6 gap-y-1 p-2 sm:grid-cols-4 lg:grid-cols-6">
      <Metric k="Total return" v={f2(m.total_return_pct, "%")} tone={tone(m.total_return_pct)} />
      <Metric k="Annualised ret." v={f2(m.annualized_return_pct, "%")} tone={tone(m.annualized_return_pct)} />
      <Metric k="Sharpe" v={f2(m.sharpe_ratio)} />
      <Metric k="Sortino" v={f2(m.sortino_ratio)} />
      <Metric k="VaR 95%" v={f2(m.value_at_risk_95_pct, "%")} />
      <Metric k="Max drawdown" v={f2(m.max_drawdown_pct, "%")} tone="down" />
      <Metric k="Win rate" v={f2(m.win_rate_pct, "%")} />
      <Metric k="Profit factor" v={f2(m.profit_factor)} />
      <Metric k="Trades" v={m.total_trades ?? "—"} />
      <Metric k="Wins / losses" v={`${m.winning_trades ?? 0} / ${m.losing_trades ?? 0}`} />
      <Metric k="Final equity" v={f2(m.final_equity)} />
      <Metric k="Ann. volatility" v={f2(m.annualized_volatility_pct, "%")} />
    </dl>
  );
}

function BacktestTab({
  form,
  setForm,
  errors,
  setErrors,
  toast,
}: {
  form: StrategyForm;
  setForm: React.Dispatch<React.SetStateAction<StrategyForm>>;
  errors: Partial<Record<keyof StrategyForm, string>>;
  setErrors: React.Dispatch<React.SetStateAction<Partial<Record<keyof StrategyForm, string>>>>;
  toast: (text: string, kind?: "ok" | "error") => void;
}) {
  const { list } = useInstruments();
  const strategies = useFetch((s) => api.strategies(50, s), []);
  const [run, setRun] = useState<BacktestRun | null>(null);
  const [busy, setBusy] = useState<"save" | "run" | null>(null);
  const set = (k: keyof StrategyForm) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => {
    const val = e.target instanceof HTMLInputElement && e.target.type === "checkbox" ? e.target.checked : e.target.value;
    setForm((f) => ({ ...f, [k]: val }));
  };

  function loadStrategy(id: string) {
    const s = (strategies.data?.strategies ?? []).find((x) => x.strategy_id === id);
    if (!s) return;
    const p = s.parameters ?? {};
    setForm((f) => ({
      ...f,
      name: s.name,
      strategy_type: (s.strategy_type as StrategyForm["strategy_type"]) || "MA_CROSSOVER",
      ...Object.fromEntries(
        Object.entries(p)
          .filter(([k]) => k in DEFAULTS)
          .map(([k, v]) => [k, typeof v === "boolean" ? v : String(v)]),
      ),
    }));
  }

  async function save() {
    const e = validate(form, false);
    if (!form.name.trim()) e.name = "Name is required";
    setErrors(e);
    if (Object.keys(e).length) return;
    setBusy("save");
    try {
      const r = await api.createStrategy({ name: form.name.trim(), ...buildPayload(form) });
      toast(`Saved strategy ${r.name}`);
      strategies.reload();
    } catch (err: unknown) {
      toast((err as Error)?.message ?? "Save failed", "error");
    } finally {
      setBusy(null);
    }
  }

  async function runBt() {
    const e = validate(form, true);
    setErrors(e);
    if (Object.keys(e).length) return;
    const inst = list.find((i) => i.symbol === form.symbol);
    setBusy("run");
    try {
      const r = await api.runBacktest({
        symbol: form.symbol,
        exchange_id: inst?.exchange_id,
        interval: form.interval,
        limit: Number(form.limit),
        ...buildPayload(form),
      });
      setRun(r);
      toast(`Backtest ${r.run_id} ${r.status ?? "done"}`);
    } catch (err: unknown) {
      toast((err as Error)?.message ?? "Backtest failed", "error");
    } finally {
      setBusy(null);
    }
  }

  const inp = (k: keyof StrategyForm, label: string, extra: InputHTMLAttributes<HTMLInputElement> = {}) => (
    <div key={String(k)}>
      <label className="lbl" htmlFor={`sl-${k}`}>
        {label}
      </label>
      <input
        id={`sl-${k}`}
        className="field num !text-left"
        inputMode="decimal"
        value={String(form[k])}
        onChange={set(k)}
        aria-invalid={!!errors[k]}
        {...extra}
      />
      {errors[k] && <p className="mt-0.5 text-down">{errors[k]}</p>}
    </div>
  );
  const m = run?.metrics;
  return (
    <div className="grid flex-1 gap-px bg-line xl:grid-cols-[320px_minmax(0,1fr)]">
      <Pane title="Strategy configuration">
        <div className="flex flex-col gap-2 p-2">
          <div>
            <label className="lbl" htmlFor="sl-saved">
              Saved strategies
            </label>
            <select id="sl-saved" className="field" defaultValue="" onChange={(e) => loadStrategy(e.target.value)}>
              <option value="">
                {strategies.loading ? "Loading…" : (strategies.data?.strategies ?? []).length ? "Load saved…" : "None saved yet"}
              </option>
              {(strategies.data?.strategies ?? []).map((s) => (
                <option key={s.strategy_id} value={s.strategy_id}>
                  {s.name} · {s.strategy_type}
                </option>
              ))}
            </select>
          </div>
          {inp("name", "Strategy name", { inputMode: "text", className: "field" })}
          <div>
            <label className="lbl" htmlFor="sl-type">
              Strategy type
            </label>
            <select id="sl-type" className="field" value={form.strategy_type} onChange={set("strategy_type")}>
              <option>MA_CROSSOVER</option>
              <option>RSI_MEAN_REVERSION</option>
            </select>
          </div>
          <div className="grid grid-cols-2 gap-2">
            {NUM_FIELDS[form.strategy_type].map(([k, l]) => inp(k, l))}
            {form.strategy_type === "MA_CROSSOVER" && (
              <label className="col-span-2 flex items-center gap-2">
                <input type="checkbox" checked={form.use_ema} onChange={set("use_ema")} /> Use EMA instead of SMA
              </label>
            )}
            {COMMON.slice(0, 2).map(([k, l]) => inp(k, l))}
          </div>
          <details className="border border-line" open={COMMON.slice(2).some(([k]) => !!errors[k])}>
            <summary className="cursor-pointer select-none px-2 py-1 text-fg-dim hover:text-fg">Advanced: costs and risk limits</summary>
            <div className="grid grid-cols-2 gap-2 p-2">{COMMON.slice(2).map(([k, l]) => inp(k, l))}</div>
          </details>
          <hr className="border-line" />
          <div>
            <label className="lbl" htmlFor="sl-symbol">
              Symbol
            </label>
            <select id="sl-symbol" className="field" value={form.symbol} onChange={set("symbol")} aria-invalid={!!errors.symbol}>
              <option value="">Select…</option>
              {list.map((i) => (
                <option key={i.id} value={i.symbol}>
                  {i.symbol} ({i.exchange_id})
                </option>
              ))}
            </select>
            {errors.symbol && <p className="mt-0.5 text-down">{errors.symbol}</p>}
          </div>
          <div className="grid grid-cols-2 gap-2">
            <div>
              <label className="lbl" htmlFor="sl-int">
                Interval
              </label>
              <select id="sl-int" className="field" value={form.interval} onChange={set("interval")}>
                {INTERVALS.map((i) => (
                  <option key={i}>{i}</option>
                ))}
              </select>
            </div>
            {inp("limit", "Candles")}
          </div>
          <div className="flex gap-2">
            <button type="button" className="btn" disabled={!!busy} onClick={() => void save()}>
              {busy === "save" ? "Saving…" : "Save strategy"}
            </button>
            <button type="button" className="btn btn-primary" disabled={!!busy} onClick={() => void runBt()}>
              {busy === "run" ? "Running…" : "Run backtest"}
            </button>
          </div>
        </div>
      </Pane>
      <div className="grid gap-px bg-line content-start">
        {!run ? (
          <Pane title="Backtest result">
            <Empty>Configure a strategy and run a backtest. Results are deterministic and stored in MongoDB by the analytics service.</Empty>
          </Pane>
        ) : (
          <>
            <Pane title={`Metrics · ${run.symbol} · ${run.strategy_type} · ${run.run_id}`}>
              {m ? <Metrics m={{ ...m, total_trades: m.total_trades }} /> : <Empty>No metrics returned</Empty>}
            </Pane>
            <Pane title="Equity curve & underwater drawdown" className="h-[380px]" bodyClass="!overflow-hidden">
              {(run.equity_curve ?? []).length ? <BacktestChart curve={run.equity_curve!} /> : <Empty>No equity curve in result</Empty>}
            </Pane>
            <Pane title={`Simulated trades (${(run.trades ?? []).length})`} bodyClass="max-h-[320px]">
              <DataTable
                rows={(run.trades ?? []).map((t, i) => ({ ...t, id: i }))}
                rowKey={(t) => t.id}
                empty="This run produced no trades"
                columns={[
                  { key: "entry_time", label: "Entry", render: (t) => <span className="font-mono text-fg-dim">{t.entry_time}</span> },
                  { key: "exit_time", label: "Exit", render: (t) => <span className="font-mono text-fg-dim">{t.exit_time}</span> },
                  { key: "side", label: "Side" },
                  { key: "quantity", label: "Qty", align: "r", render: (t) => f2(t.quantity) },
                  { key: "entry_price", label: "Entry px", align: "r", render: (t) => f2(t.entry_price) },
                  { key: "exit_price", label: "Exit px", align: "r", render: (t) => f2(t.exit_price) },
                  { key: "pnl", label: "P&L", align: "r", render: (t) => <span className={tone(t.pnl)}>{f2(t.pnl)}</span> },
                  { key: "return_pct", label: "Ret %", align: "r", render: (t) => <span className={tone(t.return_pct)}>{f2(t.return_pct)}</span> },
                  { key: "exit_reason", label: "Reason" },
                ]}
              />
            </Pane>
          </>
        )}
      </div>
    </div>
  );
}

const CMP_METRICS: ComparisonMetricConfig[] = [
  { key: "sharpe_ratio", label: "Sharpe", higherIsBetter: true },
  { key: "total_return_pct", label: "Return %", higherIsBetter: true },
  { key: "max_drawdown_pct", label: "Max drawdown %", higherIsBetter: false },
];

function CompareTab({ toast }: { toast: (text: string, kind?: "ok" | "error") => void }) {
  const runs = useFetch((s) => api.backtests(50, s), []);
  const past = useFetch((s) => api.comparisons(10, s), []);
  const [sel, setSel] = useState<string[]>([]);
  const [result, setResult] = useState<StrategyComparison | null>(null);
  const [busy, setBusy] = useState(false);
  const rows = runs.data?.backtests ?? [];
  const toggle = (id: string) => setSel((s) => (s.includes(id) ? s.filter((x) => x !== id) : [...s, id]));
  async function compare() {
    setBusy(true);
    try {
      setResult(await api.compare(sel));
      past.reload();
    } catch (e: unknown) {
      toast((e as Error)?.message ?? "Compare failed", "error");
    } finally {
      setBusy(false);
    }
  }
  const ranked = result?.ranked_entries ?? [];
  const label = (e: { symbol: string; strategy_id: string; rank_by_sharpe: number }) =>
    `${e.symbol} ${e.strategy_id?.slice(-6) ?? ""} #${e.rank_by_sharpe}`;
  return (
    <div className="grid gap-px bg-line xl:grid-cols-[minmax(0,1fr)_minmax(0,1fr)]">
      <Pane
        title="Completed runs"
        right={
          <button type="button" className="btn btn-primary !h-5" disabled={sel.length < 2 || busy} onClick={() => void compare()}>
            {busy ? "Comparing…" : `Compare (${sel.length})`}
          </button>
        }
      >
        <Async state={runs} isEmpty={() => !rows.length} empty="No backtest runs yet — run one on the Backtest tab.">
          {() => (
            <DataTable
              rows={rows}
              rowKey={(r) => r.run_id}
              columns={[
                {
                  key: "sel",
                  label: "",
                  sortable: false,
                  render: (r) => <input type="checkbox" aria-label={`Select ${r.run_id}`} checked={sel.includes(r.run_id)} onChange={() => toggle(r.run_id)} />,
                },
                { key: "symbol", label: "Symbol", render: (r) => <span className="font-mono">{r.symbol}</span> },
                { key: "strategy_type", label: "Strategy" },
                { key: "sharpe", label: "Sharpe", align: "r", render: (r) => f2(r.metrics?.sharpe_ratio), sort: (r) => r.metrics?.sharpe_ratio ?? 0 },
                {
                  key: "ret",
                  label: "Return %",
                  align: "r",
                  render: (r) => <span className={tone(r.metrics?.total_return_pct)}>{f2(r.metrics?.total_return_pct)}</span>,
                  sort: (r) => r.metrics?.total_return_pct ?? 0,
                },
                { key: "dd", label: "Max DD %", align: "r", render: (r) => f2(r.metrics?.max_drawdown_pct), sort: (r) => r.metrics?.max_drawdown_pct ?? 0 },
                { key: "run_id", label: "Run", render: (r) => <span className="font-mono text-fg-faint">{r.run_id}</span> },
              ]}
            />
          )}
        </Async>
      </Pane>
      <div className="grid gap-px bg-line content-start">
        <Pane title="Sharpe-ranked comparison">
          {!result ? (
            <Empty>Select two or more runs and compare.</Empty>
          ) : (
            <div className="p-2">
              <p className="mb-2 text-fg-dim">
                Best run: <span className="font-mono text-fg">{result.best_run_id}</span>
              </p>
              <ComparisonChart
                entries={ranked.map((e) => ({ ...e, label: label(e) } as unknown as Record<string, unknown>))}
                metrics={CMP_METRICS}
              />
              <DataTable
                rows={ranked}
                rowKey={(e) => e.run_id}
                initialSort={{ key: "rank_by_sharpe", dir: "asc" }}
                columns={[
                  { key: "rank_by_sharpe", label: "#", align: "r" },
                  { key: "symbol", label: "Symbol", render: (e) => <span className="font-mono">{e.symbol}</span> },
                  { key: "strategy_id", label: "Strategy", render: (e) => <span className="font-mono text-fg-dim">{e.strategy_id}</span> },
                  { key: "sharpe_ratio", label: "Sharpe", align: "r", render: (e) => f2(e.sharpe_ratio) },
                  { key: "total_return_pct", label: "Return %", align: "r", render: (e) => f2(e.total_return_pct) },
                  { key: "max_drawdown_pct", label: "Max DD %", align: "r", render: (e) => f2(e.max_drawdown_pct) },
                  { key: "win_rate_pct", label: "Win %", align: "r", render: (e) => f2(e.win_rate_pct) },
                ]}
              />
            </div>
          )}
        </Pane>
        <Pane title="Previous comparisons">
          <Async state={past} isEmpty={(d) => !(d.comparisons ?? []).length} empty="No saved comparisons">
            {(d) => (
              <ul className="divide-y divide-line">
                {d.comparisons.map((c) => (
                  <li key={c.comparison_id} className="px-2 py-1 font-mono text-fg-dim">
                    {c.comparison_id} · best {c.best_run_id}
                  </li>
                ))}
              </ul>
            )}
          </Async>
        </Pane>
      </div>
    </div>
  );
}

function DiagnosticsTab({ toast }: { toast: (text: string, kind?: "ok" | "error") => void }) {
  const { list } = useInstruments();
  const [f, setF] = useState({ symbol: "", interval: "5m", limit: "250" });
  const [res, setRes] = useState<{ regime: RegimeResponse; risk: RiskMetricsResponse } | null>(null);
  const [busy, setBusy] = useState(false);
  async function go() {
    if (!f.symbol) return toast("Pick a symbol", "error");
    const body = { symbol: f.symbol, interval: f.interval, limit: Number(f.limit) };
    setBusy(true);
    try {
      const [regime, risk] = await Promise.all([api.regime(body), api.risk(body)]);
      setRes({ regime, risk });
    } catch (e: unknown) {
      toast((e as Error)?.message ?? "Diagnostics failed", "error");
    } finally {
      setBusy(false);
    }
  }
  const r = res?.regime;
  const k = res?.risk;
  return (
    <div className="grid gap-px bg-line">
      <div className="flex flex-wrap items-end gap-2 bg-surface p-2">
        <div>
          <label className="lbl" htmlFor="dg-sym">
            Symbol
          </label>
          <select id="dg-sym" className="field !w-44" value={f.symbol} onChange={(e) => setF({ ...f, symbol: e.target.value })}>
            <option value="">Select…</option>
            {list.map((i) => (
              <option key={i.id} value={i.symbol}>
                {i.symbol}
              </option>
            ))}
          </select>
        </div>
        <div>
          <label className="lbl" htmlFor="dg-int">
            Interval
          </label>
          <select id="dg-int" className="field !w-24" value={f.interval} onChange={(e) => setF({ ...f, interval: e.target.value })}>
            {INTERVALS.map((i) => (
              <option key={i}>{i}</option>
            ))}
          </select>
        </div>
        <div>
          <label className="lbl" htmlFor="dg-lim">
            Candles
          </label>
          <input id="dg-lim" className="field !w-24 num" value={f.limit} onChange={(e) => setF({ ...f, limit: e.target.value })} />
        </div>
        <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void go()}>
          {busy ? "Analysing…" : "Analyse"}
        </button>
      </div>
      {!res || !r || !k ? (
        <Pane title="Diagnostics">
          <Empty>Run market-regime and risk diagnostics on recent candles (C++ analytics service).</Empty>
        </Pane>
      ) : (
        <div className="grid gap-px bg-line lg:grid-cols-2">
          <Pane title="Market regime">
            <dl className="grid grid-cols-2 gap-x-6 gap-y-1 p-2 sm:grid-cols-3">
              <Metric k="Regime" v={r.regime} />
              <Metric k="Trend" v={r.trend} />
              <Metric k="Observations" v={r.observations} />
              <Metric k="Drift (ann.)" v={f2(r.drift_annualized_pct, "%")} tone={tone(r.drift_annualized_pct)} />
              <Metric k="Volatility (ann.)" v={f2(r.volatility_annualized_pct, "%")} />
              <Metric k="Slope / bar" v={f2(r.slope_per_bar)} />
              <Metric k="Recent drawdown" v={f2(r.recent_drawdown_pct, "%")} tone="down" />
            </dl>
          </Pane>
          <Pane title="Risk metrics">
            <dl className="grid grid-cols-2 gap-x-6 gap-y-1 p-2 sm:grid-cols-3">
              <Metric k="Total return" v={f2(k.total_return_pct, "%")} tone={tone(k.total_return_pct)} />
              <Metric k="Ann. return" v={f2(k.annualized_return_pct, "%")} />
              <Metric k="Ann. volatility" v={f2(k.annualized_volatility_pct, "%")} />
              <Metric k="Sharpe" v={f2(k.sharpe_ratio)} />
              <Metric k="Sortino" v={f2(k.sortino_ratio)} />
              <Metric k="Max drawdown" v={f2(k.max_drawdown_pct, "%")} tone="down" />
              <Metric k={`VaR ${Math.round((k.confidence_level ?? 0.95) * 100)}%`} v={f2(k.value_at_risk_pct, "%")} />
              {k.volume_statistics && <Metric k="VWAP" v={f2(k.volume_statistics.vwap)} />}
              {k.volume_statistics && <Metric k="Total volume" v={Number(k.volume_statistics.total_volume).toLocaleString("en-US")} />}
            </dl>
          </Pane>
        </div>
      )}
    </div>
  );
}

interface ScenarioFormState {
  name: string;
  regime: string;
  symbol: string;
  drift_annualized_pct: string;
  volatility_annualized_pct: string;
  shock_pct: string;
  description: string;
}

function ScenariosTab({ toast }: { toast: (text: string, kind?: "ok" | "error") => void }) {
  const { list } = useInstruments();
  const scen = useFetch((s) => api.scenarios(50, s), []);
  const reports = useFetch((s) => api.reports(50, s), []);
  const [f, setF] = useState<ScenarioFormState>({
    name: "",
    regime: "BEAR",
    symbol: "",
    drift_annualized_pct: "-20",
    volatility_annualized_pct: "35",
    shock_pct: "-5",
    description: "",
  });
  const [errors, setErrors] = useState<Partial<Record<keyof ScenarioFormState, string>>>({});
  const set = (k: keyof ScenarioFormState) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) =>
    setF((s) => ({ ...s, [k]: e.target.value }));

  async function create(e: React.FormEvent) {
    e.preventDefault();
    const er: Partial<Record<keyof ScenarioFormState, string>> = {};
    if (!f.name.trim()) er.name = "Name is required";
    (["drift_annualized_pct", "volatility_annualized_pct", "shock_pct"] as const).forEach((k) => {
      if (!Number.isFinite(Number(f[k])) || f[k] === "") er[k] = "Number required";
    });
    if (Number(f.volatility_annualized_pct) < 0) er.volatility_annualized_pct = "Must be ≥ 0";
    setErrors(er);
    if (Object.keys(er).length) return;
    try {
      await api.createScenario({
        ...f,
        name: f.name.trim(),
        drift_annualized_pct: Number(f.drift_annualized_pct),
        volatility_annualized_pct: Number(f.volatility_annualized_pct),
        shock_pct: Number(f.shock_pct),
      });
      toast("Scenario saved");
      setF((s) => ({ ...s, name: "", description: "" }));
      scen.reload();
    } catch (err: unknown) {
      toast((err as Error)?.message ?? "Scenario failed", "error");
    }
  }

  const inp = (k: keyof ScenarioFormState, l: string) => (
    <div key={k}>
      <label className="lbl" htmlFor={`sc-${k}`}>
        {l}
      </label>
      <input id={`sc-${k}`} className="field" value={f[k]} onChange={set(k)} aria-invalid={!!errors[k]} />
      {errors[k] && <p className="mt-0.5 text-down">{errors[k]}</p>}
    </div>
  );
  return (
    <div className="grid gap-px bg-line xl:grid-cols-[320px_minmax(0,1fr)]">
      <Pane title="New stress scenario">
        <form className="flex flex-col gap-2 p-2" onSubmit={create} noValidate>
          {inp("name", "Name")}
          <div>
            <label className="lbl" htmlFor="sc-regime">
              Regime
            </label>
            <select id="sc-regime" className="field" value={f.regime} onChange={set("regime")}>
              {["BULL", "BEAR", "CRASH", "HIGH_VOLATILITY", "NORMAL"].map((r) => (
                <option key={r}>{r}</option>
              ))}
            </select>
          </div>
          <div>
            <label className="lbl" htmlFor="sc-symbol">
              Symbol (optional)
            </label>
            <select id="sc-symbol" className="field" value={f.symbol} onChange={set("symbol")}>
              <option value="">All</option>
              {list.map((i) => (
                <option key={i.id}>{i.symbol}</option>
              ))}
            </select>
          </div>
          {inp("drift_annualized_pct", "Drift % (annualised)")}
          {inp("volatility_annualized_pct", "Volatility % (annualised)")}
          {inp("shock_pct", "Shock %")}
          {inp("description", "Description")}
          <button className="btn btn-primary" type="submit">
            Save scenario
          </button>
        </form>
      </Pane>
      <div className="grid gap-px bg-line content-start">
        <Pane title="Scenarios">
          <Async state={scen} isEmpty={(d) => !(d.scenarios ?? []).length} empty="No scenarios saved">
            {(d) => (
              <DataTable
                rows={d.scenarios}
                rowKey={(s) => s.scenario_id}
                columns={[
                  { key: "name", label: "Name" },
                  { key: "regime", label: "Regime" },
                  { key: "symbol", label: "Symbol", render: (s) => s.symbol || "ALL" },
                  { key: "drift_annualized_pct", label: "Drift %", align: "r", render: (s) => f2(s.drift_annualized_pct) },
                  { key: "volatility_annualized_pct", label: "Vol %", align: "r", render: (s) => f2(s.volatility_annualized_pct) },
                  { key: "shock_pct", label: "Shock %", align: "r", render: (s) => f2(s.shock_pct) },
                ]}
              />
            )}
          </Async>
        </Pane>
        <Pane title="Generated reports">
          <Async state={reports} isEmpty={(d) => !(d.reports ?? []).length} empty="No reports yet — each backtest records a summary.">
            {(d) => (
              <DataTable
                rows={d.reports}
                rowKey={(r) => r.report_id}
                columns={[
                  { key: "report_type", label: "Type" },
                  { key: "report_id", label: "Report", render: (r) => <span className="font-mono text-fg-dim">{r.report_id}</span> },
                  { key: "sym", label: "Symbol", render: (r) => r.summary?.symbol ?? "—" },
                  { key: "ret", label: "Return %", align: "r", render: (r) => f2(r.summary?.total_return_pct) },
                  { key: "sh", label: "Sharpe", align: "r", render: (r) => f2(r.summary?.sharpe_ratio) },
                  { key: "tr", label: "Trades", align: "r", render: (r) => r.summary?.total_trades ?? "—" },
                ]}
              />
            )}
          </Async>
        </Pane>
      </div>
    </div>
  );
}

export default function StrategyLabPage() {
  const { accessToken } = useAuth();
  const [tab, setTab] = useState<"backtest" | "compare" | "diag" | "scen">("backtest");
  const [form, setForm] = useState<StrategyForm>(DEFAULTS);
  const [errors, setErrors] = useState<Partial<Record<keyof StrategyForm, string>>>({});
  const [toast, show] = useToast();
  if (!accessToken) return <RequireAuthNotice what="Strategy Lab" />;
  return (
    <div className="flex min-h-full flex-col gap-px bg-line">
      <div className="flex items-center gap-2 bg-surface px-2 py-1">
        <Seg
          label="Strategy Lab section"
          options={
            [
              { value: "backtest", label: "Backtest" },
              { value: "compare", label: "Compare" },
              { value: "diag", label: "Regime & risk" },
              { value: "scen", label: "Scenarios & reports" },
            ] as const
          }
          value={tab}
          onChange={setTab}
        />
        <div className="ml-auto">
          <Toast toast={toast} />
        </div>
      </div>
      {tab === "backtest" && <BacktestTab form={form} setForm={setForm} errors={errors} setErrors={setErrors} toast={show} />}
      {tab === "compare" && <CompareTab toast={show} />}
      {tab === "diag" && <DiagnosticsTab toast={show} />}
      {tab === "scen" && <ScenariosTab toast={show} />}
    </div>
  );
}
