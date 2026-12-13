"use client";
import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import type { LiveQuote, PortfolioAccountSummary, PositionRecord, RawCandle, TapeEntry } from "@/types";
import { useAuth } from "./auth";
import { minorToDecimal, parseDecimalToMinor, toBigInt } from "./money";
import {
  books,
  liveCandles,
  ManagedSocket,
  privateEvents,
  quotes,
  resetPrivateEvents,
  type SocketStats,
  startPrivateFeeds,
  stopPrivateFeeds,
  subscribeMarket,
  tape,
  type PrivateEventsState,
} from "./ws";

export interface FetchState<T> {
  data: T | null;
  error: (Error & { status?: number }) | null;
  loading: boolean;
  reload: () => void;
}

/**
 * Fetch hook with AbortController cancellation. `fn(signal)` is re-run when `deps`
 * change; a stale in-flight request is aborted so rapid symbol switches never race.
 */
export function useFetch<T>(
  fn: (signal: AbortSignal) => Promise<T>,
  deps: readonly unknown[],
  { enabled = true, refreshMs = 0 }: { enabled?: boolean; refreshMs?: number } = {},
): FetchState<T> {
  const [state, setState] = useState<{ data: T | null; error: (Error & { status?: number }) | null; loading: boolean }>({
    data: null,
    error: null,
    loading: enabled,
  });
  const fnRef = useRef(fn);
  fnRef.current = fn;
  const [tick, setTick] = useState(0);
  const reload = useCallback(() => setTick((t) => t + 1), []);

  useEffect(() => {
    if (!enabled) {
      setState({ data: null, error: null, loading: false });
      return;
    }
    const ac = new AbortController();
    setState((s) => ({ ...s, loading: true }));
    fnRef
      .current(ac.signal)
      .then((data) => {
        if (!ac.signal.aborted) setState({ data, error: null, loading: false });
      })
      .catch((error: unknown) => {
        const err = error as Error & { status?: number };
        if (ac.signal.aborted || err?.name === "AbortError") return;
        setState((s) => ({ data: s.data, error: err, loading: false }));
      });
    return () => ac.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, tick, ...deps]);

  useEffect(() => {
    if (!refreshMs || !enabled) return;
    const id = setInterval(reload, refreshMs);
    return () => clearInterval(id);
  }, [refreshMs, enabled, reload]);

  return { ...state, reload };
}

const noopSub = () => () => {};

export function useQuote(symbol?: string): LiveQuote | undefined {
  return useSyncExternalStore(
    useCallback((l) => (symbol ? quotes.subscribeKey(symbol, l) : noopSub()), [symbol]),
    () => (symbol ? quotes.get(symbol) : undefined),
    () => undefined,
  );
}

export function useBook(symbol?: string): Record<string, unknown> | undefined {
  return useSyncExternalStore(
    useCallback((l) => (symbol ? books.subscribeKey(symbol, l) : noopSub()), [symbol]),
    () => (symbol ? books.get(symbol) : undefined),
    () => undefined,
  );
}

export function useTape(symbol?: string): TapeEntry[] | undefined {
  return useSyncExternalStore(
    useCallback((l) => (symbol ? tape.subscribeKey(symbol, l) : noopSub()), [symbol]),
    () => (symbol ? tape.get(symbol) : undefined),
    () => undefined,
  );
}

export function useLiveCandle(symbol?: string, interval?: string): RawCandle | undefined {
  const key = `${symbol ?? ""}|${interval ?? ""}`;
  return useSyncExternalStore(
    useCallback((l) => (symbol && interval ? liveCandles.subscribeKey(key, l) : noopSub()), [key, symbol, interval]),
    () => (symbol && interval ? liveCandles.get(key) : undefined),
    () => undefined,
  );
}

/** Subscribe the market socket to channel/symbol(s) while mounted. */
export function useMarketSubscription(channel: string, symbols?: string[]): void {
  const key = (symbols || []).join(",");
  useEffect(() => {
    const offs = (key ? key.split(",") : []).map((s) => subscribeMarket(channel, s));
    return () => offs.forEach((o) => o());
  }, [channel, key]);
}

const IDLE_STATS: SocketStats = { state: "idle", lastMessageAt: 0, msgPerSec: 0, reconnects: 0, lastBatch: 0 };

