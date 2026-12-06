"use client";
import { useSyncExternalStore } from "react";
import type { AuthResponse, AuthSessionState } from "@/types";
import { createStore } from "./store";

const KEY = "tickr.session.v1";
const CHANNEL = "tickr.auth";
const EMPTY: AuthSessionState = { accessToken: null, refreshToken: null, expiresAt: null, user: null };

function load(): AuthSessionState {
  if (typeof window === "undefined") return EMPTY;
  try {
    return { ...EMPTY, ...(JSON.parse(window.localStorage.getItem(KEY) || "{}") as Partial<AuthSessionState>) };
  } catch {
    return EMPTY;
  }
}

export const authStore = createStore<AuthSessionState>(EMPTY);
let hydrated = false;
let timer: ReturnType<typeof setTimeout> | null = null;
let refreshInflight: Promise<boolean> | null = null;
let authChannel: BroadcastChannel | null = null;

function broadcast(type: "set" | "clear"): void {
  try {
    authChannel?.postMessage({ type });
  } catch {}
}

export function hydrateAuth(): void {
  if (hydrated || typeof window === "undefined") return;
  hydrated = true;
  authStore.set(load());
  scheduleRefresh();

  window.addEventListener("storage", (e) => {
    if (e.key !== KEY) return;
    if (!e.newValue) {
      authStore.set(EMPTY);
      if (timer) clearTimeout(timer);
    } else {
      authStore.set(load());
      scheduleRefresh();
    }
  });

  if (typeof BroadcastChannel === "function") {
    try {
      authChannel = new BroadcastChannel(CHANNEL);
      authChannel.onmessage = () => {
        const next = load();
        authStore.set(next);
        if (next.accessToken) scheduleRefresh();
        else if (timer) clearTimeout(timer);
      };
    } catch {}
  }
}

function persist(s: AuthSessionState): void {
  if (typeof window === "undefined") return;
  try {
    if (!s.accessToken) window.localStorage.removeItem(KEY);
    else window.localStorage.setItem(KEY, JSON.stringify(s));
  } catch {}
}

/** Store the response of /auth/login | /auth/register | /auth/refresh. */
export function setSession(resp: AuthResponse): void {
  const next: AuthSessionState = {
    accessToken: resp.access_token,
    refreshToken: resp.refresh_token ?? authStore.get().refreshToken,
    expiresAt: resp.expires_at ?? null,
    user: resp.user ?? authStore.get().user,
  };
  authStore.set(next);
  persist(next);
  broadcast("set");
  scheduleRefresh();
}

export function clearSession(): void {
  authStore.set(EMPTY);
  persist(EMPTY);
  broadcast("clear");
  if (timer) clearTimeout(timer);
}

const HARD_INVALID_REFRESH_STATUSES = new Set([400, 401, 403]);

async function executeRefresh(sentToken: string): Promise<boolean> {
  const res = await fetch("/gw/api/v1/auth/refresh", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ refresh_token: sentToken }),
  });
  if (!res.ok) {
    if (HARD_INVALID_REFRESH_STATUSES.has(res.status)) {
      clearSession();
    } else {
      scheduleRetry(15_000);
    }
    return false;
  }
  setSession((await res.json()) as AuthResponse);
  return true;
}

/** Single-flight cross-tab coordinated refresh used by both the silent timer and 401 retries. */
export function refreshSession(): Promise<boolean> {
  if (refreshInflight) return refreshInflight;
  const initialToken = authStore.get().refreshToken;
  if (!initialToken) return Promise.resolve(false);

  const run = async (): Promise<boolean> => {
    const latest = load();
    if (latest.refreshToken && latest.refreshToken !== initialToken && latest.accessToken) {
      authStore.set(latest);
      scheduleRefresh();
      return true;
    }
    return executeRefresh(latest.refreshToken || initialToken);
  };

  const locks = typeof navigator !== "undefined" ? navigator.locks : undefined;
  const p =
    locks && typeof locks.request === "function"
      ? locks.request("tickr.auth.refresh", run)
      : run();

  refreshInflight = p
    .catch(() => {
      scheduleRetry(15_000);
      return false;
    })
    .finally(() => {
      refreshInflight = null;
    });
  return refreshInflight;
}

function scheduleRetry(delayMs: number): void {
  if (typeof window === "undefined") return;
  if (timer) clearTimeout(timer);
  if (!authStore.get().refreshToken) return;
  timer = setTimeout(() => void refreshSession(), delayMs);
}

function scheduleRefresh(): void {
  if (typeof window === "undefined") return;
  if (timer) clearTimeout(timer);
  const { expiresAt, accessToken } = authStore.get();
  if (!accessToken || !expiresAt) return;
  const ms = new Date(expiresAt).getTime() - Date.now() - 60_000;
  timer = setTimeout(() => void refreshSession(), Math.max(ms, 1_000));
}

export function useAuth(): AuthSessionState {
  return useSyncExternalStore(authStore.subscribe, authStore.get, () => EMPTY);
}
