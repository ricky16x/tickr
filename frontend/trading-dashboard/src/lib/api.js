"use client";
import { authStore, refreshSession } from "./auth";

export class ApiError extends Error {
  constructor(status, code, message, details) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

async function parse(res) {
  const text = await res.text();
  let body = null;
  if (text) {
    try {
      body = JSON.parse(text);
    } catch {
      body = { raw: text };
    }
  }
  return body;
}

function toError(res, body) {
  const e = body?.error;
  const msg =
    (typeof e === "string" ? e : e?.message) || body?.message || `Request failed (${res.status})`;
  return new ApiError(res.status, (typeof e === "object" && e?.code) || String(res.status), msg, body);
}

/**
 * Core request helper. All traffic goes through same-origin /gw/* which Next
 * forwards to the api-gateway. Adds the Bearer token, retries once after a
 * silent refresh on 401, and honours AbortSignal.
 */
export async function request(path, { method = "GET", body, headers = {}, signal, auth = true, base = "/gw" } = {}) {
  const doFetch = () => {
    const h = { Accept: "application/json", ...headers };
    if (body !== undefined) h["Content-Type"] = "application/json";
    const tok = authStore.get().accessToken;
    if (auth && tok) h.Authorization = `Bearer ${tok}`;
    return fetch(`${base}${path}`, {
      method,
      headers: h,
      body: body !== undefined ? JSON.stringify(body) : undefined,
      signal,
      cache: "no-store",
    });
  };
  let res = await doFetch();
  if (res.status === 401 && auth && authStore.get().refreshToken) {
    if (await refreshSession()) res = await doFetch();
  }
  const parsed = await parse(res);
  if (!res.ok) throw toError(res, parsed);
  return parsed;
}

const qs = (o = {}) => {
  const p = new URLSearchParams();
  Object.entries(o).forEach(([k, v]) => v !== undefined && v !== null && v !== "" && p.set(k, v));
  const s = p.toString();
  return s ? `?${s}` : "";
};

export const api = {
  // auth
  login: (email, password) => request("/api/v1/auth/login", { method: "POST", body: { email, password }, auth: false }),
  register: (email, display_name, password) =>
    request("/api/v1/auth/register", { method: "POST", body: { email, display_name, password }, auth: false }),
  logout: (refresh_token) => request("/api/v1/auth/logout", { method: "POST", body: { refresh_token }, auth: false }),
  me: (signal) => request("/api/v1/users/me", { signal }),
  balance: (signal) => request("/api/v1/account/balance", { signal }),

  // market (public)
  exchanges: (signal) => request("/api/v1/market/exchanges", { signal, auth: false }),
  instruments: (q, signal) => request(`/api/v1/market/instruments${qs(q)}`, { signal, auth: false }),
  quote: (symbol, signal) => request(`/api/v1/market/quotes/${encodeURIComponent(symbol)}`, { signal, auth: false }),
  quoteHistory: (symbol, q, signal) =>
    request(`/api/v1/market/quotes/${encodeURIComponent(symbol)}/history${qs(q)}`, { signal, auth: false }),
  candles: (symbol, q, signal) =>
    request(`/api/v1/market/candles/${encodeURIComponent(symbol)}${qs(q)}`, { signal, auth: false }),
  sessions: (signal) => request("/api/v1/market/sessions", { signal, auth: false }),
  matchingBook: (exchange, symbol, depth, signal) =>
    request(`/api/v1/matching/book/${encodeURIComponent(exchange)}/${encodeURIComponent(symbol)}${qs({ depth })}`, {
      signal,
      auth: false,
    }),

  // orders
  submitOrder: (order, idempotencyKey) =>
    request("/api/v1/orders", { method: "POST", body: order, headers: { "Idempotency-Key": idempotencyKey } }),
  orders: (q, signal) => request(`/api/v1/orders${qs(q)}`, { signal }),
  allOrders: async (q = {}, signal) => {
    const limit = 200;
    let offset = 0;
    const all = [];
    let total = 0;
    while (offset < 2000) {
      const res = await request(`/api/v1/orders${qs({ ...q, limit, offset })}`, { signal });
      const page = res?.orders ?? [];
      total = res?.total ?? page.length;
      all.push(...page);
      if (page.length < limit || all.length >= total) break;
      offset += page.length;
    }
    return { orders: all, total };
  },
  order: (id, signal) => request(`/api/v1/orders/${encodeURIComponent(id)}`, { signal }),
  cancelOrder: (id) => request(`/api/v1/orders/${encodeURIComponent(id)}`, { method: "DELETE" }),

  // portfolio
  portfolioSummary: (signal) => request("/api/v1/portfolio/summary", { signal }),
  positions: (signal) => request("/api/v1/portfolio/positions", { signal }),
  trades: (q, signal) => request(`/api/v1/portfolio/trades${qs(q)}`, { signal }),
  performance: (q, signal) => request(`/api/v1/portfolio/performance${qs(q)}`, { signal }),
  captureSnapshot: () => request("/api/v1/portfolio/snapshots", { method: "POST", body: {} }),
  reconcile: () => request("/api/v1/portfolio/reconcile", { method: "POST", body: {} }),
  notifications: (q, signal) => request(`/api/v1/notifications${qs(q)}`, { signal }),

  // analytics (C++ service via gateway)
  indicators: (body, signal) => request("/api/v1/analytics/indicators", { method: "POST", body, signal }),
  risk: (body, signal) => request("/api/v1/analytics/risk", { method: "POST", body, signal }),
  regime: (body, signal) => request("/api/v1/analytics/regime", { method: "POST", body, signal }),
  createStrategy: (body) => request("/api/v1/analytics/strategies", { method: "POST", body }),
  strategies: (limit = 50, signal) => request(`/api/v1/analytics/strategies${qs({ limit })}`, { signal }),
  runBacktest: (body, signal) => request("/api/v1/analytics/backtests", { method: "POST", body, signal }),
  backtests: (limit = 50, signal) => request(`/api/v1/analytics/backtests${qs({ limit })}`, { signal }),
  backtest: (id, signal) => request(`/api/v1/analytics/backtests/${encodeURIComponent(id)}`, { signal }),
  compare: (run_ids) => request("/api/v1/analytics/comparisons", { method: "POST", body: { run_ids } }),
  comparisons: (limit = 50, signal) => request(`/api/v1/analytics/comparisons${qs({ limit })}`, { signal }),
  reports: (limit = 50, signal) => request(`/api/v1/analytics/reports${qs({ limit })}`, { signal }),
  createScenario: (body) => request("/api/v1/analytics/scenarios", { method: "POST", body }),
  scenarios: (limit = 50, signal) => request(`/api/v1/analytics/scenarios${qs({ limit })}`, { signal }),
};

/**
 * Admin calls go to market-admin-service (:8084) only, authenticated by the operator's X-Admin-API-Key.
 * (The service also accepts a dedicated admin JWT signed with ADMIN_JWT_SECRET; user access tokens are
 * signed with a different secret and are never accepted there, so they are not sent.)
 */
export function adminRequest(path, { key, method = "GET", body, signal } = {}) {
  const headers = {};
  if (key) headers["X-Admin-API-Key"] = key;
  return request(`/api/v1/admin/simulation${path}`, {
    method,
    body,
    headers,
    signal,
    base: "/admin-api",
    auth: false,
  });
}

export function newIdempotencyKey() {
  return (globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(16).slice(2)}`);
}
