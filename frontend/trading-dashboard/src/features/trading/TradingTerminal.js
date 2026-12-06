"use client";
import { useRouter, useSearchParams } from "next/navigation";
import { useCallback, useEffect, useMemo, useState } from "react";
import { api } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useFetch, useMarketSubscription, usePrivateEvents, useQuote, useReloadOnEvents, useTape } from "@/lib/hooks";
import { useInstruments } from "@/lib/instruments";
import { formatDecimal, minorToDecimal, toBigInt } from "@/lib/money";
import { DataTable, Pane, Pnl, PriceCell, RequireAuthNotice, Seg, Toast, fmtTime, useToast } from "@/components/ui";
import OrdersTable, { TERMINAL } from "@/features/orders/OrdersTable";
import CandleChart from "./CandleChart";
import DepthLadder from "./DepthLadder";
import OrderTicket from "./OrderTicket";

const INTERVALS = ["1m", "5m", "15m", "30m", "1h", "1d"];

function QuoteStrip({ instrument }) {
  const live = useQuote(instrument?.symbol);
  const rest = useFetch((s) => api.quote(instrument.symbol, s), [instrument?.symbol], { enabled: !!instrument });
  const q = rest.data?.quote;
  const last = live?.last ?? (q ? (q.last_price ?? minorToDecimal(q.last_price_minor)) : undefined);
  const bid = live?.bid ?? (q ? (q.bid_price ?? minorToDecimal(q.bid_price_minor ?? q.bid_minor)) : undefined);
  const ask = live?.ask ?? (q ? (q.ask_price ?? minorToDecimal(q.ask_price_minor ?? q.ask_minor)) : undefined);
  const chg = live?.changePct ?? q?.change_percent;
  const n = Number(chg);
  return (
    <div className="flex flex-wrap items-center gap-x-5 gap-y-1 px-2 h-8 border-b border-line bg-surface">
      <span className="font-mono text-[13px] font-semibold">{instrument?.symbol ?? "—"}</span>
      <span className="text-fg-faint">{instrument?.name}</span>
      <span className="flex items-center gap-1 text-fg-faint">Last <PriceCell value={last} dir={live?.dir ?? 0} /></span>
      <span className="text-fg-faint">Bid <span className="num up">{bid ? formatDecimal(bid) : "—"}</span></span>
      <span className="text-fg-faint">Ask <span className="num down">{ask ? formatDecimal(ask) : "—"}</span></span>
      <span className={`num ${n > 0 ? "up" : n < 0 ? "down" : "flat"}`}>{chg !== undefined ? `${n > 0 ? "+" : ""}${chg}%` : "—"}</span>
      {live?.scenario && <span className="badge">{live.scenario}</span>}
      {live?.stale && <span className="badge warn">stale</span>}
    </div>
  );
}

