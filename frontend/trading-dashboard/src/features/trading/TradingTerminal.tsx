"use client";
import { useRouter, useSearchParams } from "next/navigation";
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import type { OrderRecord, RawCandle } from "@/types";
import { api } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useFetch, useLivePositions, useLocalJSON, useMarketSubscription, useQuote, useReloadOnEvents, useTape } from "@/lib/hooks";
import { useInstruments } from "@/lib/instruments";
import { formatDecimal, minorToDecimal, toBigInt } from "@/lib/money";
import { DataTable, MarketClocks, Pane, Pnl, PriceCell, RequireAuthNotice, Seg, Toast, fmtTime, useToast } from "@/components/ui";
import OrdersTable, { TERMINAL } from "@/features/orders/OrdersTable";
import CandleChart from "./CandleChart";
import DepthLadder from "./DepthLadder";
import OrderTicket from "./OrderTicket";
import TradingInfoModal from "./TradingInfoModal";

const INTERVALS = ["1m", "5m", "15m", "30m", "1h", "1d"] as const;
const MA_PERIODS = [5, 9, 20, 50] as const;
const LAYOUT_KEY = "tickr.trading.layout.v2";
const DEFAULT_LAYOUT = { chartHeight: 420, bookWidth: 276, ticketWidth: 292 };

const clamp = (v: number, lo: number, hi: number) => Math.max(lo, Math.min(hi, Math.round(v)));

function QuoteStrip({ instrument }: { instrument: { symbol: string; name?: string } | null }) {
  const live = useQuote(instrument?.symbol);
  const rest = useFetch((s) => api.quote(instrument!.symbol, s), [instrument?.symbol], { enabled: !!instrument });
  const sessionsQ = useFetch((s) => api.sessions(s), [], { refreshMs: 1000 });
  const q = rest.data?.quote;
  const last = live?.last ?? (q ? (q.last_price ?? minorToDecimal(q.last_price_minor)) : undefined);
  const bid = live?.bid ?? (q ? (q.bid_price ?? minorToDecimal(q.bid_price_minor ?? q.bid_minor)) : undefined);
  const ask = live?.ask ?? (q ? (q.ask_price ?? minorToDecimal(q.ask_price_minor ?? q.ask_minor)) : undefined);
  const chg = live?.changePct ?? q?.change_percent;
  const n = Number(chg);
  return (
    <div className="flex flex-wrap items-center gap-x-5 gap-y-1 px-2 py-1 min-h-8 border-b border-line bg-surface">
      <span className="font-mono text-[13px] font-semibold">{instrument?.symbol ?? "—"}</span>
      <span className="text-fg-faint">{instrument?.name}</span>
      <span className="flex items-center gap-1 text-fg-faint">
        Last <PriceCell value={last} dir={live?.dir ?? 0} />
      </span>
      <span className="text-fg-faint">
        Bid <span className="num up">{bid ? formatDecimal(bid) : "—"}</span>
      </span>
      <span className="text-fg-faint">
        Ask <span className="num down">{ask ? formatDecimal(ask) : "—"}</span>
      </span>
      <span className={`num ${n > 0 ? "up" : n < 0 ? "down" : "flat"}`}>
        {chg !== undefined ? `${n > 0 ? "+" : ""}${chg}%` : "—"}
      </span>
      {live?.scenario && <span className="badge">{live.scenario}</span>}
      {live?.stale && <span className="badge warn">stale</span>}
      <div className="ml-auto flex items-center gap-2">
        <MarketClocks logicalTime={sessionsQ.data?.sessions?.[0]?.logical_time} compact />
      </div>
    </div>
  );
}

const candleHigh = (c?: RawCandle): number | null => {
  if (!c) return null;
  const v = c.high !== undefined ? Number(c.high) : Number(c.high_minor ?? 0) / 100;
  return Number.isFinite(v) && v > 0 ? v : null;
};

const candleLow = (c?: RawCandle): number | null => {
  if (!c) return null;
  const v = c.low !== undefined ? Number(c.low) : Number(c.low_minor ?? 0) / 100;
  return Number.isFinite(v) && v > 0 ? v : null;
};

