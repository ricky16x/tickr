"use client";
import { memo } from "react";
import { api } from "@/lib/api";
import { useBook, useFetch, useMarketSubscription, useThrottled } from "@/lib/hooks";
import { formatDecimal } from "@/lib/money";
import { ErrorState } from "@/components/ui";

const Row = memo(function Row({ price, qty, userQty, max, side, onPick }) {
  const pct = max ? Math.min(100, (qty / max) * 100) : 0;
  return (
    <div className="depth-row" role="button" tabIndex={0} aria-label={`${side} ${price}`} onClick={() => onPick(price)} onKeyDown={(e) => e.key === "Enter" && onPick(price)}>
      <span className="depth-bar" style={{ width: `${pct}%`, background: side === "ask" ? "var(--color-down)" : "var(--color-up)" }} />
      <span className={`num !text-left relative ${side === "ask" ? "down" : "up"}`}>{formatDecimal(price)}</span>
      <span className="num relative">{qty.toLocaleString("en-US")}</span>
      <span className="num relative text-fg-faint">{userQty ? userQty.toLocaleString("en-US") : ""}</span>
    </div>
  );
});

/**
 * Combined user + synthetic depth from GET /matching/book (REST snapshot) refreshed
 * by WS `orderbook` events (which signal a change; snapshot stays authoritative).
 */
export default function DepthLadder({ exchange, symbol, depth = 8, onPick }) {
  useMarketSubscription("orderbook", symbol ? [symbol] : []);
  const wsBook = useThrottled(useBook(symbol), 750); // orderbook.updated is a change signal; refetch <= ~1.3/s
  const q = useFetch((s) => api.matchingBook(exchange, symbol, depth, s), [exchange, symbol, depth, wsBook], {
    enabled: !!symbol && !!exchange,
  });
  const book = q.data;
  if (q.error && !book) return <ErrorState error={q.error} onRetry={q.reload} />;
  if (!book) return <div className="p-3 text-fg-faint">Loading book…</div>;
  const bids = (book.bids ?? []).slice(0, depth);
  const asks = (book.asks ?? []).slice(0, depth);
  const qty = (l) => (l.user_quantity ?? 0) + (l.synthetic_quantity ?? 0);
  const max = Math.max(1, ...bids.map(qty), ...asks.map(qty));
  const bestBid = bids[0]?.price;
  const bestAsk = asks[0]?.price;
  return (
    <div className="text-[11.5px]" aria-label="Order book depth">
      <div className="depth-row !h-5 text-fg-faint">
        <span>PRICE</span>
        <span className="text-right">SIZE</span>
        <span className="text-right" title="Aggregate resting limit-order quantity from real user accounts">USERS</span>
      </div>
      {[...asks].reverse().map((l) => (
        <Row key={`a${l.price_minor}`} price={l.price} qty={qty(l)} userQty={l.user_quantity} max={max} side="ask" onPick={onPick} />
      ))}
      <div className="flex items-center justify-between border-y border-line bg-canvas px-2 h-6 num !text-left">
        <span className="text-fg-faint">SPREAD</span>
        <span>
          {bestBid && bestAsk ? `${formatDecimal(bestBid)} / ${formatDecimal(bestAsk)}` : "—"}
        </span>
      </div>
      {bids.map((l) => (
        <Row key={`b${l.price_minor}`} price={l.price} qty={qty(l)} userQty={l.user_quantity} max={max} side="bid" onPick={onPick} />
      ))}
      {!bids.length && !asks.length && <div className="p-3 text-fg-faint">Book is empty</div>}
    </div>
  );
}
