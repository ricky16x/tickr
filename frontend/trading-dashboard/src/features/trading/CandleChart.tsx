"use client";
import { useEffect, useMemo, useRef, useState } from "react";
import type { IndicatorPoint, IndicatorsResponse, RawCandle } from "@/types";
import { api } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useFetch, useLiveCandle, useMarketSubscription } from "@/lib/hooks";
import { CHART_THEME, COLORS } from "@/components/charts";
import { ErrorState } from "@/components/ui";

const LIMIT = 300;
const toSec = (iso: string): number => Math.floor(new Date(iso).getTime() / 1000);
const px = (minor: number | undefined): number => Number(minor ?? 0) / 100;

export interface ChartCandle {
  time: number;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
}

export interface OverlayOptions {
  ma: boolean;
  maPeriod: number;
  sma: boolean;
  ema: boolean;
  bb: boolean;
}

export interface PaneOptions {
  rsi: boolean;
  macd: boolean;
}

function mapCandles(rows: RawCandle[]): ChartCandle[] {
  const asc = [...rows].reverse();
  const out: ChartCandle[] = [];
  let last = -1;
  for (const c of asc) {
    const t = toSec(c.open_time);
    if (t <= last || Number.isNaN(t)) continue;
    last = t;
    out.push({
      time: t,
      open: c.open !== undefined ? Number(c.open) : px(c.open_minor),
      high: c.high !== undefined ? Number(c.high) : px(c.high_minor),
      low: c.low !== undefined ? Number(c.low) : px(c.low_minor),
      close: c.close !== undefined ? Number(c.close) : px(c.close_minor),
      volume: Number(c.volume ?? 0),
    });
  }
  return out;
}

/** Rolling moving-point average computed directly over bars (starts immediately from bar 1). */
export function computeMovingAverage(candles: ChartCandle[], period: number): Array<{ time: number; value: number }> {
  const n = Math.max(1, period);
  const out: Array<{ time: number; value: number }> = [];
  let sum = 0;
  for (let i = 0; i < candles.length; i++) {
    sum += candles[i].close;
    if (i >= n) sum -= candles[i - n].close;
    const count = Math.min(i + 1, n);
    out.push({ time: candles[i].time, value: sum / count });
  }
  return out;
}

function align(
  series: IndicatorPoint[],
  candles: ChartCandle[],
  pick: (p: IndicatorPoint) => number | null | undefined,
): Array<{ time: number; value: number }> {
  if (!series?.length || !candles?.length) return [];
  const out: Array<{ time: number; value: number }> = [];
  if (series.length === candles.length) {
    for (let i = 0; i < series.length; i++) {
      const p = series[i];
      const v = pick(p);
      if (v !== null && v !== undefined && (p.valid === undefined || p.valid)) {
        out.push({ time: candles[i].time, value: v });
      }
    }
    return out;
  }
  const byTime = new Map(candles.map((c) => [String(c.time), c.time]));
  const n = Math.min(series.length, candles.length);
  const cOff = candles.length - n;
  const sOff = series.length - n;
  for (let i = 0; i < n; i++) {
    const p = series[sOff + i];
    const t = (p.timestamp ? byTime.get(String(p.timestamp)) : undefined) ?? candles[cOff + i]?.time;
    if (t === undefined) continue;
    const v = pick(p);
    if (v !== null && v !== undefined && (p.valid === undefined || p.valid)) out.push({ time: t, value: v });
  }
  return out;
}

