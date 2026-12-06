"use client";
import { useEffect, useState } from "react";
import type { Instrument } from "@/types";
import { api } from "./api";

let cache: Instrument[] | null = null;
let inflight: Promise<Instrument[]> | null = null;

export function invalidateInstrumentsCache(): void {
  cache = null;
  inflight = null;
}

export function loadInstruments(): Promise<Instrument[]> {
  if (cache) return Promise.resolve(cache);
  inflight ??= api
    .instruments({ status: "ACTIVE" })
    .then((r) => (cache = r.instruments ?? []))
    .finally(() => (inflight = null));
  return inflight;
}

export function useInstruments(): { list: Instrument[]; loading: boolean; error: Error | null } {
  const [state, setState] = useState<{ list: Instrument[]; loading: boolean; error: Error | null }>({
    list: cache ?? [],
    loading: !cache,
    error: null,
  });
  useEffect(() => {
    if (cache) return;
    let alive = true;
    loadInstruments()
      .then((list) => {
        if (alive) setState({ list, loading: false, error: null });
      })
      .catch((error: Error) => {
        if (alive) setState({ list: [], loading: false, error });
      });
    return () => {
      alive = false;
    };
  }, []);
  return state;
}

export const EXCHANGES = ["NSE-SIM", "US-SIM"] as const;
