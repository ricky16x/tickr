"use client";
import type {
  AccountBalance,
  AnalyticsReport,
  AuthResponse,
  BacktestRun,
  ExchangeSession,
  IndicatorsResponse,
  Instrument,
  MatchingBookResponse,
  NotificationRecord,
  OrderRecord,
  PortfolioAccountSummary,
  PortfolioSnapshotPoint,
  PositionRecord,
  RawCandle,
  ReconciliationReport,
  RegimeResponse,
  RestQuotePayload,
  RiskMetricsResponse,
  SettledTradeRecord,
  SimulationScenario,
  StrategyComparison,
  StrategyDefinition,
  SubmitOrderRequest,
} from "@/types";
import { authStore, refreshSession } from "./auth";

export class ApiError extends Error {
  status: number;
  code: string;
  details: unknown;

  constructor(status: number, code: string, message: string, details?: unknown) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

async function parse(res: Response): Promise<Record<string, unknown> | null> {
  const text = await res.text();
  if (!text) return null;
  try {
    return JSON.parse(text) as Record<string, unknown>;
  } catch {
    return { raw: text };
  }
}

function toError(res: Response, body: Record<string, unknown> | null): ApiError {
  const e = body?.error;
  const errObj = typeof e === "object" && e !== null ? (e as { code?: string; message?: string }) : null;
  const msg =
    (typeof e === "string" ? e : errObj?.message) ||
    (typeof body?.message === "string" ? body.message : null) ||
    `Request failed (${res.status})`;
  return new ApiError(res.status, errObj?.code || String(res.status), msg, body);
}

export interface RequestOptions {
  method?: string;
  body?: unknown;
  headers?: Record<string, string>;
  signal?: AbortSignal;
  auth?: boolean;
  base?: string;
}

/**
 * Core request helper. All traffic goes through same-origin /gw/* which Next
 * forwards to the api-gateway. Adds the Bearer token, retries once after a
 * silent refresh on 401, and honours AbortSignal.
 */
export async function request<T = unknown>(
  path: string,
  { method = "GET", body, headers = {}, signal, auth = true, base = "/gw" }: RequestOptions = {},
): Promise<T> {
  const doFetch = (): Promise<Response> => {
    const h: Record<string, string> = { Accept: "application/json", ...headers };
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
  return parsed as T;
}

type QueryMap = Record<string, string | number | boolean | undefined | null>;

const qs = (o: QueryMap = {}): string => {
  const p = new URLSearchParams();
  Object.entries(o).forEach(([k, v]) => {
    if (v !== undefined && v !== null && v !== "") p.set(k, String(v));
  });
  const s = p.toString();
  return s ? `?${s}` : "";
};

export const api = {
  // auth
  login: (email: string, password: string) =>
    request<AuthResponse>("/api/v1/auth/login", { method: "POST", body: { email, password }, auth: false }),
  register: (email: string, display_name: string, password: string) =>
    request<AuthResponse>("/api/v1/auth/register", { method: "POST", body: { email, display_name, password }, auth: false }),
  logout: (refresh_token: string) =>
    request("/api/v1/auth/logout", { method: "POST", body: { refresh_token }, auth: false }),
  me: (signal?: AbortSignal) => request<{ user?: unknown }>("/api/v1/users/me", { signal }),
  balance: (signal?: AbortSignal) => request<{ accounts: AccountBalance[] }>("/api/v1/account/balance", { signal }),

  // market (public)
  exchanges: (signal?: AbortSignal) => request<{ exchanges: unknown[] }>("/api/v1/market/exchanges", { signal, auth: false }),
  instruments: (q?: QueryMap, signal?: AbortSignal) =>
    request<{ instruments: Instrument[] }>(`/api/v1/market/instruments${qs(q)}`, { signal, auth: false }),
  quote: (symbol: string, signal?: AbortSignal) =>
    request<{ quote: RestQuotePayload }>(`/api/v1/market/quotes/${encodeURIComponent(symbol)}`, { signal, auth: false }),
  quoteHistory: (symbol: string, q?: QueryMap, signal?: AbortSignal) =>
    request(`/api/v1/market/quotes/${encodeURIComponent(symbol)}/history${qs(q)}`, { signal, auth: false }),
  candles: (symbol: string, q?: QueryMap, signal?: AbortSignal) =>
    request<{ candles: RawCandle[] }>(`/api/v1/market/candles/${encodeURIComponent(symbol)}${qs(q)}`, { signal, auth: false }),
  sessions: (signal?: AbortSignal) => request<{ sessions: ExchangeSession[] }>("/api/v1/market/sessions", { signal, auth: false }),
  matchingBook: (exchange: string, symbol: string, depth?: number, signal?: AbortSignal) =>
    request<MatchingBookResponse>(`/api/v1/matching/book/${encodeURIComponent(exchange)}/${encodeURIComponent(symbol)}${qs({ depth })}`, {
      signal,
      auth: false,
    }),

  // orders
  submitOrder: (order: SubmitOrderRequest | Record<string, unknown>, idempotencyKey: string) =>
    request<OrderRecord>("/api/v1/orders", { method: "POST", body: order, headers: { "Idempotency-Key": idempotencyKey } }),
  orders: (q?: QueryMap, signal?: AbortSignal) =>
    request<{ orders: OrderRecord[]; total?: number }>(`/api/v1/orders${qs(q)}`, { signal }),
  allOrders: async (q: QueryMap = {}, signal?: AbortSignal): Promise<{ orders: OrderRecord[]; total: number }> => {
    const limit = 200;
    let offset = 0;
    const all: OrderRecord[] = [];
    let total = 0;
    while (offset < 2000) {
      const res = await request<{ orders?: OrderRecord[]; total?: number }>(`/api/v1/orders${qs({ ...q, limit, offset })}`, { signal });
      const page = res?.orders ?? [];
      total = res?.total ?? page.length;
      all.push(...page);
      if (page.length < limit || all.length >= total) break;
      offset += page.length;
    }
    return { orders: all, total };
  },
  order: (id: string, signal?: AbortSignal) => request<OrderRecord>(`/api/v1/orders/${encodeURIComponent(id)}`, { signal }),
  cancelOrder: (id: string) => request(`/api/v1/orders/${encodeURIComponent(id)}`, { method: "DELETE" }),

  // portfolio
  portfolioSummary: (signal?: AbortSignal) =>
    request<{ accounts: PortfolioAccountSummary[] }>("/api/v1/portfolio/summary", { signal }),
  positions: (signal?: AbortSignal) => request<{ positions: PositionRecord[] }>("/api/v1/portfolio/positions", { signal }),
  trades: (q?: QueryMap, signal?: AbortSignal) =>
    request<{ trades: SettledTradeRecord[]; total?: number }>(`/api/v1/portfolio/trades${qs(q)}`, { signal }),
  performance: (q?: QueryMap, signal?: AbortSignal) =>
    request<{ snapshots: PortfolioSnapshotPoint[] }>(`/api/v1/portfolio/performance${qs(q)}`, { signal }),
  captureSnapshot: () => request<{ snapshots_created: number }>("/api/v1/portfolio/snapshots", { method: "POST", body: {} }),
  reconcile: () => request<ReconciliationReport>("/api/v1/portfolio/reconcile", { method: "POST", body: {} }),
  notifications: (q?: QueryMap, signal?: AbortSignal) =>
    request<{ notifications: NotificationRecord[] }>(`/api/v1/notifications${qs(q)}`, { signal }),

  // analytics (C++ service via gateway)
  indicators: (body: Record<string, unknown>, signal?: AbortSignal) =>
    request<IndicatorsResponse>("/api/v1/analytics/indicators", { method: "POST", body, signal }),
  risk: (body: Record<string, unknown>, signal?: AbortSignal) =>
    request<RiskMetricsResponse>("/api/v1/analytics/risk", { method: "POST", body, signal }),
  regime: (body: Record<string, unknown>, signal?: AbortSignal) =>
    request<RegimeResponse>("/api/v1/analytics/regime", { method: "POST", body, signal }),
  createStrategy: (body: Record<string, unknown>) =>
    request<StrategyDefinition>("/api/v1/analytics/strategies", { method: "POST", body }),
  strategies: (limit = 50, signal?: AbortSignal) =>
    request<{ strategies: StrategyDefinition[] }>(`/api/v1/analytics/strategies${qs({ limit })}`, { signal }),
  runBacktest: (body: Record<string, unknown>, signal?: AbortSignal) =>
    request<BacktestRun>("/api/v1/analytics/backtests", { method: "POST", body, signal }),
  backtests: (limit = 50, signal?: AbortSignal) =>
    request<{ backtests: BacktestRun[] }>(`/api/v1/analytics/backtests${qs({ limit })}`, { signal }),
  backtest: (id: string, signal?: AbortSignal) =>
    request<BacktestRun>(`/api/v1/analytics/backtests/${encodeURIComponent(id)}`, { signal }),
  compare: (run_ids: string[]) =>
    request<StrategyComparison>("/api/v1/analytics/comparisons", { method: "POST", body: { run_ids } }),
  comparisons: (limit = 50, signal?: AbortSignal) =>
    request<{ comparisons: StrategyComparison[] }>(`/api/v1/analytics/comparisons${qs({ limit })}`, { signal }),
  reports: (limit = 50, signal?: AbortSignal) =>
    request<{ reports: AnalyticsReport[] }>(`/api/v1/analytics/reports${qs({ limit })}`, { signal }),
  createScenario: (body: Record<string, unknown>) =>
    request<SimulationScenario>("/api/v1/analytics/scenarios", { method: "POST", body }),
  scenarios: (limit = 50, signal?: AbortSignal) =>
    request<{ scenarios: SimulationScenario[] }>(`/api/v1/analytics/scenarios${qs({ limit })}`, { signal }),
};

/**
 * Admin calls go to market-admin-service (:8084) only, authenticated by the operator's X-Admin-API-Key.
 */
export function adminRequest<T = unknown>(
  path: string,
  { key, method = "GET", body, signal }: { key?: string; method?: string; body?: unknown; signal?: AbortSignal } = {},
): Promise<T> {
  const headers: Record<string, string> = {};
  if (key) headers["X-Admin-API-Key"] = key;
  return request<T>(`/api/v1/admin/simulation${path}`, {
    method,
    body,
    headers,
    signal,
    base: "/admin-api",
    auth: false,
  });
}

export function newIdempotencyKey(): string {
  return globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(16).slice(2)}`;
}