export function useSocketStats(socket: ManagedSocket): SocketStats {
  return useSyncExternalStore(socket.stats.subscribe, socket.stats.get, () => IDLE_STATS);
}

export function usePrivateEvents(): PrivateEventsState {
  return useSyncExternalStore(privateEvents.subscribe, privateEvents.get, privateEvents.get);
}

/** Start authenticated order/portfolio sockets while signed in; stop and clear on sign-out. */
export function usePrivateFeeds(): void {
  const { accessToken, user } = useAuth();
  const uid = user?.id ?? null;
  useEffect(() => {
    if (accessToken) {
      startPrivateFeeds();
    } else {
      stopPrivateFeeds();
      resetPrivateEvents();
    }
  }, [accessToken, uid]);
}

/**
 * Re-run `reload` when private events of a family arrive (WS is the invalidation
 * signal; the REST endpoint stays the source of truth). Throttled to ~4/s.
 */
export function useReloadOnEvents(family: "orders" | "portfolio", reload: () => void): void {
  const ev = usePrivateEvents();
  const n = ev[family];
  const lastCount = useRef(n);
  const lastRunAt = useRef(0);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const reloadRef = useRef(reload);
  reloadRef.current = reload;

  useEffect(() => {
    if (n === lastCount.current) return;
    lastCount.current = n;
    const elapsed = Date.now() - lastRunAt.current;
    if (elapsed >= 250) {
      if (timer.current) clearTimeout(timer.current);
      timer.current = null;
      lastRunAt.current = Date.now();
      reloadRef.current();
    } else if (!timer.current) {
      timer.current = setTimeout(() => {
        timer.current = null;
        lastRunAt.current = Date.now();
        reloadRef.current();
      }, 250 - elapsed);
    }
  }, [n]);

  useEffect(
    () => () => {
      if (timer.current) clearTimeout(timer.current);
    },
    [],
  );
}

export function useNow(ms = 1000): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), ms);
    return () => clearInterval(id);
  }, [ms]);
  return now;
}

/** Register a global keyboard shortcut ignoring typing contexts unless `allowInInput`. */
export function useHotkey(
  key: string,
  handler: (ev: KeyboardEvent) => void,
  { allowInInput = false }: { allowInInput?: boolean } = {},
): void {
  const ref = useRef(handler);
  ref.current = handler;
  useEffect(() => {
    const on = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey) return;
      const target = e.target as HTMLElement | null;
      const tag = target?.tagName;
      const typing = tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || target?.isContentEditable;
      if (typing && !allowInInput) return;
      if (e.key.toLowerCase() === key.toLowerCase()) ref.current(e);
    };
    window.addEventListener("keydown", on);
    return () => window.removeEventListener("keydown", on);
  }, [key, allowInInput]);
}

const LS = "tickr.watchlists.v1";

export function useLocalJSON<T>(key: string, initial: T): [T, (updater: T | ((prev: T) => T)) => void] {
  const [v, setV] = useState<T>(initial);
  const initialRef = useRef(initial);
  initialRef.current = initial;

  useEffect(() => {
    try {
      const raw = window.localStorage.getItem(key);
      setV(raw ? (JSON.parse(raw) as T) : initialRef.current);
    } catch {
      setV(initialRef.current);
    }
  }, [key]);

  const setAndPersist = useCallback(
    (updater: T | ((prev: T) => T)) => {
      setV((prev) => {
        const next = typeof updater === "function" ? (updater as (p: T) => T)(prev) : updater;
        try {
          window.localStorage.setItem(key, JSON.stringify(next));
        } catch {}
        return next;
      });
    },
    [key],
  );

  return [v, setAndPersist];
}
export { LS as WATCHLIST_KEY };

/** Value that updates at most once per `ms` (trailing edge) to cap refetch rates. */
export function useThrottled<T>(value: T, ms: number): T {
  const [v, setV] = useState<T>(value);
  const last = useRef(0);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => {
    const wait = ms - (Date.now() - last.current);
    if (timer.current) clearTimeout(timer.current);
    if (wait <= 0) {
      last.current = Date.now();
      setV(value);
    } else {
      timer.current = setTimeout(() => {
        last.current = Date.now();
        setV(value);
      }, wait);
    }
    return () => {
      if (timer.current) clearTimeout(timer.current);
    };
  }, [value, ms]);
  return v;
}