function RangeStatsBar({
  symbol,
  activeInterval,
  onSelectInterval,
}: {
  symbol?: string;
  activeInterval: string;
  onSelectInterval: (iv: string) => void;
}) {
  const live = useQuote(symbol);
  const q = useFetch(
    async (signal) => {
      const sym = symbol!;
      const [m1, m5, m15, m30, h1, dAll] = await Promise.all([
        api.candles(sym, { interval: "1m", limit: 1 }, signal),
        api.candles(sym, { interval: "5m", limit: 1 }, signal),
        api.candles(sym, { interval: "15m", limit: 1 }, signal),
        api.candles(sym, { interval: "30m", limit: 1 }, signal),
        api.candles(sym, { interval: "1h", limit: 1 }, signal),
        api.candles(sym, { interval: "1d", limit: 1000 }, signal),
      ]);
      const pickOne = (rows?: RawCandle[]) => {
        const hi = candleHigh(rows?.[0]);
        const lo = candleLow(rows?.[0]);
        return { hi, lo };
      };
      let allHi: number | null = null;
      let allLo: number | null = null;
      for (const c of dAll?.candles ?? []) {
        const hi = candleHigh(c);
        const lo = candleLow(c);
        if (hi !== null && (allHi === null || hi > allHi)) allHi = hi;
        if (lo !== null && (allLo === null || lo < allLo)) allLo = lo;
      }
      return {
        "1m": pickOne(m1?.candles),
        "5m": pickOne(m5?.candles),
        "15m": pickOne(m15?.candles),
        "30m": pickOne(m30?.candles),
        "1h": pickOne(h1?.candles),
        "1d": pickOne(dAll?.candles),
        ALL: { hi: allHi, lo: allLo },
      } as Record<string, { hi: number | null; lo: number | null }>;
    },
    [symbol],
    { enabled: !!symbol, refreshMs: 2500 },
  );

  const livePx = live?.last ? Number(live.last) : null;
  const ranges = (["1m", "5m", "15m", "30m", "1h", "1d", "ALL"] as const).map((k) => {
    const base = q.data?.[k] ?? { hi: null, lo: null };
    let hi = base.hi;
    let lo = base.lo;
    if (livePx !== null && Number.isFinite(livePx) && livePx > 0) {
      if (hi === null || livePx > hi) hi = livePx;
      if (lo === null || livePx < lo) lo = livePx;
    }
    return { key: k, hi, lo };
  });

  return (
    <div
      className="flex flex-wrap items-center gap-x-2.5 gap-y-1 border-b border-line bg-canvas px-2 py-1 text-[11px]"
      aria-label="Timeframe highs and lows"
    >
      <span className="text-[10px] font-semibold uppercase tracking-wider text-fg-faint">High / Low</span>
      {ranges.map(({ key, hi, lo }) => {
        const isIv = key !== "ALL";
        const active = isIv && activeInterval === key;
        return (
          <button
            key={key}
            type="button"
            disabled={!isIv}
            onClick={() => isIv && onSelectInterval(key)}
            className={`inline-flex items-center gap-1.5 rounded border px-1.5 py-0.5 transition-colors ${
              active
                ? "border-[#35507a] bg-[#1a2538] text-fg"
                : isIv
                  ? "border-line bg-surface text-fg-dim hover:border-[#2e3b4e] hover:text-fg cursor-pointer"
                  : "border-line bg-surface text-fg-dim"
            }`}
            title={isIv ? `Switch chart to ${key} timeframe` : "Full recorded trading history High / Low"}
          >
            <span className="font-mono font-semibold">{key}</span>
            <span className="num up">H {hi !== null ? hi.toFixed(2) : "—"}</span>
            <span className="num down">L {lo !== null ? lo.toFixed(2) : "—"}</span>
          </button>
        );
      })}
    </div>
  );
}

