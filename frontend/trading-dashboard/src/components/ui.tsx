"use client";
import { memo, useEffect, useRef, useState, type ReactNode } from "react";
import type { FetchState } from "@/lib/hooks";
import { formatDecimal, signOf } from "@/lib/money";

export function Pane({
  title,
  right,
  children,
  className = "",
  bodyClass = "",
  style,
}: {
  title?: ReactNode;
  right?: ReactNode;
  children?: ReactNode;
  className?: string;
  bodyClass?: string;
  style?: React.CSSProperties;
}) {
  return (
    <section className={`pane ${className}`} style={style}>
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

export function Loading({ label = "Loading…" }: { label?: string }) {
  return (
    <div role="status" className="p-3 text-fg-faint">
      {label}
    </div>
  );
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="p-3 text-fg-faint">{children}</div>;
}

export function ErrorState({ error, onRetry }: { error?: { message?: string } | null; onRetry?: () => void }) {
  if (!error) return null;
  return (
    <div role="alert" className="flex items-center gap-3 p-3 text-down">
      <span className="min-w-0 break-words">{error.message || String(error)}</span>
      {onRetry && (
        <button type="button" className="btn" onClick={onRetry}>
          Retry
        </button>
      )}
    </div>
  );
}

/** Loading / error / empty / content switch used by every data pane. */
export function Async<T>({
  state,
  empty,
  children,
  isEmpty,
}: {
  state: Pick<FetchState<T>, "data" | "error"> & { reload?: () => void };
  empty?: string;
  isEmpty?: (data: T) => boolean;
  children: (data: T) => ReactNode;
}) {
  if (state.error && !state.data) return <ErrorState error={state.error} onRetry={state.reload} />;
  if (!state.data) return <Loading />;
  if (isEmpty?.(state.data)) return <Empty>{empty}</Empty>;
  return <>{children(state.data)}</>;
}

export interface ToastMessage {
  text: string;
  kind?: "ok" | "error";
}

export function Toast({ toast }: { toast: ToastMessage | null }) {
  if (!toast) return null;
  const cls = toast.kind === "error" ? "text-down" : "text-up";
  return (
    <div role="status" aria-live="polite" className={`px-2 py-1 border border-line bg-canvas ${cls}`}>
      {toast.text}
    </div>
  );
}

export function useToast(): [ToastMessage | null, (text: string, kind?: "ok" | "error") => void] {
  const [toast, setToast] = useState<ToastMessage | null>(null);
  const t = useRef<ReturnType<typeof setTimeout> | null>(null);
  const show = (text: string, kind: "ok" | "error" = "ok") => {
    setToast({ text, kind });
    if (t.current) clearTimeout(t.current);
    t.current = setTimeout(() => setToast(null), 5000);
  };
  useEffect(
    () => () => {
      if (t.current) clearTimeout(t.current);
    },
    [],
  );
  return [toast, show];
}

/** Signed decimal-string cell coloured by sign. */
export function Pnl({ value, signed = true }: { value?: string | number | bigint | null; signed?: boolean }) {
  const s = signOf(value);
  return <span className={`num ${s > 0 ? "up" : s < 0 ? "down" : "flat"}`}>{formatDecimal(value as string | number | null | undefined, { sign: signed })}</span>;
}

/** Live-updating price cell: flashes on tick direction without re-rendering its parent. */
export const PriceCell = memo(function PriceCell({ value, dir = 0 }: { value?: string | number | null; dir?: number }) {
  const ref = useRef<HTMLSpanElement | null>(null);
  const prev = useRef(value);
  useEffect(() => {
    if (prev.current !== value && ref.current) {
      const el = ref.current;
      el.classList.remove("flash-up", "flash-down");
      void el.offsetWidth;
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

export type SegOption<V extends string> = V | { value: V; label: string };

export function Seg<V extends string>({
  options,
  value,
  onChange,
  label,
}: {
  options: readonly SegOption<V>[];
  value: V;
  onChange: (next: V) => void;
  label: string;
}) {
  return (
    <div role="group" aria-label={label} className="inline-flex">
      {options.map((o) => {
        const val = typeof o === "string" ? o : o.value;
        const lbl = typeof o === "string" ? o : o.label;
        return (
          <button
            key={val}
            type="button"
            className="btn btn-seg -ml-px first:ml-0"
            aria-pressed={val === value}
            onClick={() => onChange(val)}
          >
            {lbl}
          </button>
        );
      })}
    </div>
  );
}

export interface TableColumn<T> {
  key: string;
  label: ReactNode;
  align?: "l" | "r";
  sortable?: boolean;
  sort?: (row: T) => string | number | bigint | null | undefined;
  render?: (row: T) => ReactNode;
}

/**
 * Fixed-row-height sortable table.
 */
export function DataTable<T>({
  columns,
  rows,
  rowKey,
  onRowClick,
  selectedKey,
  initialSort,
  empty = "No rows",
  maxRows,
  rowClass,
}: {
  columns: TableColumn<T>[];
  rows: T[];
  rowKey: (row: T) => string | number;
  onRowClick?: (row: T) => void;
  selectedKey?: string | number | null;
  initialSort?: { key: string; dir: "asc" | "desc" } | null;
  empty?: string;
  maxRows?: number;
  rowClass?: (row: T) => string;
}) {
  const [sort, setSort] = useState<{ key: string; dir: "asc" | "desc" } | null>(initialSort ?? null);
  let data = rows;
  if (sort) {
    const col = columns.find((c) => c.key === sort.key);
    const get = col?.sort ?? ((r: T) => (r as Record<string, unknown>)[sort.key] as string | number | bigint);
    data = [...rows].sort((a, b) => {
      const x = get(a) ?? "";
      const y = get(b) ?? "";
      const c =
        typeof x === "bigint" && typeof y === "bigint"
          ? x < y
            ? -1
            : x > y
              ? 1
              : 0
          : x > y
            ? 1
            : x < y
              ? -1
              : 0;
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
                  {c.render ? c.render(r) : String((r as Record<string, unknown>)[c.key] ?? "")}
                </td>
              ))}
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

export function RequireAuthNotice({ what = "this page" }: { what?: string }) {
  return (
    <div className="p-4 text-fg-dim">
      Sign in to use {what}.{" "}
      <a className="text-accent underline" href="/login">
        Sign in
      </a>
    </div>
  );
}

export function fmtTime(iso: string | number | Date | null | undefined, { date = false }: { date?: boolean } = {}): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return String(iso);
  const t = d.toISOString().slice(11, 19);
  return date ? `${d.toISOString().slice(0, 10)} ${t}` : t;
}

export function statusBadge(s: string) {
  const ok = ["FILLED", "SETTLED", "SENT", "ACTIVE", "OPEN", "COMPLETED", "RUNNING", "ok", "ready"];
  const bad = ["REJECTED", "FAILED", "DEAD_LETTERED", "CANCELLED", "EXPIRED", "CLOSED", "HALTED"];
  const cls = ok.includes(s) ? "ok" : bad.includes(s) ? "bad" : "warn";
  return <span className={`badge ${cls}`}>{s}</span>;
}
