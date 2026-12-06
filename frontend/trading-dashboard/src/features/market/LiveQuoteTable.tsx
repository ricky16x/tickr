"use client";
import { memo, useEffect, type ReactNode } from "react";
import Link from "next/link";
import type { Instrument } from "@/types";
import { api } from "@/lib/api";
import { useMarketSubscription, useQuote } from "@/lib/hooks";
import { formatDecimal, minorToDecimal } from "@/lib/money";
import { seedQuotes } from "@/lib/ws";
import { Empty, PriceCell } from "@/components/ui";

const Row = memo(function Row({
  inst,
  selected,
  onSelect,
  action,
}: {
  inst: Instrument;
  selected: boolean;
  onSelect?: (inst: Instrument) => void;
  action?: (inst: Instrument) => ReactNode;
}) {
  const q = useQuote(inst.symbol);
  const n = Number(q?.changePct);
  return (
    <tr
      aria-selected={selected || undefined}
      onClick={onSelect ? () => onSelect(inst) : undefined}
      className={onSelect ? "cursor-pointer" : ""}
    >
      <td className="font-mono">
        <Link className="hover:underline" href={`/trading?symbol=${inst.symbol}&exchange=${inst.exchange_id}`}>
          {inst.symbol}
        </Link>
      </td>
      <td className="max-w-[16rem] truncate text-fg-dim">{inst.name}</td>
      <td className="text-fg-faint">{inst.exchange_id}</td>
      <td className="r">
        <PriceCell value={q?.last} dir={q?.dir ?? 0} />
      </td>
      <td className="r num up">{q?.bid ? formatDecimal(q.bid) : "—"}</td>
      <td className="r num down">{q?.ask ? formatDecimal(q.ask) : "—"}</td>
      <td className={`r num ${n > 0 ? "up" : n < 0 ? "down" : "flat"}`}>{q ? `${n > 0 ? "+" : ""}${q.changePct}%` : "—"}</td>
      <td className="r num text-fg-dim">{q?.volume !== undefined ? Number(q.volume).toLocaleString("en-US") : "—"}</td>
      {action && <td className="r">{action(inst)}</td>}
    </tr>
  );
});

/** Instrument table whose price cells subscribe individually to the live quote store. */
export default function LiveQuoteTable({
  instruments,
  onSelect,
  selectedSymbol,
  action,
  empty = "No instruments",
}: {
  instruments: Instrument[];
  onSelect?: (inst: Instrument) => void;
  selectedSymbol?: string;
  action?: (inst: Instrument) => ReactNode;
  empty?: string;
}) {
  const symbols = instruments.map((i) => i.symbol);
  const key = symbols.join(",");
  useMarketSubscription("quotes", symbols);
  useEffect(() => {
    if (key) void seedQuotes(key.split(","), (s) => api.quote(s), minorToDecimal);
  }, [key]);
  if (!instruments.length) return <Empty>{empty}</Empty>;
  return (
    <table className="tbl">
      <thead>
        <tr>
          <th>Symbol</th>
          <th>Name</th>
          <th>Exch</th>
          <th className="r">Last</th>
          <th className="r">Bid</th>
          <th className="r">Ask</th>
          <th className="r">Chg %</th>
          <th className="r">Volume</th>
          {action && <th />}
        </tr>
      </thead>
      <tbody>
        {instruments.map((i) => (
          <Row key={i.id} inst={i} selected={selectedSymbol === i.symbol} onSelect={onSelect} action={action} />
        ))}
      </tbody>
    </table>
  );
}