export default function CandleChart({
  symbol,
  interval,
  overlays,
  panes,
  onCrosshair,
}: {
  symbol: string;
  interval: string;
  overlays: OverlayOptions;
  panes: PaneOptions;
  onCrosshair?: (bar: ChartCandle) => void;
}) {
  const host = useRef<HTMLDivElement | null>(null);
  const hud = useRef<HTMLDivElement | null>(null);
  const [legend, setLegend] = useState<Array<{ k: string; v: string; c: string }>>([]);
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  const chartRef = useRef<{ chart: any; lib: any } | null>(null);
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  const refs = useRef<Record<string, any>>({});
  const dataRef = useRef<ChartCandle[]>([]);
  const [ready, setReady] = useState(false);
  const { accessToken } = useAuth();
  useMarketSubscription("candles", symbol ? [symbol] : []);

  const candlesQ = useFetch(
    (signal) => api.candles(symbol, { interval, limit: LIMIT }, signal),
    [symbol, interval],
    { enabled: !!symbol },
  );
  const candles = useMemo(() => (candlesQ.data ? mapCandles(candlesQ.data.candles ?? []) : []), [candlesQ.data]);

  const wantRemoteInd = overlays.sma || overlays.ema || overlays.bb || panes.rsi || panes.macd;
  const candleKey = candles.length ? `${candles.length}:${candles[0].time}:${candles[candles.length - 1].time}` : "";
  const indQ = useFetch<IndicatorsResponse>(
    (signal) =>
      api.indicators(
        {
          symbol,
          interval,
          candles: candles.map((c) => ({
            open_time: String(c.time),
            open: c.open,
            high: c.high,
            low: c.low,
            close: c.close,
            volume: c.volume,
          })),
          indicators: ["SMA", "EMA", "RSI", "MACD", "BOLLINGER"],
        },
        signal,
      ),
    [symbol, interval, candleKey],
    { enabled: !!symbol && !!accessToken && !!wantRemoteInd && candles.length > 0 },
  );

  useEffect(() => {
    let disposed = false;
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    let chart: any;
    let ro: ResizeObserver | null = null;
    (async () => {
      const lib = await import("lightweight-charts");
      if (disposed || !host.current) return;
      chart = lib.createChart(host.current, {
        ...CHART_THEME,
        // Keep early-session charts (a handful of bars) from stretching one candle across the pane.
        timeScale: { ...CHART_THEME.timeScale, maxBarSpacing: 28 },
        autoSize: true,
      });
      chartRef.current = { chart, lib };
      const candle = chart.addSeries(lib.CandlestickSeries, {
        upColor: COLORS.up,
        downColor: COLORS.down,
        wickUpColor: COLORS.up,
        wickDownColor: COLORS.down,
        borderVisible: false,
      });
      const vol = chart.addSeries(lib.HistogramSeries, {
        priceFormat: { type: "volume" },
        priceScaleId: "vol",
        lastValueVisible: false,
        priceLineVisible: false,
      });
      vol.priceScale().applyOptions({ scaleMargins: { top: 0.82, bottom: 0 } });
      refs.current = { candle, vol };

      ro = new ResizeObserver((entries) => {
        const entry = entries[0];
        if (!entry || !chart) return;
        const w = Math.floor(entry.contentRect.width);
        const h = Math.floor(entry.contentRect.height);
        if (w > 0 && h > 0) chart.applyOptions({ width: w, height: h });
      });
      ro.observe(host.current);

      // eslint-disable-next-line @typescript-eslint/no-explicit-any
      chart.subscribeCrosshairMove((p: any) => {
        const d = p.seriesData?.get(candle) as ChartCandle | undefined;
        const v = p.seriesData?.get(vol) as { value?: number } | undefined;
        if (!hud.current) return;
        const bar = d ?? dataRef.current[dataRef.current.length - 1];
        if (!bar) {
          hud.current.textContent = "";
          return;
        }
        const dir = bar.close >= bar.open ? "up" : "down";
        hud.current.className = `num text-left absolute left-2 top-1 z-10 pointer-events-none text-[11px] ${dir}`;
        hud.current.textContent = `O ${bar.open.toFixed(2)}  H ${bar.high.toFixed(2)}  L ${bar.low.toFixed(2)}  C ${bar.close.toFixed(2)}  V ${(
          v?.value ??
          bar.volume ??
          0
        ).toLocaleString("en-US")}`;
      });
      setReady(true);
    })();
    return () => {
      disposed = true;
      ro?.disconnect();
      chartRef.current = null;
      refs.current = {};
      chart?.remove();
      setReady(false);
    };
  }, []);

  useEffect(() => {
    const r = refs.current;
    if (!r.candle) return;
    dataRef.current = candles;
    r.candle.setData(candles.map(({ time, open, high, low, close }) => ({ time, open, high, low, close })));
    r.vol.setData(candles.map((c) => ({ time: c.time, value: c.volume, color: c.close >= c.open ? "#34d39955" : "#f8717155" })));
    chartRef.current?.chart.timeScale().fitContent();
  }, [candles, ready]);

  // Live streaming candle + live moving point average update on every WS candle tick
  const live = useLiveCandle(symbol, interval);
  useEffect(() => {
    const r = refs.current;
    if (!live || !r.candle || !live.open_time) return;
    const t = toSec(live.open_time);
    if (Number.isNaN(t)) return;
    const last = dataRef.current[dataRef.current.length - 1];
    if (last && t < last.time) return;
    const bar: ChartCandle = {
      time: t,
      open: Number(live.open ?? px(live.open_minor)),
      high: Number(live.high ?? px(live.high_minor)),
      low: Number(live.low ?? px(live.low_minor)),
      close: Number(live.close ?? px(live.close_minor)),
      volume: Number(live.volume ?? 0),
    };
    r.candle.update({ time: bar.time, open: bar.open, high: bar.high, low: bar.low, close: bar.close });
    r.vol.update({ time: t, value: bar.volume, color: bar.close >= bar.open ? "#34d39955" : "#f8717155" });
    if (!last || t > last.time) dataRef.current = [...dataRef.current, bar];
    else dataRef.current[dataRef.current.length - 1] = { ...last, ...bar };

    if (r.ma && overlays.ma) {
      const period = Math.max(1, overlays.maPeriod);
      const slice = dataRef.current.slice(-period);
      const avg = slice.reduce((acc, pt) => acc + pt.close, 0) / slice.length;
      r.ma.update({ time: t, value: avg });
    }
  }, [live, overlays.ma, overlays.maPeriod]);

  // Indicator overlays (including immediate live Moving Point Average) + sub-panes
  useEffect(() => {
    const c = chartRef.current;
    if (!c) return;
    const { chart, lib } = c;
    const r = refs.current;
    const remove = (k: string) => {
      const items = Array.isArray(r[k]) ? r[k] : r[k] ? [r[k]] : [];
      // eslint-disable-next-line @typescript-eslint/no-explicit-any
      items.forEach((s: any) => chart.removeSeries(s));
      delete r[k];
    };
    ["ma", "sma", "ema", "bb", "rsi", "macd"].forEach(remove);
    if (!candles.length) {
      setLegend([]);
      return;
    }

    const d = indQ.data;
    const lastVal = (arr: IndicatorPoint[] | undefined, pick: (p: IndicatorPoint) => number | null | undefined = (p) => p.value) => {
      for (let i = (arr?.length ?? 0) - 1; i >= 0; i--) {
        if (arr![i].valid !== false && pick(arr![i]) != null) return pick(arr![i])!;
      }
      return null;
    };
    const f = (v: number | null | undefined) => (v == null ? "—" : Number(v).toFixed(2));
    const lg: Array<{ k: string; v: string; c: string }> = [];

    const line = (color: string, pane = 0, extra: Record<string, unknown> = {}) =>
      chart.addSeries(
        lib.LineSeries,
        { color, lineWidth: 1.5, lastValueVisible: false, priceLineVisible: false, crosshairMarkerVisible: false, ...extra },
        pane,
      );

    if (overlays.ma) {
      const maPts = computeMovingAverage(candles, overlays.maPeriod);
      r.ma = line(COLORS.ma, 0, { lineWidth: 2, title: `MA(${overlays.maPeriod})` });
      r.ma.setData(maPts);
      lg.push({ k: `MA(${overlays.maPeriod})`, v: f(maPts[maPts.length - 1]?.value), c: COLORS.ma });
    }

    if (overlays.sma) {
      const smaPts = d?.sma?.length ? align(d.sma, candles, (p) => p.value) : [];
      const fallbackPts = smaPts.length ? smaPts : computeMovingAverage(candles, 20);
      r.sma = line(COLORS.warn, 0, { lineWidth: 1 });
      r.sma.setData(fallbackPts);
      lg.push({ k: "SMA(20)", v: f(fallbackPts[fallbackPts.length - 1]?.value), c: COLORS.warn });
    }

    if (d) {
      if (overlays.ema && d.ema) {
        const pts = align(d.ema, candles, (p) => p.value);
        r.ema = line(COLORS.violet, 0, { lineWidth: 1 });
        r.ema.setData(pts);
        lg.push({ k: "EMA(20)", v: f(lastVal(d.ema)), c: COLORS.violet });
      }
      if (overlays.bb && d.bollinger) {
        r.bb = (["upper", "middle", "lower"] as const).map((k) => {
          const s = line(k === "middle" ? "#85858f" : "#4a6fa8", 0, k === "middle" ? { lineStyle: 2, lineWidth: 1 } : { lineWidth: 1 });
          s.setData(align(d.bollinger!, candles, (p) => p[k]));
          return s;
        });
        lg.push({
          k: "BB(20, 2)",
          v: `${f(lastVal(d.bollinger, (p) => p.lower))} – ${f(lastVal(d.bollinger, (p) => p.upper))}`,
          c: "#4a6fa8",
        });
      }
      let pane = 1;
      if (panes.rsi && d.rsi) {
        const s = line(COLORS.accent, pane, { lineWidth: 1.25 });
        s.setData(align(d.rsi, candles, (p) => p.value));
        s.createPriceLine({ price: 70, color: "#7f1d1d", lineWidth: 1, lineStyle: 2, axisLabelVisible: false });
        s.createPriceLine({ price: 30, color: "#065f46", lineWidth: 1, lineStyle: 2, axisLabelVisible: false });
        r.rsi = s;
        lg.push({ k: "RSI(14)", v: f(lastVal(d.rsi)), c: COLORS.accent });
        pane++;
      }
      if (panes.macd && d.macd) {
        const h = chart.addSeries(lib.HistogramSeries, { lastValueVisible: false, priceLineVisible: false }, pane);
        h.setData(align(d.macd, candles, (p) => p.histogram).map((p) => ({ ...p, color: p.value >= 0 ? "#34d39988" : "#f8717188" })));
        const m = line(COLORS.accent, pane, { lineWidth: 1.25 });
        m.setData(align(d.macd, candles, (p) => p.macd_line));
        const sg = line(COLORS.warn, pane, { lineWidth: 1 });
        sg.setData(align(d.macd, candles, (p) => p.signal_line));
        r.macd = [h, m, sg];
        lg.push({ k: "MACD(12, 26, 9)", v: f(lastVal(d.macd, (p) => p.macd_line)), c: COLORS.accent });
      }
    }
    setLegend(lg);
  }, [ready, indQ.data, candles, overlays.ma, overlays.maPeriod, overlays.sma, overlays.ema, overlays.bb, panes.rsi, panes.macd]);

  useEffect(() => {
    const c = chartRef.current;
    if (!c || !onCrosshair) return;
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    const h = (p: any) => {
      const d = p.seriesData?.get(refs.current.candle) as ChartCandle | undefined;
      if (d) onCrosshair(d);
    };
    c.chart.subscribeClick(h);
    return () => c.chart.unsubscribeClick(h);
  }, [onCrosshair, candles.length, ready]);

  return (
    <div className="relative h-full min-h-[220px] w-full overflow-hidden">
      <div ref={hud} className="num text-left absolute left-2 top-1 z-10 pointer-events-none text-[11px]" aria-live="off" />
      <div
        ref={host}
        className="absolute inset-0"
        data-chart
        role="img"
        aria-label={`${symbol} ${interval} candlestick chart with volume${
          candles.length ? `, ${candles.length} bars, last close ${candles[candles.length - 1].close.toFixed(2)}` : ""
        }`}
      />
      {legend.length > 0 && (
        <ul className="pointer-events-none absolute left-2 top-5 z-10 flex flex-wrap gap-x-3 text-[11px] text-fg-dim" aria-label="Indicators">
          {legend.map((l) => (
            <li key={l.k} className="num text-left">
              <span className="mr-1 inline-block h-2 w-2" style={{ background: l.c }} aria-hidden="true" />
              {l.k} <span className="text-fg">{l.v}</span>
            </li>
          ))}
        </ul>
      )}
      <div className="absolute right-2 top-1 z-10 flex gap-2 text-fg-faint">
        {candlesQ.loading && <span>loading…</span>}
        {candlesQ.data && !candles.length && <span>no candles for this interval yet</span>}
        {(overlays.ema || overlays.bb || panes.rsi || panes.macd) && !accessToken && <span>sign in for EMA/BB/RSI/MACD</span>}
        {indQ.error && <span className="text-warn">indicators: {indQ.error.message}</span>}
      </div>
      {candlesQ.error && (
        <div className="absolute inset-x-0 top-6 z-10 bg-surface">
          <ErrorState error={candlesQ.error} onRetry={candlesQ.reload} />
        </div>
      )}
    </div>
  );
}
