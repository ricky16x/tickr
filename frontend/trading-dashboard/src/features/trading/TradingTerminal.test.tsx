import { act, fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Instrument } from "@/types";

const inst: Instrument = {
  id: "NSE-SIM:RELIANCE",
  symbol: "RELIANCE",
  exchange_id: "NSE-SIM",
  name: "Reliance Sim",
  currency: "INR",
  lot_size: 1,
  tick_size_minor: 5,
  trading_status: "ACTIVE",
};

vi.mock("next/navigation", () => ({
  useRouter: () => ({ replace: vi.fn(), push: vi.fn() }),
  useSearchParams: () => new URLSearchParams(),
}));

vi.mock("lightweight-charts", () => {
  const mkSeries = () => ({
    setData: vi.fn(),
    update: vi.fn(),
    priceScale: () => ({ applyOptions: vi.fn() }),
    createPriceLine: vi.fn(),
  });
  return {
    CandlestickSeries: "Candlestick",
    HistogramSeries: "Histogram",
    LineSeries: "Line",
    createChart: () => ({
      addSeries: () => mkSeries(),
      removeSeries: vi.fn(),
      priceScale: () => ({ applyOptions: vi.fn() }),
      timeScale: () => ({ fitContent: vi.fn() }),
      subscribeCrosshairMove: vi.fn(),
      subscribeClick: vi.fn(),
      unsubscribeClick: vi.fn(),
      applyOptions: vi.fn(),
      remove: vi.fn(),
    }),
  };
});

vi.mock("@/lib/auth", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/auth")>();
  return { ...actual, useAuth: () => ({ accessToken: "t", user: null, ready: true, login: vi.fn(), register: vi.fn(), logout: vi.fn() }) };
});
vi.mock("@/lib/instruments", () => ({
  useInstruments: () => ({ list: [inst], loading: false, error: null }),
  findInstrument: () => inst,
}));
vi.mock("@/lib/api", () => ({
  api: {
    quote: vi.fn().mockResolvedValue({ quote: { last_price: "2945.00" } }),
    sessions: vi.fn().mockResolvedValue({ sessions: [{ exchange_id: "NSE-SIM", state: "OPEN", logical_time: "2026-12-01T04:00:00Z" }] }),
    depth: vi.fn().mockResolvedValue({ bids: [], asks: [] }),
    matchingBook: vi.fn().mockResolvedValue({ bids: [], asks: [] }),
    candles: vi.fn().mockResolvedValue({ candles: [] }),
    indicators: vi.fn().mockResolvedValue({}),
    orders: vi.fn().mockResolvedValue({ orders: [] }),
    allOrders: vi.fn().mockResolvedValue([]),
    positions: vi.fn().mockResolvedValue({ positions: [] }),
    balance: vi.fn().mockResolvedValue({ accounts: [{ currency: "INR", available: "100000.00" }] }),
  },
  newIdempotencyKey: vi.fn(() => "idem-1"),
}));

import { computeMovingAverage } from "./CandleChart";
import TradingTerminal from "./TradingTerminal";

beforeEach(() => {
  localStorage.clear();
  vi.clearAllMocks();
});

describe("computeMovingAverage", () => {
  it("computes rolling moving-point average starting from bar 1", () => {
    const candles = [
      { time: 1, open: 10, high: 10, low: 10, close: 10, volume: 100 },
      { time: 2, open: 20, high: 20, low: 20, close: 20, volume: 100 },
      { time: 3, open: 30, high: 30, low: 30, close: 30, volume: 100 },
      { time: 4, open: 50, high: 50, low: 50, close: 50, volume: 100 },
    ];
    expect(computeMovingAverage(candles, 2)).toEqual([
      { time: 1, value: 10 },
      { time: 2, value: 15 },
      { time: 3, value: 25 },
      { time: 4, value: 40 },
    ]);
  });
});

describe("TradingTerminal", () => {
  it("renders resizable splitters, resets sizes, toggles MA period, and opens Trading Info dialog", async () => {
    localStorage.setItem(
      "tickr.trading.layout.v2",
      JSON.stringify({ chartHeight: 600, bookWidth: 360, ticketWidth: 380 }),
    );
    await act(async () => {
      render(<TradingTerminal />);
      await Promise.resolve();
    });

    expect(screen.getByRole("separator", { name: /resize chart height/i })).toBeInTheDocument();
    expect(screen.getByRole("separator", { name: /resize order book width/i })).toBeInTheDocument();
    expect(screen.getByRole("separator", { name: /resize order ticket width/i })).toBeInTheDocument();

    const chartBox = screen.getByRole("separator", { name: /resize chart height/i }).previousElementSibling as HTMLElement;
    expect(chartBox.style.height).toBe("600px");

    fireEvent.click(screen.getByRole("button", { name: /reset size/i }));
    expect(chartBox.style.height).toBe("420px");

    const maSelect = screen.getByLabelText(/ma period/i) as HTMLSelectElement;
    expect(maSelect.value).toBe("9");
    fireEvent.change(maSelect, { target: { value: "50" } });
    expect(maSelect.value).toBe("50");

    fireEvent.click(screen.getByRole("button", { name: /trading info/i }));
    const dialog = screen.getByRole("dialog", { name: /trading info/i });
    expect(dialog).toBeInTheDocument();
    expect(dialog).toHaveTextContent(/How to Book \(Buy\)/i);
    expect(dialog).toHaveTextContent(/How to Sell/i);
    expect(dialog).toHaveTextContent(/STOP_LIMIT/i);

    fireEvent.keyDown(window, { key: "Escape" });
    expect(screen.queryByRole("dialog", { name: /trading info/i })).not.toBeInTheDocument();

    expect(screen.getByText("IST")).toBeInTheDocument();
    expect(screen.getByText(/EST|EDT/)).toBeInTheDocument();
    const hlBar = screen.getByLabelText(/timeframe highs and lows/i);
    expect(hlBar).toHaveTextContent("1m");
    expect(hlBar).toHaveTextContent("1h");
    expect(hlBar).toHaveTextContent("1d");
    expect(hlBar).toHaveTextContent("ALL");
  });
});