function Tape({ symbol }: { symbol: string }) {
  const rows = useTape(symbol) ?? [];
  if (!rows.length) return <div className="p-3 text-fg-faint">Waiting for ticks…</div>;
  return (
    <table className="tbl">
      <tbody>
        {rows.slice(0, 30).map((r, i) => (
          <tr key={r.id ?? `${r.ts}-${i}`}>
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
  const q = useFetch((s) => api.positions(s), [accessToken], { enabled: !!accessToken, refreshMs: 2500 });
  useReloadOnEvents("portfolio", q.reload);
  useReloadOnEvents("orders", q.reload);
  const rows = useLivePositions(q.data?.positions);
  if (!accessToken) return <RequireAuthNotice what="live positions" />;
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
        {
          key: "unrealized_pnl",
          label: "Unreal. P&L",
          align: "r",
          render: (p) => <Pnl value={p.unrealized_pnl} />,
          sort: (p) => toBigInt(p.unrealized_pnl_minor),
        },
      ]}
    />
  );
}

function OpenOrdersPane({
  toast,
  symbol,
  reloadKey,
  highlightId,
}: {
  toast: (msg: string, kind?: "ok" | "error") => void;
  symbol?: string;
  reloadKey: number;
  highlightId: string | null;
}) {
  const { accessToken } = useAuth();
  const [tab, setTab] = useState<"open" | "history">("open");
  const [thisSymbol, setThisSymbol] = useState(true);
  const [confirmAll, setConfirmAll] = useState(false);
  const [busy, setBusy] = useState(false);

  const symFilter = thisSymbol ? symbol : undefined;
  const openQ = useFetch((s) => api.allOrders({ status: "ACTIVE", symbol: symFilter }, s), [accessToken, reloadKey, symFilter], {
    enabled: !!accessToken,
  });
  const histQ = useFetch((s) => api.orders({ limit: 100, symbol: symFilter }, s), [accessToken, reloadKey, symFilter], {
    enabled: !!accessToken && tab === "history",
  });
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
          {tab === "open" &&
            open.length > 0 &&
            (confirmAll ? (
              <>
                <span className="text-down">Cancel {open.length}?</span>
                <button type="button" className="btn btn-sell !h-5" onClick={cancelAll}>
                  Confirm
                </button>
                <button type="button" className="btn !h-5" onClick={() => setConfirmAll(false)}>
                  No
                </button>
              </>
            ) : (
              <button type="button" className="btn !h-5" disabled={busy} onClick={() => setConfirmAll(true)}>
                Cancel all
              </button>
            ))}
          <button
            type="button"
            className="btn btn-seg !h-5"
            aria-pressed={thisSymbol}
            onClick={() => setThisSymbol((v) => !v)}
            title="Show only orders for the selected symbol"
          >
            {symbol ? `${symbol} only` : "This symbol"}
          </button>
          <Seg
            label="Order view"
            options={[
              { value: "open", label: `Open (${open.length})` },
              { value: "history", label: "History" },
            ]}
            value={tab}
            onChange={setTab}
          />
        </>
      }
    >
      {!accessToken ? (
        <RequireAuthNotice what="orders" />
      ) : (
        <OrdersTable
          compact
          orders={rows}
          highlightId={highlightId}
          onChanged={(m) => {
            toast(m);
            reloadAll();
          }}
          onError={(m) => toast(m, "error")}
          empty={activeLoading ? "Loading…" : tab === "open" ? "No open orders" : "No order history"}
        />
      )}
    </Pane>
  );
}

