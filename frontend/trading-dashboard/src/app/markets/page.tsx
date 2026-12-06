"use client";
import { useState } from "react";
import LiveQuoteTable from "@/features/market/LiveQuoteTable";
import { api } from "@/lib/api";
import { useFetch } from "@/lib/hooks";
import { useInstruments } from "@/lib/instruments";
import { ErrorState, Loading, Pane, Seg } from "@/components/ui";

export default function MarketsPage() {
  const { list, loading, error } = useInstruments();
  const [ex, setEx] = useState("ALL");
  const [text, setText] = useState("");
  const [sector, setSector] = useState("ALL");
  const sessions = useFetch((s) => api.sessions(s), [], { refreshMs: 5000 });
  const exchanges = ["ALL", ...new Set(list.map((i) => i.exchange_id))];
  const sectors = ["ALL", ...new Set(list.map((i) => i.sector).filter((s): s is string => Boolean(s)))];
  const needle = text.trim().toUpperCase();
  const rows = list.filter(
    (i) =>
      (ex === "ALL" || i.exchange_id === ex) &&
      (sector === "ALL" || i.sector === sector) &&
      (!needle || i.symbol.includes(needle) || i.name?.toUpperCase().includes(needle)),
  );
  return (
    <div className="flex min-h-full flex-col gap-px bg-line">
      <div className="flex flex-wrap items-center gap-2 bg-surface px-2 py-1">
        <Seg label="Exchange" options={exchanges} value={ex} onChange={setEx} />
        <label className="lbl !mb-0" htmlFor="mk-sector">
          Sector
        </label>
        <select id="mk-sector" className="field !w-40" value={sector} onChange={(e) => setSector(e.target.value)}>
          {sectors.map((s) => (
            <option key={s}>{s}</option>
          ))}
        </select>
        <input
          className="field !w-52"
          placeholder="Filter symbol or name"
          aria-label="Filter instruments"
          value={text}
          onChange={(e) => setText(e.target.value)}
        />
        <div className="ml-auto flex gap-3 text-fg-dim">
          {(sessions.data?.sessions ?? []).map((s) => (
            <span key={s.exchange_id}>
              {s.exchange_id} {s.session_open}–{s.session_close} <span className={`badge ${s.state === "OPEN" ? "ok" : "bad"}`}>{s.state}</span>
            </span>
          ))}
        </div>
      </div>
      <Pane title={`Instruments (${rows.length})`} className="flex-1">
        {loading ? <Loading /> : error ? <ErrorState error={error} /> : <LiveQuoteTable instruments={rows} empty="No instruments match" />}
      </Pane>
    </div>
  );
}
