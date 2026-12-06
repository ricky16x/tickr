"use client";
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { quotes, books, tape, liveCandles, subscribeMarket, privateEvents, startPrivateFeeds, stopPrivateFeeds, resetPrivateEvents } from "./ws";
import { useAuth } from "./auth";

/**
 * Fetch hook with AbortController cancellation. `fn(signal)` is re-run when `deps`
 * change; a stale in-flight request is aborted so rapid symbol switches never race.
 */
export function useFetch(fn, deps, { enabled = true, refreshMs = 0 } = {}) {
  const [state, setState] = useState({ data: null, error: null, loading: enabled });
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
      .then((data) => !ac.signal.aborted && setState({ data, error: null, loading: false }))
      .catch((error) => {
        if (ac.signal.aborted || error?.name === "AbortError") return;
        setState((s) => ({ data: s.data, error, loading: false }));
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

export function useQuote(symbol) {
  return useSyncExternalStore(
    useCallback((l) => (symbol ? quotes.subscribeKey(symbol, l) : noopSub()), [symbol]),
    () => (symbol ? quotes.get(symbol) : undefined),
    () => undefined,
  );
}
export function useBook(symbol) {
  return useSyncExternalStore(
    useCallback((l) => (symbol ? books.subscribeKey(symbol, l) : noopSub()), [symbol]),
    () => (symbol ? books.get(symbol) : undefined),
    () => undefined,
  );
}
export function useTape(symbol) {
  return useSyncExternalStore(
    useCallback((l) => (symbol ? tape.subscribeKey(symbol, l) : noopSub()), [symbol]),
    () => (symbol ? tape.get(symbol) : undefined),
    () => undefined,
  );
}
export function useLiveCandle(symbol, interval) {
  const key = `${symbol}|${interval}`;
  return useSyncExternalStore(
    useCallback((l) => liveCandles.subscribeKey(key, l), [key]),
    () => liveCandles.get(key),
    () => undefined,
  );
}

/** Subscribe the market socket to channel/symbol(s) while mounted. */
export function useMarketSubscription(channel, symbols) {
  const key = (symbols || []).join(",");
  useEffect(() => {
    const offs = (key ? key.split(",") : []).map((s) => subscribeMarket(channel, s));
    return () => offs.forEach((o) => o());
  }, [channel, key]);
}

export function useSocketStats(socket) {
  return useSyncExternalStore(socket.stats.subscribe, socket.stats.get, () => ({ state: "idle" }));
}

export function usePrivateEvents() {
  return useSyncExternalStore(privateEvents.subscribe, privateEvents.get, privateEvents.get);
}

/** Start authenticated order/portfolio sockets while signed in; stop and clear on sign-out. */
export function usePrivateFeeds() {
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
export function useReloadOnEvents(family, reload) {
  const ev = usePrivateEvents();
  const n = ev[family];
  const lastCount = useRef(n);
  const lastRunAt = useRef(0);
  const timer = useRef(null);
  const reloadRef = useRef(reload);
  reloadRef.current = reload;

  useEffect(() => {
    if (n === lastCount.current) return;
    lastCount.current = n;
    const elapsed = Date.now() - lastRunAt.current;
    if (elapsed >= 250) {
      clearTimeout(timer.current);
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

  useEffect(() => () => clearTimeout(timer.current), []);
}

export function useNow(ms = 1000) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), ms);
    return () => clearInterval(id);
  }, [ms]);
  return now;
}

/** Register a global keyboard shortcut ignoring typing contexts unless `allowInInput`. */
export function useHotkey(key, handler, { allowInInput = false } = {}) {
  const ref = useRef(handler);
  ref.current = handler;
  useEffect(() => {
    const on = (e) => {
      if (e.metaKey || e.ctrlKey || e.altKey) return;
      const tag = e.target?.tagName;
      const typing = tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || e.target?.isContentEditable;
      if (typing && !allowInInput) return;
      if (e.key.toLowerCase() === key.toLowerCase()) ref.current(e);
    };
    window.addEventListener("keydown", on);
    return () => window.removeEventListener("keydown", on);
  }, [key, allowInInput]);
}

const LS = "tickr.watchlists.v1";
export function useLocalJSON(key, initial) {
  const [v, setV] = useState(initial);
  const initialRef = useRef(initial);
  initialRef.current = initial;

  useEffect(() => {
    try {
      const raw = window.localStorage.getItem(key);
      setV(raw ? JSON.parse(raw) : initialRef.current);
    } catch {
      setV(initialRef.current);
    }
  }, [key]);

  const setAndPersist = useCallback(
    (updater) => {
      setV((prev) => {
        const next = typeof updater === "function" ? updater(prev) : updater;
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
export function useThrottled(value, ms) {
  const [v, setV] = useState(value);
  const last = useRef(0);
  const timer = useRef(null);
  useEffect(() => {
    const wait = ms - (Date.now() - last.current);
    clearTimeout(timer.current);
    if (wait <= 0) {
      last.current = Date.now();
      setV(value);
    } else {
      timer.current = setTimeout(() => {
        last.current = Date.now();
        setV(value);
      }, wait);
    }
    return () => clearTimeout(timer.current);
  }, [value, ms]);
  return v;
}

/** Re-renders on any quote change; returns the live Map (symbol -> quote). Use sparingly (overview movers). */
export function useAllQuotes() {
  useSyncExternalStore(quotes.subscribeAny, quotes.version, () => 0);
  return quotes.all();
}
