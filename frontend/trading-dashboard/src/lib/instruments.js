"use client";
import { useEffect, useState } from "react";
import { api } from "./api";

let cache = null;
let inflight = null;

export function invalidateInstrumentsCache() {
  cache = null;
  inflight = null;
}

export function loadInstruments() {
  if (cache) return Promise.resolve(cache);
  inflight ??= api
    .instruments({ status: "ACTIVE" })
    .then((r) => (cache = r.instruments ?? []))
    .finally(() => (inflight = null));
  return inflight;
}

export function useInstruments() {
  const [state, setState] = useState({ list: cache ?? [], loading: !cache, error: null });
  useEffect(() => {
    if (cache) return;
    let alive = true;
    loadInstruments()
      .then((list) => alive && setState({ list, loading: false, error: null }))
      .catch((error) => alive && setState({ list: [], loading: false, error }));
    return () => {
      alive = false;
    };
  }, []);
  return state;
}

export const EXCHANGES = ["NSE-SIM", "US-SIM"];
