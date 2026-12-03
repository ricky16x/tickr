"use client";
import { useEffect, useRef } from "react";

/** Resolve a ref-held chart container to a stable ResizeObserver-driven size. */
function useAutoSize(ref, cb) {
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const ro = new ResizeObserver(() => cb(el.clientWidth, el.clientHeight));
    ro.observe(el);
    return () => ro.disconnect();
  }, [ref, cb]);
}

export const CHART_THEME = {
  layout: { background: { color: "#10141b" }, textColor: "#8591a3", fontFamily: "ui-monospace, Menlo, monospace", fontSize: 11, panes: { separatorColor: "#1e2631" } },
  grid: { vertLines: { color: "#141a22" }, horzLines: { color: "#141a22" } },
  rightPriceScale: { borderColor: "#1e2631", minimumWidth: 64 },
  timeScale: { borderColor: "#1e2631", timeVisible: true, secondsVisible: false },
  crosshair: { mode: 0 },
};
export const COLORS = { up: "#2db57a", down: "#e5534b", accent: "#5b8def", warn: "#d9a441", violet: "#a78bfa", grey: "#8591a3" };

/**
 * Generic lightweight-charts host. `setup(chart, lib)` builds series and returns an
 * object whose `update(props)` is called whenever `props` change (data effects live in
 * the caller). The chart itself is created once; resize is observed.
 */
export function ChartHost({ setup, deps = [], className = "", options }) {
  const el = useRef(null);
  const api = useRef(null);
  useEffect(() => {
    let disposed = false;
    let chart;
    (async () => {
      const lib = await import("lightweight-charts");
      if (disposed || !el.current) return;
      chart = lib.createChart(el.current, { ...CHART_THEME, ...options, autoSize: true });
      api.current = setup(chart, lib);
      api.current?.ready?.();
    })();
    return () => {
      disposed = true;
      api.current = null;
      chart?.remove();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps);
  return <div ref={el} className={`h-full w-full ${className}`} data-chart />;
}

/** DPR-aware canvas helper for custom renderers (bars, sparklines). */
export function useCanvas(draw, deps) {
  const ref = useRef(null);
  const size = useRef({ w: 0, h: 0 });
  const paint = () => {
    const c = ref.current;
    if (!c) return;
    const dpr = window.devicePixelRatio || 1;
    const { w, h } = size.current;
    if (!w || !h) return;
    c.width = Math.round(w * dpr);
    c.height = Math.round(h * dpr);
    const ctx = c.getContext("2d");
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, h);
    draw(ctx, w, h);
  };
  useEffect(() => {
    const c = ref.current;
    if (!c) return;
    const ro = new ResizeObserver(() => {
      size.current = { w: c.clientWidth, h: c.clientHeight };
      paint();
    });
    ro.observe(c);
    return () => ro.disconnect();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  useEffect(paint, deps); // eslint-disable-line react-hooks/exhaustive-deps
  return ref;
}

/** Sparkline drawn on canvas from real sampled values. `values` may contain nulls (gaps). */
export function Sparkline({ values, color = COLORS.accent, height = 28 }) {
  const ref = useCanvas(
    (ctx, w, h) => {
      const pts = values.filter((v) => v !== null && v !== undefined);
      if (pts.length < 2) return;
      let min = Math.min(...pts);
      let max = Math.max(...pts);
      if (min === max) {
        min -= 1;
        max += 1;
      }
      ctx.strokeStyle = color;
      ctx.lineWidth = 1.25;
      ctx.beginPath();
      let started = false;
      values.forEach((v, i) => {
        if (v === null || v === undefined) {
          started = false;
          return;
        }
        const x = (i / (values.length - 1)) * (w - 2) + 1;
        const y = h - 2 - ((v - min) / (max - min)) * (h - 4);
        if (!started) (ctx.moveTo(x, y), (started = true));
        else ctx.lineTo(x, y);
      });
      ctx.stroke();
    },
    [values, color],
  );
  return <canvas ref={ref} style={{ width: "100%", height }} aria-hidden="true" />;
}

/** Grouped horizontal bar comparison on canvas: one row per run, one panel per metric. */
export function ComparisonChart({ entries, metrics }) {
  const ref = useCanvas(
    (ctx, w, h) => {
      if (!entries.length) return;
      const colW = w / metrics.length;
      const rowH = (h - 20) / entries.length;
      ctx.font = "11px ui-monospace, Menlo, monospace";
      metrics.forEach((m, mi) => {
        const x0 = mi * colW;
        ctx.fillStyle = "#8591a3";
        ctx.textAlign = "left";
        ctx.fillText(m.label, x0 + 6, 12);
        const vals = entries.map((e) => Number(e[m.key]) || 0);
        const maxAbs = Math.max(...vals.map(Math.abs), 1e-9);
        const mid = x0 + colW * (vals.some((v) => v < 0) ? 0.5 : 0.08);
        const span = (vals.some((v) => v < 0) ? colW * 0.42 : colW * 0.7) - 8;
        ctx.strokeStyle = "#1e2631";
        ctx.beginPath();
        ctx.moveTo(mid + 0.5, 18);
        ctx.lineTo(mid + 0.5, h);
        ctx.stroke();
        vals.forEach((v, i) => {
          const len = (Math.abs(v) / maxAbs) * span;
          const y = 20 + i * rowH + rowH * 0.2;
          const good = m.higherIsBetter ? v >= 0 : v <= 0;
          ctx.fillStyle = m.neutral ? COLORS.accent : good ? COLORS.up : COLORS.down;
          ctx.fillRect(v >= 0 ? mid : mid - len, y, Math.max(len, 1), rowH * 0.6);
          ctx.fillStyle = "#d7dee8";
          ctx.textAlign = v >= 0 ? "left" : "right";
          ctx.fillText(v.toFixed(2), v >= 0 ? mid + len + 4 : mid - len - 4, y + rowH * 0.45);
        });
      });
    },
    [entries, metrics],
  );
  return <canvas ref={ref} style={{ width: "100%", height: Math.max(80, entries.length * 28 + 24) }} role="img" aria-label="Strategy comparison bars" />;
}
