"use client";
import { useEffect, useMemo, useRef, useState } from "react";
import { api } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useFetch, useLiveCandle, useMarketSubscription } from "@/lib/hooks";
import { CHART_THEME, COLORS } from "@/components/charts";
import { ErrorState } from "@/components/ui";

const LIMIT = 300;
const toSec = (iso) => Math.floor(new Date(iso).getTime() / 1000);
const px = (minor) => Number(minor) / 100; // chart display only; money maths uses BigInt elsewhere

function mapCandles(rows) {
  // API returns newest-first; charts need ascending, de-duplicated times.
  const asc = [...rows].reverse();
  const out = [];
  let last = -1;
  for (const c of asc) {
    const t = toSec(c.open_time);
    if (t <= last) continue;
    last = t;
    out.push({ time: t, open: px(c.open_minor), high: px(c.high_minor), low: px(c.low_minor), close: px(c.close_minor), volume: c.volume });
  }
  return out;
}

/** Align an indicator series (oldest-first) by index when 1:1, or tail-clamped to valid candle times. */
function align(series, candles, pick) {
  if (!series?.length || !candles?.length) return [];
  const out = [];
  if (series.length === candles.length) {
    for (let i = 0; i < series.length; i++) {
      const p = series[i];
      const v = pick(p);
      if (v !== null && v !== undefined && (p.valid === undefined || p.valid)) out.push({ time: candles[i].time, value: v });
    }
    return out;
  }
  const byTime = new Map(candles.map((c) => [String(c.time), c.time]));
  const n = Math.min(series.length, candles.length);
  const cOff = candles.length - n;
  const sOff = series.length - n;
  for (let i = 0; i < n; i++) {
    const p = series[sOff + i];
    const t = (p.timestamp && byTime.get(String(p.timestamp))) ?? candles[cOff + i]?.time;
    if (t === undefined) continue;
    const v = pick(p);
    if (v !== null && v !== undefined && (p.valid === undefined || p.valid)) out.push({ time: t, value: v });
  }
  return out;
}

