"use client";
import { useSyncExternalStore } from "react";
import { createStore } from "./store";

const KEY = "tickr.session.v1";
const CHANNEL = "tickr.auth";
const EMPTY = { accessToken: null, refreshToken: null, expiresAt: null, user: null };

function load() {
  if (typeof window === "undefined") return EMPTY;
  try {
    return { ...EMPTY, ...JSON.parse(window.localStorage.getItem(KEY) || "{}") };
  } catch {
    return EMPTY;
  }
}

export const authStore = createStore(EMPTY);
let hydrated = false;
let timer = null;
let refreshInflight = null;
let authChannel = null;

function broadcast(type) {
  try {
    authChannel?.postMessage({ type });
  } catch {}
}

export function hydrateAuth() {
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

function persist(s) {
  if (typeof window === "undefined") return;
  try {
    if (!s.accessToken) window.localStorage.removeItem(KEY);
    else window.localStorage.setItem(KEY, JSON.stringify(s));
  } catch {}
}

/** Store the response of /auth/login | /auth/register | /auth/refresh. */
export function setSession(resp) {
  const next = {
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

export function clearSession() {
  authStore.set(EMPTY);
  persist(EMPTY);
  broadcast("clear");
  if (timer) clearTimeout(timer);
}

const HARD_INVALID_REFRESH_STATUSES = new Set([400, 401, 403]);

async function executeRefresh(sentToken) {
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
  setSession(await res.json());
  return true;
}

/** Single-flight cross-tab coordinated refresh used by both the silent timer and 401 retries. */
export function refreshSession() {
  if (refreshInflight) return refreshInflight;
  const initialToken = authStore.get().refreshToken;
  if (!initialToken) return Promise.resolve(false);

  const run = async () => {
    // Re-read storage inside the Web Lock: a sibling tab may have already rotated the token while we waited.
    const latest = load();
    if (latest.refreshToken && latest.refreshToken !== initialToken && latest.accessToken) {
      authStore.set(latest);
      scheduleRefresh();
      return true;
    }
    return executeRefresh(latest.refreshToken || initialToken);
  };

  const p =
    typeof navigator !== "undefined" && typeof navigator.locks?.request === "function"
      ? navigator.locks.request("tickr.auth.refresh", run)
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

function scheduleRetry(delayMs) {
  if (typeof window === "undefined") return;
  if (timer) clearTimeout(timer);
  if (!authStore.get().refreshToken) return;
  timer = setTimeout(() => refreshSession(), delayMs);
}

function scheduleRefresh() {
  if (typeof window === "undefined") return;
  if (timer) clearTimeout(timer);
  const { expiresAt, accessToken } = authStore.get();
  if (!accessToken || !expiresAt) return;
  const ms = new Date(expiresAt).getTime() - Date.now() - 60_000; // refresh 60s early
  timer = setTimeout(() => refreshSession(), Math.max(ms, 1_000));
}

export function useAuth() {
  return useSyncExternalStore(authStore.subscribe, authStore.get, () => EMPTY);
}

export function isAdmin(user) {
  return Array.isArray(user?.roles) && user.roles.includes("ADMIN");
}
