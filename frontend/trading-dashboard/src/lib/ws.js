"use client";
import { authStore, refreshSession } from "./auth";
import { createKeyedStore, createStore } from "./store";

const raf = (fn) => (typeof requestAnimationFrame === "function" ? requestAnimationFrame(fn) : setTimeout(fn, 16));

function wsBase() {
  if (process.env.NEXT_PUBLIC_WS_URL) return process.env.NEXT_PUBLIC_WS_URL;
  if (typeof window === "undefined") return "";
  const proto = window.location.protocol === "https:" ? "wss" : "ws";
  return `${proto}://${window.location.hostname}:8080`;
}

/**
 * Managed WebSocket: exponential-backoff reconnect, and inbound frames are queued
 * then flushed once per animation frame (~16ms) so a tick burst causes one render pass.
 */
export class ManagedSocket {
  constructor(path, { needsAuth = false, onOpen, onBatch } = {}) {
    this.path = path;
    this.needsAuth = needsAuth;
    this.onOpen = onOpen;
    this.onBatch = onBatch;
    this.queue = [];
    this.flushing = false;
    this.attempt = 0;
    this.ws = null;
    this.closed = true;
    this.stats = createStore({ state: "idle", lastMessageAt: 0, msgPerSec: 0, reconnects: 0, lastBatch: 0 });
    this._count = 0;
    this._rateTimer = null;
    this._openedAt = 0;
  }

  start() {
    if (!this.closed) return;
    this.closed = false;
    this.attempt = 0;
    this._rateTimer = setInterval(() => {
      this.stats.set((s) => ({ ...s, msgPerSec: this._count }));
      this._count = 0;
    }, 1000);
    this._connect();
  }

  stop() {
    if (this.closed && !this.ws) return;
    this.closed = true;
    clearTimeout(this._retry);
    clearInterval(this._rateTimer);
    this.queue = [];
    this.flushing = false;
    this.ws?.close();
    this.ws = null;
    this.stats.set((s) => ({ ...s, state: "closed" }));
  }

  send(obj) {
    if (this.ws?.readyState === 1) this.ws.send(JSON.stringify(obj));
  }

