"use client";
import { useEffect, useRef, useState } from "react";
import type { PortfolioSnapshotPoint } from "@/types";
import { CHART_THEME, COLORS } from "@/components/charts";

/** Equity (pane 0) + cumulative return % vs first snapshot (pane 1), from real snapshots. */
export default function EquityCurve({ snapshots }: { snapshots: PortfolioSnapshotPoint[] }) {
  const host = useRef<HTMLDivElement | null>(null);
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  const state = useRef<Record<string, any>>({});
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
      const ret = chart.addSeries(
        lib.BaselineSeries,
        {
          baseValue: { type: "price", price: 0 },
          topLineColor: COLORS.up,
          bottomLineColor: COLORS.down,
          topFillColor1: "#2db57a22",
          topFillColor2: "#2db57a05",
          bottomFillColor1: "#e5534b05",
          bottomFillColor2: "#e5534b22",
          priceFormat: { type: "custom", formatter: (v: number) => `${v.toFixed(2)}%` },
          priceLineVisible: false,
        },
        1,
      );
      state.current = { chart, eq, ret };
      setReady(true);
    })();
    return () => {
      disposed = true;
      chart?.remove();
      state.current = {};
      setReady(false);
    };
  }, []);

  useEffect(() => {
    const { chart, eq, ret } = state.current;
    if (!eq || !ret || !chart) return;
    const pts: Array<{ time: number; minor: bigint }> = [];
    let last = -1;
    for (const s of [...snapshots].sort((a, b) => new Date(a.captured_at).getTime() - new Date(b.captured_at).getTime())) {
      const t = Math.floor(new Date(s.captured_at).getTime() / 1000);
      if (t <= last) continue;
      last = t;
      pts.push({ time: t, minor: BigInt(s.total_equity_minor) });
    }
    if (!pts.length) {
      eq.setData([]);
      ret.setData([]);
      return;
    }
    const base = pts[0].minor;
    eq.setData(pts.map((p) => ({ time: p.time, value: Number(p.minor) / 100 })));
    ret.setData(
      pts.map((p) => ({
        time: p.time,
        value: base === 0n ? 0 : Number(((p.minor - base) * 10000n) / base) / 100,
      })),
    );
    chart.timeScale().fitContent();
  }, [snapshots, ready]);

  return <div ref={host} className="h-full w-full" data-chart />;
}
