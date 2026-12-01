"use client";
import { useSyncExternalStore } from "react";
import { createStore } from "./store";

const KEY = "tickr.session.v1";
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

export function hydrateAuth() {
  if (hydrated || typeof window === "undefined") return;
  hydrated = true;
  authStore.set(load());
  scheduleRefresh();
}

function persist(s) {
  if (typeof window === "undefined") return;
  if (!s.accessToken) window.localStorage.removeItem(KEY);
  else window.localStorage.setItem(KEY, JSON.stringify(s));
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
  scheduleRefresh();
}

export function clearSession() {
  authStore.set(EMPTY);
  persist(EMPTY);
  if (timer) clearTimeout(timer);
}

let timer = null;
let refreshInflight = null;

/** Single-flight refresh used by both the silent timer and 401 retries. */
export function refreshSession() {
  if (refreshInflight) return refreshInflight;
  const { refreshToken } = authStore.get();
  if (!refreshToken) return Promise.resolve(false);
  refreshInflight = fetch("/gw/api/v1/auth/refresh", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ refresh_token: refreshToken }),
  })
    .then(async (r) => {
      if (!r.ok) {
        clearSession();
        return false;
      }
      setSession(await r.json());
      return true;
    })
    .catch(() => false)
    .finally(() => {
      refreshInflight = null;
    });
  return refreshInflight;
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
