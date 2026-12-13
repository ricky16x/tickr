"use client";
import type { LiveQuote, RawCandle, RestQuotePayload, TapeEntry, WsEnvelope } from "@/types";
import { authStore, refreshSession } from "./auth";
import { normalizePct } from "./money";
import { createKeyedStore, createStore, type Store } from "./store";

const raf = (fn: () => void) =>
  typeof requestAnimationFrame === "function" ? requestAnimationFrame(fn) : setTimeout(fn, 16);

function wsBase(): string {
  if (process.env.NEXT_PUBLIC_WS_URL) return process.env.NEXT_PUBLIC_WS_URL;
  if (typeof window === "undefined") return "";
  const proto = window.location.protocol === "https:" ? "wss" : "ws";
  return `${proto}://${window.location.hostname}:8080`;
}

export interface SocketStats {
  state: "idle" | "connecting" | "reconnecting" | "open" | "closed" | "unauthenticated";
  lastMessageAt: number;
  msgPerSec: number;
  reconnects: number;
  lastBatch: number;
}

export interface ManagedSocketOptions {
  needsAuth?: boolean;
  onOpen?: (socket: ManagedSocket) => void;
  onBatch?: (batch: WsEnvelope[]) => void;
}

/**
 * Managed WebSocket: exponential-backoff reconnect, and inbound frames are queued
 * then flushed once per animation frame (~16ms) so a tick burst causes one render pass.
 */
export class ManagedSocket {
  path: string;
  needsAuth: boolean;
  onOpen?: (socket: ManagedSocket) => void;
  onBatch?: (batch: WsEnvelope[]) => void;
  queue: WsEnvelope[] = [];
  flushing = false;
  attempt = 0;
  ws: WebSocket | null = null;
  closed = true;
  stats: Store<SocketStats>;
  private _count = 0;
  private _rateTimer: ReturnType<typeof setInterval> | null = null;
  private _retry: ReturnType<typeof setTimeout> | null = null;
  private _openedAt = 0;

  constructor(path: string, { needsAuth = false, onOpen, onBatch }: ManagedSocketOptions = {}) {
    this.path = path;
    this.needsAuth = needsAuth;
    this.onOpen = onOpen;
    this.onBatch = onBatch;
    this.stats = createStore<SocketStats>({ state: "idle", lastMessageAt: 0, msgPerSec: 0, reconnects: 0, lastBatch: 0 });
  }

  start(): void {
    if (!this.closed) return;
    this.closed = false;
    this.attempt = 0;
    this._rateTimer = setInterval(() => {
      this.stats.set((s) => ({ ...s, msgPerSec: this._count }));
      this._count = 0;
    }, 1000);
    void this._connect();
  }

  stop(): void {
    if (this.closed && !this.ws) return;
    this.closed = true;
    if (this._retry) clearTimeout(this._retry);
    if (this._rateTimer) clearInterval(this._rateTimer);
    this.queue = [];
    this.flushing = false;
    this.ws?.close();
    this.ws = null;
    this.stats.set((s) => ({ ...s, state: "closed" }));
  }

  send(obj: unknown): void {
    if (this.ws?.readyState === 1) this.ws.send(JSON.stringify(obj));
  }

  private async _connect(): Promise<void> {
    if (this.closed) return;
    let url = `${wsBase()}${this.path}`;
    if (this.needsAuth) {
      let tok = authStore.get().accessToken;
      if (!tok) {
        this.stats.set((s) => ({ ...s, state: "unauthenticated" }));
        const delay = Math.min(2000 * 2 ** Math.min(this.attempt++, 4), 30000);
        this._retry = setTimeout(() => void this._connect(), delay);
        return;
      }
      try {
        const fetchTicket = (token: string) =>
          fetch("/gw/api/v1/ws/ticket", {
            method: "POST",
            headers: { Authorization: `Bearer ${token}` },
          });
        let res = await fetchTicket(tok);
        if (res.status === 401 && authStore.get().refreshToken) {
          if (await refreshSession()) {
            tok = authStore.get().accessToken;
            if (tok) res = await fetchTicket(tok);
          }
        }
        if (!res.ok) throw new Error("ticket_failed");
        const data = (await res.json()) as { ticket?: string };
        if (!data?.ticket || this.closed) throw new Error("empty_ticket");
        url += `?ticket=${encodeURIComponent(data.ticket)}`;
      } catch {
        if (this.closed) return;
        const delay = Math.min(250 * 2 ** this.attempt++, 8000);
        this._retry = setTimeout(() => void this._connect(), delay);
        return;
      }
    }
    this.stats.set((s) => ({ ...s, state: this.attempt ? "reconnecting" : "connecting" }));
    const ws = new WebSocket(url);
    this.ws = ws;
    ws.onopen = () => {
      this._openedAt = Date.now();
      this.stats.set((s) => ({ ...s, state: "open" }));
      this.onOpen?.(this);
    };
    ws.onmessage = (e) => {
      this._count++;
      this.attempt = 0;
      try {
        this.queue.push(JSON.parse(String(e.data)) as WsEnvelope);
      } catch {
        return;
      }
      if (!this.flushing) {
        this.flushing = true;
        raf(() => this._flush());
      }
    };
    ws.onclose = () => {
      if (this.ws !== ws) return;
      if (this._openedAt > 0 && Date.now() - this._openedAt >= 10_000) {
        this.attempt = 0;
      }
      this._openedAt = 0;
      this.stats.set((s) => ({ ...s, state: this.closed ? "closed" : "reconnecting", reconnects: s.reconnects + 1 }));
      if (this.closed) return;
      const delay = Math.min(250 * 2 ** this.attempt++, 8000);
      this._retry = setTimeout(() => void this._connect(), delay);
    };
    ws.onerror = () => ws.close();
  }