/**
 * Re-renders on any quote change. Returns a fresh Map per store version: the store mutates one Map
 * in place, so returning it directly would make every `useMemo([quotes])` consumer go stale.
 */
export function useAllQuotes(): Map<string, LiveQuote> {
  const version = useSyncExternalStore(quotes.subscribeAny, quotes.version, () => 0);
  // eslint-disable-next-line react-hooks/exhaustive-deps
  return useMemo(() => new Map(quotes.all()), [version]);
}

/**
 * Subscribe to live quotes for all held positions and compute real-time mark price,
 * market value, and unrealized P&L in exact BigInt minor units on every WS tick.
 */
export function useLivePositions(rawPositions: PositionRecord[] | undefined): PositionRecord[] {
  const symbols = useMemo(() => {
    const set = new Set<string>();
    for (const p of rawPositions ?? []) {
      if (p.total_quantity !== 0 && p.symbol) set.add(p.symbol);
    }
    return [...set].sort();
  }, [rawPositions]);

  useMarketSubscription("quotes", symbols);
  const liveQuotes = useAllQuotes();

  return useMemo(() => {
    if (!rawPositions?.length) return [];
    return rawPositions.map((p) => {
      const q = liveQuotes.get(p.symbol);
      const liveMark = parseDecimalToMinor(q?.last);
      if (liveMark === null || p.total_quantity === 0) return p;
      const qty = BigInt(Math.trunc(Number(p.total_quantity ?? 0)));
      const avgMinor = parseDecimalToMinor(p.avg_cost) ?? toBigInt(p.avg_cost_minor);
      const serverMv = parseDecimalToMinor(p.market_value) ?? (p.market_value_minor !== undefined ? toBigInt(p.market_value_minor) : null);
      const serverUnr = parseDecimalToMinor(p.unrealized_pnl) ?? (p.unrealized_pnl_minor !== undefined ? toBigInt(p.unrealized_pnl_minor) : null);
      const costBasis = serverMv !== null && serverUnr !== null ? serverMv - serverUnr : avgMinor * qty;
      const mvMinor = liveMark * qty;
      const unrMinor = mvMinor - costBasis;
      return {
        ...p,
        market_price: minorToDecimal(liveMark),
        market_price_minor: Number(liveMark),
        market_value: minorToDecimal(mvMinor),
        market_value_minor: Number(mvMinor),
        unrealized_pnl: minorToDecimal(unrMinor),
        unrealized_pnl_minor: Number(unrMinor),
      };
    });
  }, [rawPositions, liveQuotes]);
}

/** Recomputes account summary holdings, unrealized P&L, and net equity from live positions. */
export function useLiveAccountsSummary(
  accounts: PortfolioAccountSummary[] | undefined,
  livePositions: PositionRecord[],
): PortfolioAccountSummary[] {
  return useMemo(() => {
    if (!accounts?.length) return [];
    if (!livePositions.length) return accounts;
    return accounts.map((a) => {
      const held = livePositions.filter((p) => p.currency === a.currency);
      if (!held.length) return a;
      let holdingsMinor = 0n;
      let unrealizedMinor = 0n;
      for (const p of held) {
        holdingsMinor += parseDecimalToMinor(p.market_value) ?? toBigInt(p.market_value_minor);
        unrealizedMinor += parseDecimalToMinor(p.unrealized_pnl) ?? toBigInt(p.unrealized_pnl_minor);
      }
      const cashTotalMinor =
        parseDecimalToMinor(a.cash_total) ??
        (parseDecimalToMinor(a.cash_available) ?? toBigInt(a.cash_available_minor)) +
          (parseDecimalToMinor(a.cash_reserved) ?? toBigInt(a.cash_reserved_minor));
      const equityMinor = cashTotalMinor + holdingsMinor;
      return {
        ...a,
        holdings_market_value: minorToDecimal(holdingsMinor),
        holdings_market_minor: Number(holdingsMinor),
        unrealized_pnl: minorToDecimal(unrealizedMinor),
        unrealized_pnl_minor: Number(unrealizedMinor),
        total_equity: minorToDecimal(equityMinor),
        total_equity_minor: Number(equityMinor),
      };
    });
  }, [accounts, livePositions]);
}
