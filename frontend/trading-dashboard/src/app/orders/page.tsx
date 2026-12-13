"use client";
import { useState, type ReactNode } from "react";
import type { OrderRecord } from "@/types";
import { api } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useFetch, useReloadOnEvents } from "@/lib/hooks";
import { formatDecimal } from "@/lib/money";
import { Async, Pane, RequireAuthNotice, Seg, Toast, fmtTime, statusBadge, useToast } from "@/components/ui";
import OrdersTable, { TERMINAL } from "@/features/orders/OrdersTable";

const FILTERS = ["ALL", "OPEN", "FILLED", "CANCELLED", "REJECTED"] as const;
type FilterValue = (typeof FILTERS)[number];

function Timeline({ id }: { id: string }) {
  const q = useFetch((s) => api.order(id, s), [id]);
  return (
    <Async state={q} isEmpty={(d) => !d}>
      {(o) => {
        const items: ReadonlyArray<readonly [string, ReactNode]> = [
          ["Order", <span key="i" className="break-all whitespace-normal">{o.order_id}</span>],
          ["Instrument", `${o.exchange_id ?? ""} ${o.symbol}`],
          ["Side / type", `${o.side} ${o.order_type} ${o.time_in_force ?? ""}`],
          ["Qty (filled)", `${o.quantity} (${o.filled_quantity})`],
          ["Limit", formatDecimal(o.limit_price)],
          ["Stop", formatDecimal(o.stop_price)],
          ["Avg fill", o.filled_quantity ? formatDecimal(o.avg_fill_price) : "—"],
          ["Reserved", `${o.currency ?? ""} ${formatDecimal(o.reserved_amount)}`],
        ];
        return (
          <div className="p-3">
            <dl className="grid grid-cols-2 gap-x-4 gap-y-3">
              {items.map(([k, v]) => (
                <div key={k} className={k === "Order" ? "col-span-2" : undefined}>
                  <dt className="text-fg-faint text-xs">{k}</dt>
                  <dd className="num text-left">{v}</dd>
                </div>
              ))}
            </dl>
            {o.rejection_reason && (
              <p className={`mt-1 ${o.status === "REJECTED" ? "text-down" : "text-fg-dim"}`}>
                {o.status === "REJECTED" ? "Rejected" : "Note"}: {o.rejection_reason}
              </p>
            )}
            <h3 className="mt-5 mb-2 border-t border-line pt-3 font-medium">Event timeline</h3>
            <ol className="border-l border-line pl-3">
              {(o.events ?? []).map((e) => (
                <li key={e.id} className="relative pb-3">
                  <span className="absolute -left-[15px] top-1.5 h-1.5 w-1.5 rounded-full bg-accent" />
                  <span className="font-mono text-fg-dim">{fmtTime(e.created_at, { date: true })}</span>{" "}
                  {e.from_status ? <>{statusBadge(e.from_status)} → </> : null}
                  {statusBadge(e.to_status)} <span className="text-fg-faint">{e.actor}{e.reason ? ` · ${e.reason}` : ""}</span>
                </li>
              ))}
              {!(o.events ?? []).length && <li className="text-fg-faint">No events recorded</li>}
            </ol>
          </div>
        );
      }}
    </Async>
  );
}

export default function OrdersPage() {
  const { accessToken } = useAuth();
  const [filter, setFilter] = useState<FilterValue>("ALL");
  const [selected, setSelected] = useState<OrderRecord | null>(null);
  const [toast, show] = useToast();
  const statusParam = filter === "ALL" ? undefined : filter === "OPEN" ? "ACTIVE" : filter;
  const q = useFetch((s) => api.allOrders({ status: statusParam }, s), [accessToken, statusParam], { enabled: !!accessToken });
  useReloadOnEvents("orders", q.reload);
  if (!accessToken) return <RequireAuthNotice what="the order blotter" />;
  const rows = (q.data?.orders ?? []).filter((o) =>
    filter === "ALL" ? true : filter === "OPEN" ? !TERMINAL.has(o.status) : o.status === filter,
  );
  return (
    <div className="grid min-h-full gap-3 p-3 xl:grid-cols-[minmax(0,1fr)_420px]">
      <Pane
        title={`Order blotter (${rows.length}/${q.data?.total ?? rows.length})`}
        right={
          <>
            <Toast toast={toast} />
            <Seg label="Status filter" options={FILTERS} value={filter} onChange={setFilter} />
          </>
        }
      >
        <Async state={q} isEmpty={() => false}>
          {() => (
            <OrdersTable
              orders={rows}
              selectedId={selected?.order_id}
              onSelect={setSelected}
              onChanged={(m) => {
                show(m);
                q.reload();
              }}
              onError={(m) => show(m, "error")}
              empty="No orders match this filter"
            />
          )}
        </Async>
      </Pane>
      <Pane title={selected ? `Order ${selected.symbol} ${selected.side}` : "Order detail"}>
        {selected ? (
          <Timeline key={selected.order_id} id={selected.order_id} />
        ) : (
          <div className="p-3 text-fg-faint">Select an order to inspect its event timeline.</div>
        )}
      </Pane>
    </div>
  );
}