function Tape({ symbol }) {
  const rows = useTape(symbol) ?? [];
  if (!rows.length) return <div className="p-3 text-fg-faint">Waiting for ticks…</div>;
  return (
    <table className="tbl">
      <tbody>
        {rows.slice(0, 30).map((r) => (
          <tr key={r.id ?? r.ts}>
            <td className="font-mono text-fg-faint">{fmtTime(r.ts)}</td>
            <td className={`r num ${r.dir > 0 ? "up" : r.dir < 0 ? "down" : ""}`}>{formatDecimal(r.price)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function Positions() {
  const { accessToken } = useAuth();
  const q = useFetch((s) => api.positions(s), [accessToken], { enabled: !!accessToken });
  useReloadOnEvents("portfolio", q.reload);
  if (!accessToken) return <RequireAuthNotice what="live positions" />;
  const rows = q.data?.positions ?? [];
  return (
    <DataTable
      rows={rows}
      rowKey={(p) => p.instrument_id}
      empty={q.loading ? "Loading…" : "No open positions"}
      columns={[
        { key: "symbol", label: "Symbol", render: (p) => <span className="font-mono">{p.symbol}</span> },
        { key: "total_quantity", label: "Qty", align: "r" },
        { key: "avg_cost", label: "Avg cost", align: "r", render: (p) => formatDecimal(p.avg_cost) },
        { key: "market_price", label: "Mark", align: "r", render: (p) => formatDecimal(p.market_price) },
        { key: "unrealized_pnl", label: "Unreal. P&L", align: "r", render: (p) => <Pnl value={p.unrealized_pnl} />, sort: (p) => toBigInt(p.unrealized_pnl_minor) },
      ]}
    />
  );
}

function OpenOrdersPane({ toast, symbol, reloadKey, highlightId }) {
  const { accessToken } = useAuth();
  const [tab, setTab] = useState("open");
  const [thisSymbol, setThisSymbol] = useState(true);
  const [confirmAll, setConfirmAll] = useState(false);
  const [busy, setBusy] = useState(false);

  // Query active/open orders separately with server-side status filter + pagination
  // so older GTC open orders beyond the latest 100 history rows never disappear.
  const symFilter = thisSymbol ? symbol : undefined;
  const openQ = useFetch((s) => api.allOrders({ status: "ACTIVE", symbol: symFilter }, s), [accessToken, reloadKey, symFilter], { enabled: !!accessToken });
  const histQ = useFetch((s) => api.orders({ limit: 100, symbol: symFilter }, s), [accessToken, reloadKey, symFilter], { enabled: !!accessToken && tab === "history" });
  const openReload = openQ.reload;
  const histReload = histQ.reload;
  const reloadAll = useCallback(() => {
    openReload();
    if (tab === "history") histReload();
  }, [openReload, histReload, tab]);
  useReloadOnEvents("orders", reloadAll);

  const open = (openQ.data?.orders ?? []).filter((o) => !TERMINAL.has(o.status));
  const rows = tab === "open" ? open : (histQ.data?.orders ?? []).filter((o) => TERMINAL.has(o.status));
  const activeLoading = tab === "open" ? openQ.loading : histQ.loading;

  async function cancelAll() {
    setBusy(true);
    setConfirmAll(false);
    const results = await Promise.allSettled(open.map((o) => api.cancelOrder(o.order_id)));
    const failed = results.filter((r) => r.status === "rejected").length;
    toast(failed ? `${failed} of ${results.length} cancels failed` : `Cancel requested for ${results.length} orders`, failed ? "error" : "ok");
    setBusy(false);
    openQ.reload();
    if (tab === "history") histQ.reload();
  }

  return (
    <Pane
      title="Orders"
      right={
        <>
          {tab === "open" && open.length > 0 &&
            (confirmAll ? (
              <>
                <span className="text-down">Cancel {open.length}?</span>
                <button className="btn btn-sell !h-5" onClick={cancelAll}>Confirm</button>
                <button className="btn !h-5" onClick={() => setConfirmAll(false)}>No</button>
              </>
            ) : (
              <button className="btn !h-5" disabled={busy} onClick={() => setConfirmAll(true)}>Cancel all</button>
            ))}
          <button className="btn btn-seg !h-5" aria-pressed={thisSymbol} onClick={() => setThisSymbol((v) => !v)} title="Show only orders for the selected symbol">
            {symbol ? `${symbol} only` : "This symbol"}
          </button>
          <Seg label="Order view" options={[{ value: "open", label: `Open (${open.length})` }, { value: "history", label: "History" }]} value={tab} onChange={setTab} />
        </>
      }
    >
      {!accessToken ? (
        <RequireAuthNotice what="orders" />
      ) : (
        <OrdersTable compact orders={rows} highlightId={highlightId} onChanged={(m) => (toast(m), reloadAll())} onError={(m) => toast(m, "error")} empty={activeLoading ? "Loading…" : tab === "open" ? "No open orders" : "No order history"} />
      )}
    </Pane>
  );
}

function Group({ label, children }) {
  return (
    <div role="group" aria-label={label} className="flex items-center gap-1">
      <span className="text-[10.5px] uppercase tracking-[0.06em] text-fg-faint">{label}</span>
      {children}
    </div>
  );
}

export default function TradingTerminal() {
  const router = useRouter();
  const params = useSearchParams();
  const { list, loading, error } = useInstruments();
  const [interval, setIntervalV] = useState("5m");
  const [overlays, setOverlays] = useState({ sma: true, ema: false, bb: false });
  const [panes, setPanes] = useState({ rsi: false, macd: false });
  const [price, setPrice] = useState();
  const [reloadKey, setReloadKey] = useState(0);
  const [highlightId, setHighlightId] = useState(null);
  const [toast, show] = useToast();
  const symbol = params.get("symbol");
  const exchangeParam = params.get("exchange");

  const instrument = useMemo(() => {
    if (!list.length) return null;
    return list.find((i) => i.symbol === symbol && (!exchangeParam || i.exchange_id === exchangeParam)) ?? list[0];
  }, [list, symbol, exchangeParam]);

  const select = useCallback(
    (i) => router.replace(`/trading?symbol=${encodeURIComponent(i.symbol)}&exchange=${encodeURIComponent(i.exchange_id)}`),
    [router],
  );
  useEffect(() => setPrice(undefined), [instrument?.symbol]);
  useMarketSubscription("quotes", instrument ? [instrument.symbol] : []);
  usePrivateEvents(); // keep the private sockets observed on this page

  const flip = (set) => (k) => set((s) => ({ ...s, [k]: !s[k] }));
  const exchanges = [...new Set(list.map((i) => i.exchange_id))];
  const onPlaced = useCallback((o) => {
    setReloadKey((k) => k + 1); // refetch orders now; WS events only confirm later
    setHighlightId(o?.order_id ?? null);
  }, []);

  return (
    <div className="flex min-h-full flex-col">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-b border-line bg-surface px-2 py-1">
        <Group label="Symbol">
          <label className="sr-only" htmlFor="tt-sym">Symbol</label>
          <select
            id="tt-sym"
            className="field !w-48"
            value={instrument ? `${instrument.exchange_id}:${instrument.symbol}` : ""}
            onChange={(e) => {
              const [ex, sym] = e.target.value.split(":");
              select(list.find((i) => i.exchange_id === ex && i.symbol === sym));
            }}
          >
            {exchanges.map((ex) => (
              <optgroup key={ex} label={ex}>
                {list.filter((i) => i.exchange_id === ex).map((i) => (
                  <option key={i.id} value={`${ex}:${i.symbol}`}>{i.symbol} — {i.name}</option>
                ))}
              </optgroup>
            ))}
          </select>
        </Group>
        <Group label="Interval"><Seg label="Interval" options={INTERVALS} value={interval} onChange={setIntervalV} /></Group>
        <Group label="Overlays">
          {[["sma", "SMA"], ["ema", "EMA"], ["bb", "BB"]].map(([k, l]) => (
            <button key={k} className="btn btn-seg" aria-pressed={overlays[k]} onClick={() => flip(setOverlays)(k)}>{l}</button>
          ))}
        </Group>
        <Group label="Panes">
          {[["rsi", "RSI"], ["macd", "MACD"]].map(([k, l]) => (
            <button key={k} className="btn btn-seg" aria-pressed={panes[k]} onClick={() => flip(setPanes)(k)}>{l}</button>
          ))}
        </Group>
      </div>
      {error && <div role="alert" className="p-2 text-down">Could not load instruments: {error.message}</div>}
      {loading && <div className="p-2 text-fg-faint">Loading instruments…</div>}
      <QuoteStrip instrument={instrument} />
      <div className="grid flex-1 grid-cols-1 gap-px bg-line lg:grid-cols-[minmax(0,1fr)_260px] xl:grid-cols-[minmax(0,1fr)_260px_260px]">
        <div className="grid min-h-0 grid-rows-[auto_auto] gap-px bg-line lg:col-span-1">
          <div className="relative min-h-0 overflow-hidden bg-surface" style={{ height: panes.rsi || panes.macd ? 520 : 380 }}>
            {instrument && <CandleChart key={instrument.symbol} symbol={instrument.symbol} interval={interval} overlays={overlays} panes={panes} />}
          </div>
          <div className="grid gap-px bg-line xl:grid-cols-2">
            <OpenOrdersPane toast={show} symbol={instrument?.symbol} reloadKey={reloadKey} highlightId={highlightId} />
            <Pane title="Positions"><Positions /></Pane>
          </div>
        </div>
        <div className="grid grid-rows-[auto_1fr] gap-px bg-line">
          <Pane title="Order book"><DepthLadder exchange={instrument?.exchange_id} symbol={instrument?.symbol} onPick={setPrice} /></Pane>
          <Pane title="Tape (ticks)" bodyClass="max-h-[320px]">{instrument && <Tape symbol={instrument.symbol} />}</Pane>
        </div>
        <div className="lg:col-span-2 xl:col-span-1 xl:sticky xl:top-0 xl:self-start">
          <Pane title="Order ticket">
            <OrderTicket instrument={instrument} price={price} onPlaced={onPlaced} />
          </Pane>
        </div>
      </div>
      <div className="fixed bottom-3 left-3 z-30"><Toast toast={toast} /></div>
      <a
        href="#order-ticket"
        className="btn btn-primary fixed bottom-3 right-3 z-30 !h-9 !px-4 shadow-none xl:hidden"
        onClick={(e) => {
          e.preventDefault();
          document.getElementById("order-ticket")?.scrollIntoView({ block: "center" });
          document.getElementById("ot-qty")?.focus({ preventScroll: true });
        }}
      >
        Order ticket ↓
      </a>
    </div>
  );
}