export default function CandleChart({ symbol, interval, overlays, panes, onCrosshair }) {
  const host = useRef(null);
  const hud = useRef(null);
  const [legend, setLegend] = useState([]);
  const chartRef = useRef(null);
  const refs = useRef({});
  const dataRef = useRef([]);
  const [ready, setReady] = useState(false);
  const { accessToken } = useAuth();
  useMarketSubscription("candles", symbol ? [symbol] : []);

  const candlesQ = useFetch(
    (signal) => api.candles(symbol, { interval, limit: LIMIT }, signal),
    [symbol, interval],
    { enabled: !!symbol },
  );
  const candles = useMemo(() => (candlesQ.data ? mapCandles(candlesQ.data.candles ?? []) : []), [candlesQ.data]);

  const wantInd = overlays.sma || overlays.ema || overlays.bb || panes.rsi || panes.macd;
  const candleKey = candles.length ? `${candles.length}:${candles[0].time}:${candles[candles.length - 1].time}` : "";
  const indQ = useFetch(
    (signal) =>
      api.indicators(
        {
          symbol,
          interval,
          candles: candles.map((c) => ({ open_time: String(c.time), open: c.open, high: c.high, low: c.low, close: c.close, volume: c.volume })),
          indicators: ["SMA", "EMA", "RSI", "MACD", "BOLLINGER"],
        },
        signal,
      ),
    [symbol, interval, candleKey],
    { enabled: !!symbol && !!accessToken && !!wantInd && candles.length > 0 },
  );

  // create chart once
  useEffect(() => {
    let disposed = false;
    let chart;
    (async () => {
      const lib = await import("lightweight-charts");
      if (disposed || !host.current) return;
      chart = lib.createChart(host.current, { ...CHART_THEME, autoSize: true });
      chartRef.current = { chart, lib };
      const candle = chart.addSeries(lib.CandlestickSeries, {
        upColor: COLORS.up, downColor: COLORS.down, wickUpColor: COLORS.up, wickDownColor: COLORS.down, borderVisible: false,
      });
      const vol = chart.addSeries(lib.HistogramSeries, { priceFormat: { type: "volume" }, priceScaleId: "vol", lastValueVisible: false, priceLineVisible: false });
      vol.priceScale().applyOptions({ scaleMargins: { top: 0.82, bottom: 0 } });
      refs.current = { candle, vol };
      chart.subscribeCrosshairMove((p) => {
        const d = p.seriesData?.get(candle);
        const v = p.seriesData?.get(vol);
        if (!hud.current) return;
        const bar = d ?? dataRef.current[dataRef.current.length - 1];
        if (!bar) return (hud.current.textContent = "");
        const dir = bar.close >= bar.open ? "up" : "down";
        hud.current.className = `num !text-left absolute left-2 top-1 z-10 pointer-events-none text-[11px] ${dir}`;
        hud.current.textContent = `O ${bar.open.toFixed(2)}  H ${bar.high.toFixed(2)}  L ${bar.low.toFixed(2)}  C ${bar.close.toFixed(2)}  V ${(v?.value ?? bar.volume ?? 0).toLocaleString("en-US")}`;
      });
      setReady(true); // data may have arrived before the chart finished initialising
    })();
    return () => {
      disposed = true;
      chartRef.current = null;
      refs.current = {};
      chart?.remove();
      setReady(false);
    };
  }, []);

  function applyCandles() {
    const r = refs.current;
    if (!r.candle) return;
    dataRef.current = candles;
    r.candle.setData(candles.map(({ time, open, high, low, close }) => ({ time, open, high, low, close })));
    r.vol.setData(candles.map((c) => ({ time: c.time, value: c.volume, color: c.close >= c.open ? "#2db57a55" : "#e5534b55" })));
    chartRef.current?.chart.timeScale().fitContent();
  }
  useEffect(applyCandles, [candles, ready]);

  // live streaming last candle (WS candle.updated)
  const live = useLiveCandle(symbol, interval);
  useEffect(() => {
    const r = refs.current;
    if (!live || !r.candle || !live.open_time) return;
    const t = toSec(live.open_time);
    const last = dataRef.current[dataRef.current.length - 1];
    if (last && t < last.time) return;
    const bar = { time: t, open: Number(live.open), high: Number(live.high), low: Number(live.low), close: Number(live.close) };
    r.candle.update(bar);
    r.vol.update({ time: t, value: Number(live.volume), color: bar.close >= bar.open ? "#2db57a55" : "#e5534b55" });
    if (!last || t > last.time) dataRef.current = [...dataRef.current, { ...bar, volume: Number(live.volume) }];
    else dataRef.current[dataRef.current.length - 1] = { ...last, ...bar, volume: Number(live.volume) };
  }, [live]);

  // indicator overlays + sub-panes
  useEffect(() => {
    const c = chartRef.current;
    if (!c || !candles.length) return;
    const { chart, lib } = c;
    const r = refs.current;
    const remove = (k) => {
      (Array.isArray(r[k]) ? r[k] : r[k] ? [r[k]] : []).forEach((s) => chart.removeSeries(s));
      delete r[k];
    };
    ["sma", "ema", "bb", "rsi", "macd"].forEach(remove);
    const d = indQ.data;
    const lastVal = (arr, pick = (p) => p.value) => {
      for (let i = (arr?.length ?? 0) - 1; i >= 0; i--) if (arr[i].valid !== false && pick(arr[i]) != null) return pick(arr[i]);
      return null;
    };
    const f = (v) => (v == null ? "—" : Number(v).toFixed(2));
    const lg = [];
    if (d) {
      if (overlays.sma) lg.push({ k: "SMA(20)", v: f(lastVal(d.sma)), c: COLORS.warn });
      if (overlays.ema) lg.push({ k: "EMA(20)", v: f(lastVal(d.ema)), c: COLORS.violet });
      if (overlays.bb) lg.push({ k: "BB(20, 2)", v: `${f(lastVal(d.bollinger, (p) => p.lower))} – ${f(lastVal(d.bollinger, (p) => p.upper))}`, c: "#4a6fa8" });
      if (panes.rsi) lg.push({ k: "RSI(14)", v: f(lastVal(d.rsi)), c: COLORS.accent });
      if (panes.macd) lg.push({ k: "MACD(12, 26, 9)", v: f(lastVal(d.macd, (p) => p.macd_line)), c: COLORS.accent });
    }
    setLegend(lg);
    if (!d) return;
    const line = (color, pane = 0, extra = {}) =>
      chart.addSeries(lib.LineSeries, { color, lineWidth: 1, lastValueVisible: false, priceLineVisible: false, crosshairMarkerVisible: false, ...extra }, pane);
    if (overlays.sma && d.sma) (r.sma = line(COLORS.warn)).setData(align(d.sma, candles, (p) => p.value));
    if (overlays.ema && d.ema) (r.ema = line(COLORS.violet)).setData(align(d.ema, candles, (p) => p.value));
    if (overlays.bb && d.bollinger) {
      r.bb = ["upper", "middle", "lower"].map((k) => {
        const s = line(k === "middle" ? "#76839a" : "#4a6fa8", 0, k === "middle" ? { lineStyle: 2 } : {});
        s.setData(align(d.bollinger, candles, (p) => p[k]));
        return s;
      });
    }
    let pane = 1;
    if (panes.rsi && d.rsi) {
      const s = line(COLORS.accent, pane);
      s.setData(align(d.rsi, candles, (p) => p.value));
      s.createPriceLine({ price: 70, color: "#6b2c29", lineWidth: 1, lineStyle: 2, axisLabelVisible: false });
      s.createPriceLine({ price: 30, color: "#1d5a40", lineWidth: 1, lineStyle: 2, axisLabelVisible: false });
      r.rsi = s;
      pane++;
    }
    if (panes.macd && d.macd) {
      const h = chart.addSeries(lib.HistogramSeries, { lastValueVisible: false, priceLineVisible: false }, pane);
      h.setData(align(d.macd, candles, (p) => p.histogram).map((p) => ({ ...p, color: p.value >= 0 ? "#2db57a88" : "#e5534b88" })));
      const m = line(COLORS.accent, pane);
      m.setData(align(d.macd, candles, (p) => p.macd_line));
      const sg = line(COLORS.warn, pane);
      sg.setData(align(d.macd, candles, (p) => p.signal_line));
      r.macd = [h, m, sg];
    }
  }, [ready, indQ.data, candles, overlays.sma, overlays.ema, overlays.bb, panes.rsi, panes.macd]);

  // click-to-price (reverse use: lets the ticket take last close from the crosshair click)
  useEffect(() => {
    const c = chartRef.current;
    if (!c || !onCrosshair) return;
    const h = (p) => {
      const d = p.seriesData?.get(refs.current.candle);
      if (d) onCrosshair(d);
    };
    c.chart.subscribeClick(h);
    return () => c.chart.unsubscribeClick(h);
  }, [onCrosshair, candles.length, ready]);

  return (
    <div className="relative h-full min-h-[260px] w-full overflow-hidden">
      <div ref={hud} className="num !text-left absolute left-2 top-1 z-10 pointer-events-none text-[11px]" aria-live="off" />
      <div
        ref={host}
        className="absolute inset-0"
        data-chart
        role="img"
        aria-label={`${symbol} ${interval} candlestick chart with volume${candles.length ? `, ${candles.length} bars, last close ${candles[candles.length - 1].close.toFixed(2)}` : ""}`}
      />
      {legend.length > 0 && (
        <ul className="pointer-events-none absolute left-2 top-5 z-10 flex flex-wrap gap-x-3 text-[11px] text-fg-dim" aria-label="Indicators">
          {legend.map((l) => (
            <li key={l.k} className="num !text-left">
              <span className="mr-1 inline-block h-2 w-2" style={{ background: l.c }} aria-hidden="true" />{l.k} <span className="text-fg">{l.v}</span>
            </li>
          ))}
        </ul>
      )}
      <div className="absolute right-2 top-1 z-10 flex gap-2 text-fg-faint">
        {candlesQ.loading && <span>loading…</span>}
        {candlesQ.data && !candles.length && <span>no candles for this interval yet</span>}
        {wantInd && !accessToken && <span>sign in for indicators</span>}
        {indQ.error && <span className="text-warn">indicators: {indQ.error.message}</span>}
      </div>
      {candlesQ.error && <div className="absolute inset-x-0 top-6 z-10 bg-surface"><ErrorState error={candlesQ.error} onRetry={candlesQ.reload} /></div>}
    </div>
  );
}