  async _connect() {
    if (this.closed) return;
    let url = `${wsBase()}${this.path}`;
    if (this.needsAuth) {
      let tok = authStore.get().accessToken;
      if (!tok) {
        this.stats.set((s) => ({ ...s, state: "unauthenticated" }));
        const delay = Math.min(2000 * 2 ** Math.min(this.attempt++, 4), 30000);
        this._retry = setTimeout(() => this._connect(), delay);
        return;
      }
      try {
        const fetchTicket = (token) =>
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
        const data = await res.json();
        if (!data?.ticket || this.closed) throw new Error("empty_ticket");
        url += `?ticket=${encodeURIComponent(data.ticket)}`;
      } catch {
        if (this.closed) return;
        const delay = Math.min(250 * 2 ** this.attempt++, 8000);
        this._retry = setTimeout(() => this._connect(), delay);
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
        this.queue.push(JSON.parse(e.data));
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
      this._retry = setTimeout(() => this._connect(), delay);
    };
    ws.onerror = () => ws.close();
  }

  _flush() {
    this.flushing = false;
    const batch = this.queue;
    this.queue = [];
    if (!batch.length) return;
    this.stats.set((s) => ({ ...s, lastMessageAt: Date.now(), lastBatch: batch.length }));
    this.onBatch?.(batch);
  }
}

/* ---------------- market feed (/ws/v1/market) ---------------- */

export const quotes = createKeyedStore(); // symbol -> {last,bid,ask,change_percent,volume,price_change,dir,seq}
export const books = createKeyedStore(); // symbol -> {bids:[{price,quantity}],asks:[...]}
export const liveCandles = createKeyedStore(); // `${symbol}|${interval}` -> candle
export const tape = createKeyedStore(); // symbol -> [{t,price,volume,dir}]
export const marketEvents = createStore({ status: null, activity: [] });
const TAPE_MAX = 60;

const subRefs = new Map(); // "channel|SYMBOL" -> refcount

function applyMarketBatch(batch) {
  const q = new Map();
  const b = new Map();
  const c = new Map();
  const t = new Map();
  for (const ev of batch) {
    const d = ev.data;
    if (!d) continue;
    if (ev.type === "quote.updated" && d.symbol) {
      const prev = q.get(d.symbol) ?? quotes.get(d.symbol);
      const dir = prev && prev.last !== d.last_price ? (Number(d.last_price) > Number(prev.last) ? 1 : -1) : prev?.dir ?? 0;
      q.set(d.symbol, {
        exchange_id: d.exchange_id, currency: d.currency, last: d.last_price, bid: d.bid_price, ask: d.ask_price,
        change: d.price_change, changePct: d.change_percent, volume: d.volume, scenario: d.scenario, stale: d.is_stale,
        dir, ts: ev.timestamp, seq: ev.sequence,
      });
      const arr = (t.get(d.symbol) ?? tape.get(d.symbol) ?? []).slice(0, TAPE_MAX - 1);
      arr.unshift({ ts: ev.timestamp, price: d.last_price, dir, id: ev.event_id });
      t.set(d.symbol, arr);
    } else if (ev.type === "orderbook.updated" && d.symbol) {
      b.set(d.symbol, d);
    } else if (ev.type === "candle.updated" && ev.instrument_id !== undefined) {
      const sym = d.symbol || (ev.instrument_id.includes(":") ? ev.instrument_id.split(":")[1] : null);
      if (sym) c.set(`${sym}|${d.interval}`, d);
    } else if (ev.type === "market.scenario.changed" || ev.type === "market.session.changed") {
      marketEvents.set((s) => ({ ...s, status: { type: ev.type, data: d, ts: ev.timestamp } }));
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
export function subscribeMarket(channel, symbol = "*") {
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

const EMPTY_PRIVATE_EVENTS = { orders: 0, portfolio: 0, lastOrderEvent: null, riskAlerts: [], lastTrade: null };

export const privateEvents = createStore(EMPTY_PRIVATE_EVENTS);

export function resetPrivateEvents() {
  privateEvents.set(EMPTY_PRIVATE_EVENTS);
}

// The gateway fans every user event out to every private socket, so each socket
// only consumes its own family to avoid double counting.
function onPrivateBatch(family, batch) {
  let orders = 0;
  let portfolio = 0;
  let lastOrder = null;
  let lastTrade = null;
  const alerts = [];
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

export const ordersSocket = new ManagedSocket("/ws/v1/orders", { needsAuth: true, onBatch: (b) => onPrivateBatch("orders", b) });
export const portfolioSocket = new ManagedSocket("/ws/v1/portfolio", { needsAuth: true, onBatch: (b) => onPrivateBatch("portfolio", b) });

export function startPrivateFeeds() {
  ordersSocket.start();
  portfolioSocket.start();
}
export function stopPrivateFeeds() {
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
export async function seedQuotes(symbols, restQuote, minorToDecimal) {
  const results = await Promise.allSettled(symbols.filter((s) => !quotes.get(s)).map((s) => restQuote(s)));
  const entries = [];
  results.forEach((r) => {
    if (r.status !== "fulfilled" || !r.value?.quote) return;
    const q = r.value.quote;
    if (quotes.get(q.symbol)) return; // a live tick already won
    entries.push([
      q.symbol,
      {
        exchange_id: q.exchange_id, currency: q.currency,
        last: q.last_price ?? minorToDecimal(q.last_price_minor),
        bid: q.bid_price ?? minorToDecimal(q.bid_price_minor ?? q.bid_minor),
        ask: q.ask_price ?? minorToDecimal(q.ask_price_minor ?? q.ask_minor),
        change: q.price_change ?? minorToDecimal(q.price_change_minor),
        changePct: q.change_percent, volume: q.volume,
        scenario: q.scenario, stale: q.is_stale, dir: 0,
        ts: q.simulation_time ?? q.updated_at, seq: q.tick_sequence,
      },
    ]);
  });
  if (entries.length) quotes.setMany(entries);
}
