"use client";
import { memo, useEffect, useRef, useState } from "react";
import { formatDecimal, signOf } from "@/lib/money";

export function Pane({ title, right, children, className = "", bodyClass = "" }) {
  return (
    <section className={`pane ${className}`}>
      {(title || right) && (
        <header className="pane-h">
          <span className="text-fg-dim">{title}</span>
          <span className="ml-auto flex items-center gap-2 normal-case tracking-normal">{right}</span>
        </header>
      )}
      <div className={`pane-b ${bodyClass}`}>{children}</div>
    </section>
  );
}

export function Loading({ label = "Loading…" }) {
  return (
    <div role="status" className="p-3 text-fg-faint">
      {label}
    </div>
  );
}
export function Empty({ children }) {
  return <div className="p-3 text-fg-faint">{children}</div>;
}
export function ErrorState({ error, onRetry }) {
  if (!error) return null;
  return (
    <div role="alert" className="flex items-center gap-3 p-3 text-down">
      <span className="min-w-0 break-words">{error.message || String(error)}</span>
      {onRetry && (
        <button className="btn" onClick={onRetry}>
          Retry
        </button>
      )}
    </div>
  );
}

/** Loading / error / empty / content switch used by every data pane. */
export function Async({ state, empty, children, isEmpty }) {
  if (state.error && !state.data) return <ErrorState error={state.error} onRetry={state.reload} />;
  if (!state.data) return <Loading />; // first fetch not resolved yet (or disabled)
  if (isEmpty?.(state.data)) return <Empty>{empty}</Empty>;
  return children(state.data);
}

export function Toast({ toast }) {
  if (!toast) return null;
  const cls = toast.kind === "error" ? "text-down" : "text-up";
  return (
    <div role="status" aria-live="polite" className={`px-2 py-1 border border-line bg-canvas ${cls}`}>
      {toast.text}
    </div>
  );
}
export function useToast() {
  const [toast, setToast] = useState(null);
  const t = useRef(null);
  const show = (text, kind = "ok") => {
    setToast({ text, kind });
    clearTimeout(t.current);
    t.current = setTimeout(() => setToast(null), 5000);
  };
  useEffect(() => () => clearTimeout(t.current), []);
  return [toast, show];
}

/** Signed decimal-string cell coloured by sign. */
export function Pnl({ value, signed = true }) {
  const s = signOf(value);
  return <span className={`num ${s > 0 ? "up" : s < 0 ? "down" : "flat"}`}>{formatDecimal(value, { sign: signed })}</span>;
}

/** Live-updating price cell: flashes on tick direction without re-rendering its parent. */
export const PriceCell = memo(function PriceCell({ value, dir = 0 }) {
  const ref = useRef(null);
  const prev = useRef(value);
  useEffect(() => {
    if (prev.current !== value && ref.current) {
      const el = ref.current;
      el.classList.remove("flash-up", "flash-down");
      void el.offsetWidth; // restart animation
      el.classList.add(dir >= 0 ? "flash-up" : "flash-down");
    }
    prev.current = value;
  }, [value, dir]);
  return (
    <span ref={ref} className={`num inline-block px-1 ${dir > 0 ? "up" : dir < 0 ? "down" : ""}`}>
      {value === undefined || value === null ? "—" : formatDecimal(value)}
    </span>
  );
});

export function Seg({ options, value, onChange, label }) {
  return (
    <div role="group" aria-label={label} className="inline-flex">
      {options.map((o) => (
        <button
          key={o.value ?? o}
          type="button"
          className="btn btn-seg -ml-px first:ml-0"
          aria-pressed={(o.value ?? o) === value}
          onClick={() => onChange(o.value ?? o)}
        >
          {o.label ?? o}
        </button>
      ))}
    </div>
  );
}

/**
 * Fixed-row-height sortable table. `columns`: {key,label,align:'r',render?,sort?(row)=>value}.
 * Rows are memoised by identity of `rows`; keep row objects stable between updates.
 */
export function DataTable({ columns, rows, rowKey, onRowClick, selectedKey, initialSort, empty = "No rows", maxRows, rowClass }) {
  const [sort, setSort] = useState(initialSort ?? null);
  let data = rows;
  if (sort) {
    const col = columns.find((c) => c.key === sort.key);
    const get = col?.sort ?? ((r) => r[sort.key]);
    data = [...rows].sort((a, b) => {
      const x = get(a);
      const y = get(b);
      const c = typeof x === "bigint" && typeof y === "bigint" ? (x < y ? -1 : x > y ? 1 : 0) : x > y ? 1 : x < y ? -1 : 0;
      return sort.dir === "asc" ? c : -c;
    });
  }
  if (maxRows) data = data.slice(0, maxRows);
  if (!rows.length) return <Empty>{empty}</Empty>;
  return (
    <table className="tbl">
      <thead>
        <tr>
          {columns.map((c) => {
            const sortable = c.sortable !== false;
            const active = sort?.key === c.key;
            return (
              <th
                key={c.key}
                className={c.align === "r" ? "r" : ""}
                role={sortable ? "button" : undefined}
                tabIndex={sortable ? 0 : undefined}
                aria-sort={active ? (sort.dir === "asc" ? "ascending" : "descending") : undefined}
                onClick={() => sortable && setSort(active && sort.dir === "desc" ? { key: c.key, dir: "asc" } : { key: c.key, dir: "desc" })}
                onKeyDown={(e) => sortable && (e.key === "Enter" || e.key === " ") && e.currentTarget.click()}
              >
                {c.label}
                {active ? (sort.dir === "asc" ? " ▲" : " ▼") : ""}
              </th>
            );
          })}
        </tr>
      </thead>
      <tbody>
        {data.map((r) => {
          const k = rowKey(r);
          return (
            <tr
              key={k}
              aria-selected={selectedKey === k || undefined}
              onClick={onRowClick ? () => onRowClick(r) : undefined}
              onKeyDown={onRowClick ? (e) => e.key === "Enter" && onRowClick(r) : undefined}
              tabIndex={onRowClick ? 0 : undefined}
              className={`${onRowClick ? "cursor-pointer" : ""} ${rowClass?.(r) ?? ""}`}
            >
              {columns.map((c) => (
                <td key={c.key} className={c.align === "r" ? "r num" : ""}>
                  {c.render ? c.render(r) : r[c.key]}
                </td>
              ))}
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

export function RequireAuthNotice({ what = "this page" }) {
  return (
    <div className="p-4 text-fg-dim">
      Sign in to use {what}.{" "}
      <a className="text-accent underline" href="/login">
        Sign in
      </a>
    </div>
  );
}

export function fmtTime(iso, { date = false } = {}) {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return String(iso);
  const t = d.toISOString().slice(11, 19);
  return date ? `${d.toISOString().slice(0, 10)} ${t}` : t;
}
export function statusBadge(s) {
  const ok = ["FILLED", "SETTLED", "SENT", "ACTIVE", "OPEN", "COMPLETED", "RUNNING", "ok", "ready"];
  const bad = ["REJECTED", "FAILED", "DEAD_LETTERED", "CANCELLED", "EXPIRED", "CLOSED", "HALTED"];
  const cls = ok.includes(s) ? "ok" : bad.includes(s) ? "bad" : "warn";
  return <span className={`badge ${cls}`}>{s}</span>;
}