function Group({ label, children }: { label: string; children: ReactNode }) {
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
  const [overlays, setOverlays] = useState({ ma: true, maPeriod: 9, sma: true, ema: false, bb: false });
  const [panes, setPanes] = useState({ rsi: false, macd: false });
  const [pickedPrice, setPickedPrice] = useState<string | undefined>();
  const [reloadKey, setReloadKey] = useState(0);
  const [highlightId, setHighlightId] = useState<string | null>(null);
  const [infoOpen, setInfoOpen] = useState(false);
  const [toast, show] = useToast();
  const [layout, setLayout] = useLocalJSON(LAYOUT_KEY, DEFAULT_LAYOUT);
  const [dragging, setDragging] = useState<null | "chart" | "book" | "ticket">(null);
  const containerRef = useRef<HTMLDivElement | null>(null);

  const symbol = params.get("symbol");
  const exchangeParam = params.get("exchange");

  const instrument = useMemo(() => {
    if (!list.length) return null;
    return list.find((i) => i.symbol === symbol && (!exchangeParam || i.exchange_id === exchangeParam)) ?? list[0];
  }, [list, symbol, exchangeParam]);

  const select = useCallback(
    (i: { symbol: string; exchange_id: string } | undefined) => {
      if (!i) return;
      router.replace(`/trading?symbol=${encodeURIComponent(i.symbol)}&exchange=${encodeURIComponent(i.exchange_id)}`);
    },
    [router],
  );
  useEffect(() => setPickedPrice(undefined), [instrument?.symbol]);
  useMarketSubscription("quotes", instrument ? [instrument.symbol] : []);
  useReloadOnEvents("orders", () => setReloadKey((k) => k + 1));

  const flipOverlay = (k: "ma" | "sma" | "ema" | "bb") => setOverlays((s) => ({ ...s, [k]: !s[k] }));
  const flipPane = (k: "rsi" | "macd") => setPanes((s) => ({ ...s, [k]: !s[k] }));
  const exchanges = [...new Set(list.map((i) => i.exchange_id))];
  const onPlaced = useCallback((o: OrderRecord) => {
    setReloadKey((k) => k + 1);
    setHighlightId(o?.order_id ?? null);
  }, []);

  // Drag handlers for horizontal (chart height) and vertical (book/ticket width) resizing
  function startDrag(kind: "chart" | "book" | "ticket", e: React.PointerEvent<HTMLDivElement>) {
    e.preventDefault();
    const startX = e.clientX;
    const startY = e.clientY;
    const initial = layout;
    setDragging(kind);

    const onMove = (ev: PointerEvent) => {
      const dx = ev.clientX - startX;
      const dy = ev.clientY - startY;
      setLayout((prev) => {
        if (kind === "chart") return { ...prev, chartHeight: clamp(initial.chartHeight + dy, 240, 820) };
        if (kind === "book") return { ...prev, bookWidth: clamp(initial.bookWidth - dx, 200, 480) };
        return { ...prev, ticketWidth: clamp(initial.ticketWidth - dx, 230, 500) };
      });
    };
    const onUp = () => {
      setDragging(null);
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", onUp);
    };
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
  }

  const effectiveChartHeight = panes.rsi || panes.macd ? Math.max(layout.chartHeight, 440) : layout.chartHeight;

  return (
    <div ref={containerRef} className={`flex min-h-full flex-col ${dragging ? "select-none" : ""}`}>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-b border-line bg-surface px-2 py-1">
        <Group label="Symbol">
          <label className="sr-only" htmlFor="tt-sym">
            Symbol
          </label>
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
                {list
                  .filter((i) => i.exchange_id === ex)
                  .map((i) => (
                    <option key={i.id} value={`${ex}:${i.symbol}`}>
                      {i.symbol} — {i.name}
                    </option>
                  ))}
              </optgroup>
            ))}
          </select>
        </Group>
        <Group label="Interval">
          <Seg label="Interval" options={INTERVALS} value={interval} onChange={setIntervalV} />
        </Group>
        <Group label="Overlays">
          <button
            type="button"
            className="btn btn-seg"
            aria-pressed={overlays.ma}
            onClick={() => flipOverlay("ma")}
            title="Live rolling Moving Point Average line"
          >
            MA
          </button>
          {overlays.ma && (
            <select
              aria-label="MA period"
              className="field !w-14 !px-1 font-mono text-[11px]"
              value={overlays.maPeriod}
              onChange={(e) => setOverlays((s) => ({ ...s, maPeriod: Number(e.target.value) }))}
            >
              {MA_PERIODS.map((p) => (
                <option key={p} value={p}>
                  {p}
                </option>
              ))}
            </select>
          )}
          {(
            [
              ["sma", "SMA"],
              ["ema", "EMA"],
              ["bb", "BB"],
            ] as const
          ).map(([k, l]) => (
            <button key={k} type="button" className="btn btn-seg" aria-pressed={overlays[k]} onClick={() => flipOverlay(k)}>
              {l}
            </button>
          ))}
        </Group>
        <Group label="Panes">
          {(
            [
              ["rsi", "RSI"],
              ["macd", "MACD"],
            ] as const
          ).map(([k, l]) => (
            <button key={k} type="button" className="btn btn-seg" aria-pressed={panes[k]} onClick={() => flipPane(k)}>
              {l}
            </button>
          ))}
        </Group>
        <div className="ml-auto flex items-center gap-2">
          <button
            type="button"
            className="btn"
            onClick={() => setLayout(DEFAULT_LAYOUT)}
            title="Reset resized pane sizes back to default"
          >
            Reset size
          </button>
          <button
            type="button"
            className="btn btn-primary"
            onClick={() => setInfoOpen(true)}
            title="How to buy/sell, order types, stop-limit & trading glossary"
          >
            Trading Info ?
          </button>
        </div>
      </div>

      {error && (
        <div role="alert" className="p-2 text-down">
          Could not load instruments: {error.message}
        </div>
      )}
      {loading && <div className="p-2 text-fg-faint">Loading instruments…</div>}
      <QuoteStrip instrument={instrument} />
      <RangeStatsBar symbol={instrument?.symbol} activeInterval={interval} onSelectInterval={setIntervalV} />

      <div
        className="flex flex-1 flex-col xl:flex-row bg-line gap-px"
      >
        {/* Left column: Resizable Chart + Orders/Positions */}
        <div className="flex min-w-0 flex-1 flex-col bg-line">
          <div className="relative min-h-0 overflow-hidden bg-surface" style={{ height: effectiveChartHeight }}>
            {instrument && (
              <CandleChart
                key={instrument.symbol}
                symbol={instrument.symbol}
                interval={interval}
                overlays={overlays}
                panes={panes}
                onCrosshair={(b) => setPickedPrice(b.close.toFixed(2))}
              />
            )}
          </div>
          <div
            role="separator"
            aria-orientation="horizontal"
            aria-label="Resize chart height"
            data-active={dragging === "chart"}
            className="splitter-h"
            onPointerDown={(e) => startDrag("chart", e)}
            onDoubleClick={() => setLayout((l) => ({ ...l, chartHeight: DEFAULT_LAYOUT.chartHeight }))}
            title="Drag up/down to resize chart height (double-click to reset)"
          />
          <div className="grid flex-1 gap-px bg-line xl:grid-cols-2">
            <OpenOrdersPane toast={show} symbol={instrument?.symbol} reloadKey={reloadKey} highlightId={highlightId} />
            <Pane title="Positions">
              <Positions />
            </Pane>
          </div>
        </div>

        {/* Vertical Splitter 1 (Desktop xl) */}
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label="Resize order book width"
          data-active={dragging === "book"}
          className="splitter-v hidden xl:flex"
          onPointerDown={(e) => startDrag("book", e)}
          onDoubleClick={() => setLayout((l) => ({ ...l, bookWidth: DEFAULT_LAYOUT.bookWidth }))}
          title="Drag left/right to resize Order Book column"
        />

        {/* Middle column: Order Book + Tick Tape */}
        <div
          className="grid grid-rows-[auto_1fr] gap-px bg-line w-full xl:w-[var(--book-w)] shrink-0"
          style={{ ["--book-w" as string]: `${layout.bookWidth}px` }}
        >
          <Pane title="Order book">
            <DepthLadder exchange={instrument?.exchange_id} symbol={instrument?.symbol} onPick={(p) => setPickedPrice(p)} />
          </Pane>
          <Pane title="Tape (ticks)" bodyClass="max-h-[320px]">
            {instrument && <Tape symbol={instrument.symbol} />}
          </Pane>
        </div>

        {/* Vertical Splitter 2 (Desktop xl) */}
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label="Resize order ticket width"
          data-active={dragging === "ticket"}
          className="splitter-v hidden xl:flex"
          onPointerDown={(e) => startDrag("ticket", e)}
          onDoubleClick={() => setLayout((l) => ({ ...l, ticketWidth: DEFAULT_LAYOUT.ticketWidth }))}
          title="Drag left/right to resize Order Ticket column"
        />

        {/* Right column: Order Ticket */}
        <div
          className="w-full xl:w-[var(--ticket-w)] shrink-0 xl:sticky xl:top-0 xl:self-start bg-surface"
          style={{ ["--ticket-w" as string]: `${layout.ticketWidth}px` }}
        >
          <Pane
            title="Order ticket"
            right={
              <button type="button" className="btn btn-chip" onClick={() => setInfoOpen(true)}>
                Terms ?
              </button>
            }
          >
            <OrderTicket instrument={instrument} price={pickedPrice} onPlaced={onPlaced} />
          </Pane>
        </div>
      </div>

      <div className="fixed bottom-3 left-3 z-30">
        <Toast toast={toast} />
      </div>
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
      <TradingInfoModal open={infoOpen} onClose={() => setInfoOpen(false)} />
    </div>
  );
}
