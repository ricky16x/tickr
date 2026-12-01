"use client";
import { useEffect, useRef, useState } from "react";
import { CHART_THEME, COLORS } from "@/components/charts";

function toTimes(curve) {
  const times = [];
  let ok = true;
  for (const p of curve) {
    const t = Math.floor(new Date(p.timestamp).getTime() / 1000);
    if (Number.isNaN(t)) ok = false;
    times.push(t);
  }
  if (!ok) return curve.map((_, i) => 1_600_000_000 + i * 60); // index axis if timestamps are not dates
  return times;
}

/** Equity curve (pane 0) synchronised with underwater drawdown % (pane 1): one chart => shared crosshair + zoom. */
export default function BacktestChart({ curve }) {
  const host = useRef(null);
  const st = useRef({});
  const [ready, setReady] = useState(false);

  useEffect(() => {
    let disposed = false;
    let chart;
    (async () => {
      const lib = await import("lightweight-charts");
      if (disposed || !host.current) return;
      chart = lib.createChart(host.current, { ...CHART_THEME, autoSize: true });
      const eq = chart.addSeries(lib.LineSeries, { color: COLORS.accent, lineWidth: 2, priceLineVisible: false }, 0);
      const dd = chart.addSeries(lib.AreaSeries, {
        lineColor: COLORS.down, topColor: "#e5534b10", bottomColor: "#e5534b44", lineWidth: 1, priceLineVisible: false,
        priceFormat: { type: "custom", formatter: (v) => `${v.toFixed(2)}%` },
      }, 1);
      st.current = { chart, eq, dd };
      setReady(true);
    })();
    return () => {
      disposed = true;
      chart?.remove();
      st.current = {};
      setReady(false);
    };
  }, []);

  function apply() {
    const { chart, eq, dd } = st.current;
    if (!eq) return;
    const times = toTimes(curve);
    const e = [];
    const d = [];
    let last = -1;
    curve.forEach((p, i) => {
      const t = times[i];
      if (t <= last) return;
      last = t;
      e.push({ time: t, value: Number(p.equity) });
      d.push({ time: t, value: -Math.abs(Number(p.drawdown_pct)) });
    });
    eq.setData(e);
    dd.setData(d);
    chart.timeScale().fitContent();
  }
  useEffect(apply, [curve, ready]);
  return <div ref={host} className="h-full w-full" data-chart />;
}
