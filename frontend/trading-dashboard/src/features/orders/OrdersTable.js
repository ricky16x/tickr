"use client";
import { useState } from "react";
import { api } from "@/lib/api";
import { formatDecimal } from "@/lib/money";
import { DataTable, fmtTime, statusBadge } from "@/components/ui";

export const TERMINAL = new Set(["FILLED", "CANCELLED", "REJECTED", "EXPIRED"]);

export default function OrdersTable({ orders, onSelect, selectedId, onChanged, onError, compact = false, empty = "No orders", highlightId }) {
  const [busy, setBusy] = useState({});
  async function cancel(o, e) {
    e.stopPropagation();
    setBusy((b) => ({ ...b, [o.order_id]: true }));
    try {
      await api.cancelOrder(o.order_id);
      onChanged?.(`Cancel requested for ${o.symbol}`);
    } catch (err) {
      onError?.(err.message);
    } finally {
      setBusy((b) => ({ ...b, [o.order_id]: false }));
    }
  }
  const cols = [
    { key: "created_at", label: "Time", render: (o) => <span className="font-mono text-fg-dim">{fmtTime(o.created_at)}</span>, sort: (o) => o.created_at },
    { key: "symbol", label: "Symbol", render: (o) => <span className="font-mono">{o.symbol}</span> },
    { key: "side", label: "Side", render: (o) => <span className={o.side === "BUY" ? "up" : "down"}>{o.side}</span> },
    { key: "order_type", label: "Type", render: (o) => <span className="text-fg-dim">{o.order_type}</span> },
    { key: "quantity", label: "Qty", align: "r" },
    { key: "filled_quantity", label: "Filled", align: "r" },
    { key: "limit_price", label: "Limit", align: "r", render: (o) => formatDecimal(o.limit_price || o.stop_price) },
    { key: "avg_fill_price", label: "Avg fill", align: "r", render: (o) => (o.filled_quantity ? formatDecimal(o.avg_fill_price) : "—") },
    { key: "status", label: "Status", render: (o) => statusBadge(o.status) },
    {
      key: "act",
      label: "",
      sortable: false,
      render: (o) =>
        TERMINAL.has(o.status) ? null : (
          <button className="btn !px-2" disabled={busy[o.order_id] || o.status === "PENDING_CANCEL"} onClick={(e) => cancel(o, e)} aria-label={`Cancel ${o.side} ${o.quantity} ${o.symbol}${o.limit_price ? ` at ${o.limit_price}` : ""}, order ${String(o.order_id).slice(0, 8)}`}>
            Cancel
          </button>
        ),
    },
  ].filter((c) => !compact || !["order_type", "avg_fill_price"].includes(c.key));
  return (
    <DataTable
      columns={cols}
      rows={orders}
      rowKey={(o) => o.order_id}
      onRowClick={onSelect}
      selectedKey={selectedId}
      rowClass={(o) => (o.order_id === highlightId ? "flash-up" : "")}
      initialSort={{ key: "created_at", dir: "desc" }}
      empty={empty}
    />
  );
}
