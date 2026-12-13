import { act, renderHook } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { PositionRecord } from "@/types";
import { useLivePositions } from "./hooks";
import { normalizePct, signOf } from "./money";
import { quotes } from "./ws";

beforeEach(() => {
  vi.stubGlobal("WebSocket", class { readyState = 0; send() {} close() {} });
});

describe("useLivePositions", () => {
  it("re-marks positions on every quote tick and keeps large P&L signed", () => {
    const rows = [
      { instrument_id: "NSE-SIM:TCS", symbol: "TCS", currency: "INR", total_quantity: 10, avg_cost: "1000.00", avg_cost_minor: 100000 },
    ] as unknown as PositionRecord[];
    const { result } = renderHook(() => useLivePositions(rows));
    act(() => quotes.setMany([["TCS", { last: "1100.00", dir: 1 } as never]]));
    expect(result.current[0].market_price).toBe("1100.00");
    act(() => quotes.setMany([["TCS", { last: "1200.00", dir: 1 } as never]]));
    expect(result.current[0].market_price).toBe("1200.00");
    expect(result.current[0].unrealized_pnl).toBe("2000.00");
    expect(signOf(result.current[0].unrealized_pnl)).toBe(1);
  });
});

describe("normalizePct", () => {
  it("strips the backend percent suffix", () => {
    expect(Number(normalizePct("-1.25%"))).toBe(-1.25);
    expect(normalizePct("0.50")).toBe("0.50");
    expect(normalizePct(undefined)).toBeUndefined();
  });
});