  private _flush(): void {
    this.flushing = false;
    const batch = this.queue;
    this.queue = [];
    if (!batch.length) return;
    this.stats.set((s) => ({ ...s, lastMessageAt: Date.now(), lastBatch: batch.length }));
    this.onBatch?.(batch);
  }
}

/* ---------------- market feed (/ws/v1/market) ---------------- */

export const quotes = createKeyedStore<LiveQuote>();
export const books = createKeyedStore<Record<string, unknown>>();
export const liveCandles = createKeyedStore<RawCandle>();
export const tape = createKeyedStore<TapeEntry[]>();
export const marketEvents = createStore<{ status: { type: string; data: unknown; ts?: string } | null; activity: unknown[] }>({
  status: null,
  activity: [],
});
const TAPE_MAX = 60;

const subRefs = new Map<string, number>();

function applyMarketBatch(batch: WsEnvelope[]): void {
  const q = new Map<string, LiveQuote>();
  const b = new Map<string, Record<string, unknown>>();
  const c = new Map<string, RawCandle>();
  const t = new Map<string, TapeEntry[]>();
  for (const ev of batch) {
    const d = ev.data as Record<string, unknown> | undefined;
    if (!d) continue;
    if (ev.type === "quote.updated" && typeof d.symbol === "string") {
      const sym = d.symbol;
      const prev = q.get(sym) ?? quotes.get(sym);
      const lastPrice = d.last_price as string | undefined;
      const dir = prev && prev.last !== lastPrice ? (Number(lastPrice) > Number(prev.last) ? 1 : -1) : prev?.dir ?? 0;
      q.set(sym, {
        exchange_id: d.exchange_id as string | undefined,
        currency: d.currency as string | undefined,
        last: lastPrice,
        bid: d.bid_price as string | undefined,
        ask: d.ask_price as string | undefined,
        change: d.price_change as string | undefined,
        changePct: normalizePct(d.change_percent as string | number | undefined),
        volume: d.volume as number | undefined,
        scenario: d.scenario as string | undefined,
        stale: Boolean(d.is_stale),
        dir,
        ts: ev.timestamp,
        seq: ev.sequence,
      });
      const arr = (t.get(sym) ?? tape.get(sym) ?? []).slice(0, TAPE_MAX - 1);
      arr.unshift({ ts: ev.timestamp, price: lastPrice, dir, id: ev.event_id });
      t.set(sym, arr);
    } else if (ev.type === "orderbook.updated" && typeof d.symbol === "string") {
      b.set(d.symbol, d);
    } else if (ev.type === "candle.updated" && ev.instrument_id !== undefined) {
      const sym =
        (typeof d.symbol === "string" && d.symbol) ||
        (ev.instrument_id.includes(":") ? ev.instrument_id.split(":")[1] : null);
      if (sym && typeof d.interval === "string") {
        c.set(`${sym}|${d.interval}`, d as unknown as RawCandle);
      }
    } else if (ev.type === "market.scenario.changed" || ev.type === "market.session.changed") {
      marketEvents.set((s) => ({ ...s, status: { type: ev.type!, data: d, ts: ev.timestamp } }));
    }
  }
  if (q.size) quotes.setMany(q);
  if (b.size) books.setMany(b);
  if (c.size) liveCandles.setMany(c);
  if (t.size) tape.setMany(t);
}

export const marketSocket = new ManagedSocket("/ws/v1/market", {
  onOpen: (s) => {
    for (const key of subRefs.keys()) {
      const [channel, sym] = key.split("|");
      s.send({ action: "subscribe", channels: [channel], instruments: [sym] });
    }
  },
  onBatch: applyMarketBatch,
});

