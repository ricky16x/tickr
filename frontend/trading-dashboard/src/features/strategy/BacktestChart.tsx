"use client";
import { useEffect, useRef, useState } from "react";
import type { EquityCurvePoint } from "@/types";
import { CHART_THEME, COLORS } from "@/components/charts";

function toTimes(curve: EquityCurvePoint[]): number[] {
  const times: number[] = [];
  let ok = true;
  for (const p of curve) {
    const t = Math.floor(new Date(p.timestamp).getTime() / 1000);
    if (Number.isNaN(t)) ok = false;
    times.push(t);
  }
  if (!ok) return curve.map((_, i) => 1_600_000_000 + i * 60);
  return times;
}

/** Equity curve (pane 0) synchronised with underwater drawdown % (pane 1). */
export default function BacktestChart({ curve }: { curve: EquityCurvePoint[] }) {
  const host = useRef<HTMLDivElement | null>(null);
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  const st = useRef<Record<string, any>>({});
  const [ready, setReady] = useState(false);

  useEffect(() => {
    let disposed = false;
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    let chart: any;
    (async () => {
      const lib = await import("lightweight-charts");
      if (disposed || !host.current) return;
      chart = lib.createChart(host.current, { ...CHART_THEME, autoSize: true });
      const eq = chart.addSeries(lib.LineSeries, { color: COLORS.accent, lineWidth: 2, priceLineVisible: false }, 0);
      const dd = chart.addSeries(
        lib.AreaSeries,
        {
          lineColor: COLORS.down,
          topColor: "#e5534b10",
          bottomColor: "#e5534b44",
          lineWidth: 1,
          priceLineVisible: false,
          priceFormat: { type: "custom", formatter: (v: number) => `${v.toFixed(2)}%` },
        },
        1,
      );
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

  useEffect(() => {
    const { chart, eq, dd } = st.current;
    if (!eq || !dd || !chart) return;
    const times = toTimes(curve);
    const e: Array<{ time: number; value: number }> = [];
    const d: Array<{ time: number; value: number }> = [];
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
  }, [curve, ready]);

  return <div ref={host} className="h-full w-full" data-chart />;
}
