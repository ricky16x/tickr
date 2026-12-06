"use client";
import { useState } from "react";
import type { Instrument } from "@/types";
import LiveQuoteTable from "@/features/market/LiveQuoteTable";
import { useInstruments } from "@/lib/instruments";
import { useLocalJSON, WATCHLIST_KEY } from "@/lib/hooks";
import { Pane, Seg } from "@/components/ui";

interface Watchlist {
  id: string;
  name: string;
  symbols: string[];
}
interface WatchlistsState {
  lists: Watchlist[];
  active: string;
}

const DEFAULT: WatchlistsState = { lists: [{ id: "default", name: "Watchlist 1", symbols: [] }], active: "default" };

export default function WatchlistsPage() {
  const { list } = useInstruments();
  const [state, setState] = useLocalJSON<WatchlistsState>(WATCHLIST_KEY, DEFAULT);
  const [name, setName] = useState("");
  const [add, setAdd] = useState("");
  const active = state.lists.find((l) => l.id === state.active) ?? state.lists[0];
  const members = active.symbols.map((s) => list.find((i) => i.symbol === s)).filter((i): i is Instrument => Boolean(i));
  const candidates = list.filter((i) => !active.symbols.includes(i.symbol));

  const update = (fn: (l: Watchlist) => Watchlist) =>
    setState((s) => ({ ...s, lists: s.lists.map((l) => (l.id === active.id ? fn(l) : l)) }));

  function createList(e: React.FormEvent) {
    e.preventDefault();
    const n = name.trim();
    if (!n) return;
    const id = `${Date.now().toString(36)}`;
    setState((s) => ({ lists: [...s.lists, { id, name: n, symbols: [] }], active: id }));
    setName("");
  }

  function removeList() {
    if (state.lists.length < 2) return;
    setState((s) => {
      const lists = s.lists.filter((l) => l.id !== active.id);
      return { lists, active: lists[0].id };
    });
  }

  return (
    <div className="flex min-h-full flex-col gap-px bg-line">
      <div className="flex flex-wrap items-center gap-2 bg-surface px-2 py-1">
        <Seg
          label="Watchlists"
          options={state.lists.map((l) => ({ value: l.id, label: l.name }))}
          value={active.id}
          onChange={(id) => setState((s) => ({ ...s, active: id }))}
        />
        <form onSubmit={createList} className="flex gap-1">
          <input
            className="field !w-40"
            placeholder="New list name"
            aria-label="New watchlist name"
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
          <button className="btn" type="submit" disabled={!name.trim()}>
            Create
          </button>
        </form>
        <button type="button" className="btn" onClick={removeList} disabled={state.lists.length < 2}>
          Delete list
        </button>
        <span className="ml-auto text-fg-faint">Lists are stored in this browser; prices stream live from /ws/v1/market.</span>
      </div>
      <Pane
        title={`${active.name} (${members.length})`}
        right={
          <form
            className="flex gap-1"
            onSubmit={(e) => {
              e.preventDefault();
              if (add) {
                update((l) => ({ ...l, symbols: [...l.symbols, add] }));
                setAdd("");
              }
            }}
          >
            <select className="field !w-48" aria-label="Add symbol" value={add} onChange={(e) => setAdd(e.target.value)}>
              <option value="">Add symbol…</option>
              {candidates.map((i) => (
                <option key={i.id} value={i.symbol}>
                  {i.symbol} — {i.exchange_id}
                </option>
              ))}
            </select>
            <button className="btn" type="submit" disabled={!add}>
              Add
            </button>
          </form>
        }
        className="flex-1"
      >
        <LiveQuoteTable
          instruments={members}
          empty="This watchlist is empty. Add a symbol above."
          action={(i) => (
            <button
              type="button"
              className="btn !h-5 !px-2"
              aria-label={`Remove ${i.symbol}`}
              onClick={() => update((l) => ({ ...l, symbols: l.symbols.filter((s) => s !== i.symbol) }))}
            >
              Remove
            </button>
          )}
        />
      </Pane>
    </div>
  );
}