/** Ref-counted subscribe; returns an unsubscribe fn. Use "*" for all instruments. */
export function subscribeMarket(channel: string, symbol = "*"): () => void {
  marketSocket.start();
  const sym = symbol.toUpperCase();
  const key = `${channel}|${sym}`;
  const n = subRefs.get(key) ?? 0;
  subRefs.set(key, n + 1);
  if (n === 0) marketSocket.send({ action: "subscribe", channels: [channel], instruments: [sym] });
  return () => {
    const left = (subRefs.get(key) ?? 1) - 1;
    if (left <= 0) {
      subRefs.delete(key);
      marketSocket.send({ action: "unsubscribe", channels: [channel], instruments: [sym] });
    } else subRefs.set(key, left);
  };
}

/* ---------------- private feeds (/ws/v1/orders, /ws/v1/portfolio) ---------------- */

export interface PrivateEventsState {
  orders: number;
  portfolio: number;
  lastOrderEvent: WsEnvelope | null;
  riskAlerts: WsEnvelope[];
  lastTrade: WsEnvelope | null;
}

const EMPTY_PRIVATE_EVENTS: PrivateEventsState = {
  orders: 0,
  portfolio: 0,
  lastOrderEvent: null,
  riskAlerts: [],
  lastTrade: null,
};

export const privateEvents = createStore<PrivateEventsState>(EMPTY_PRIVATE_EVENTS);

export function resetPrivateEvents(): void {
  privateEvents.set(EMPTY_PRIVATE_EVENTS);
}

function onPrivateBatch(family: "orders" | "portfolio", batch: WsEnvelope[]): void {
  let orders = 0;
  let portfolio = 0;
  let lastOrder: WsEnvelope | null = null;
  let lastTrade: WsEnvelope | null = null;
  const alerts: WsEnvelope[] = [];
  for (const ev of batch) {
    const t = ev.type || "";
    const isOrder = t.startsWith("trading.orders.");
    if ((family === "orders") !== isOrder) continue;
    if (isOrder) {
      orders++;
      lastOrder = ev;
    } else if (t === "trading.risk.alerts") {
      alerts.push(ev);
      portfolio++;
    } else if (t.startsWith("trading.")) {
      portfolio++;
      if (t === "trading.trades.executed") lastTrade = ev;
    }
  }
  if (!orders && !portfolio) return;
  privateEvents.set((s) => ({
    orders: s.orders + orders,
    portfolio: s.portfolio + portfolio,
    lastOrderEvent: lastOrder ?? s.lastOrderEvent,
    lastTrade: lastTrade ?? s.lastTrade,
    riskAlerts: [...alerts.reverse(), ...s.riskAlerts].slice(0, 50),
  }));
}

export const ordersSocket = new ManagedSocket("/ws/v1/orders", {
  needsAuth: true,
  onBatch: (b) => onPrivateBatch("orders", b),
});
export const portfolioSocket = new ManagedSocket("/ws/v1/portfolio", {
  needsAuth: true,
  onBatch: (b) => onPrivateBatch("portfolio", b),
});

export function startPrivateFeeds(): void {
  ordersSocket.start();
  portfolioSocket.start();
}
export function stopPrivateFeeds(): void {
  ordersSocket.stop();
  portfolioSocket.stop();
}

let lastAuthUserID = authStore.get().user?.id ?? null;
let hadAccessToken = !!authStore.get().accessToken;
authStore.subscribe(() => {
  const s = authStore.get();
  const hasToken = !!s.accessToken;
  const uid = s.user?.id ?? null;
  if ((hadAccessToken && !hasToken) || (uid && lastAuthUserID && uid !== lastAuthUserID)) {
    stopPrivateFeeds();
    resetPrivateEvents();
  }
  hadAccessToken = hasToken;
  lastAuthUserID = uid;
});

/** Seed the live quote store from REST so rows are populated even when the simulation is paused. */
export async function seedQuotes(
  symbols: string[],
  restQuote: (symbol: string) => Promise<{ quote?: RestQuotePayload }>,
  minorToDecimal: (minor: number | undefined) => string,
): Promise<void> {
  const results = await Promise.allSettled(symbols.filter((s) => !quotes.get(s)).map((s) => restQuote(s)));
  const entries: Array<[string, LiveQuote]> = [];
  results.forEach((r) => {
    if (r.status !== "fulfilled" || !r.value?.quote) return;
    const q = r.value.quote;
    if (quotes.get(q.symbol)) return;
    entries.push([
      q.symbol,
      {
        exchange_id: q.exchange_id,
        currency: q.currency,
        last: q.last_price ?? minorToDecimal(q.last_price_minor),
        bid: q.bid_price ?? minorToDecimal(q.bid_price_minor ?? q.bid_minor),
        ask: q.ask_price ?? minorToDecimal(q.ask_price_minor ?? q.ask_minor),
        change: q.price_change ?? minorToDecimal(q.price_change_minor),
        changePct: normalizePct(q.change_percent),
        volume: q.volume,
        scenario: q.scenario,
        stale: q.is_stale,
        dir: 0,
        ts: q.simulation_time ?? q.updated_at,
        seq: q.tick_sequence,
      },
    ]);
  });
  if (entries.length) quotes.setMany(entries);
}
