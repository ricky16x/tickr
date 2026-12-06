"use client";
import { useEffect } from "react";

export default function TradingInfoModal({ open, onClose }: { open: boolean; onClose: () => void }) {
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);

  if (!open) return null;

  return (
    <div className="modal-backdrop fixed inset-0 z-50 flex items-center justify-center bg-black/70 p-4" onMouseDown={onClose}>
      <div
        role="dialog"
        aria-label="Trading info and terminology"
        className="modal-panel pane max-h-[88vh] w-[min(760px,96vw)] border border-line bg-surface overflow-hidden"
        onMouseDown={(e) => e.stopPropagation()}
      >
        <header className="pane-h !h-8">
          <span className="font-semibold text-fg">Trading Info · How to Book, Sell &amp; Order Terms</span>
          <button type="button" className="btn !h-5 ml-auto" onClick={onClose}>
            Close (Esc)
          </button>
        </header>
        <div className="pane-b space-y-4 p-4 text-[12px] leading-relaxed text-fg-dim">
          <section className="grid gap-3 md:grid-cols-2">
            <div className="border border-line bg-canvas p-3">
              <h3 className="mb-1 text-[11px] font-semibold uppercase tracking-wider up">How to Book (Buy)</h3>
              <ol className="list-decimal space-y-1 pl-4">
                <li>Select an instrument in the top bar (ensure its exchange session shows <span className="badge ok">OPEN</span>).</li>
                <li>Click <strong className="text-fg">Buy (B)</strong> in the Order Ticket.</li>
                <li>Pick <strong className="text-fg">MARKET</strong> (fills immediately at best Ask) or <strong className="text-fg">LIMIT</strong> (click an Ask/Bid row in the Order Book or type a limit price).</li>
                <li>Enter a whole-number <strong className="text-fg">Quantity (Q)</strong> aligned to Lot Size and click <strong className="text-fg">BUY</strong>. Required cash is moved to <strong className="text-fg">Reserved</strong> until filled or cancelled.</li>
              </ol>
            </div>
            <div className="border border-line bg-canvas p-3">
              <h3 className="mb-1 text-[11px] font-semibold uppercase tracking-wider down">How to Sell</h3>
              <ol className="list-decimal space-y-1 pl-4">
                <li>You must hold unreserved shares of that symbol in <strong className="text-fg">Positions</strong> (check Available shares in Portfolio).</li>
                <li>Click <strong className="text-fg">Sell (S)</strong> in the Order Ticket.</li>
                <li>Choose <strong className="text-fg">MARKET</strong> to exit immediately at best Bid, <strong className="text-fg">LIMIT</strong> to wait for your target price, or <strong className="text-fg">STOP_MARKET / STOP_LIMIT</strong> for stop-loss protection.</li>
                <li>Once matched, shares settle out and proceeds credit to <strong className="text-fg">Cash Available</strong> with Realized P&amp;L updated.</li>
              </ol>
            </div>
          </section>

          <section>
            <h3 className="mb-1.5 text-[11px] font-semibold uppercase tracking-wider text-fg">Order Types</h3>
            <dl className="grid gap-2 sm:grid-cols-2">
              <div className="border border-line bg-canvas p-2">
                <dt className="font-mono font-semibold text-fg">MARKET</dt>
                <dd>Fills immediately against resting opposite-side liquidity starting from Best Ask (Buy) or Best Bid (Sell). No limit price needed.</dd>
              </div>
              <div className="border border-line bg-canvas p-2">
                <dt className="font-mono font-semibold text-fg">LIMIT</dt>
                <dd>Executes only at your <strong className="text-fg">Limit price or better</strong> (Buy at ≤ Limit, Sell at ≥ Limit). Unfilled shares rest in the Order Book in price-time FIFO priority ahead of synthetic liquidity.</dd>
              </div>
              <div className="border border-line bg-canvas p-2">
                <dt className="font-mono font-semibold text-fg">STOP_MARKET</dt>
                <dd>Stays dormant until market trade price crosses your <strong className="text-fg">Stop price</strong> (Buy Stop triggers when price ≥ Stop; Sell Stop triggers when price ≤ Stop), then fires a <strong className="text-fg">MARKET</strong> order immediately.</dd>
              </div>
              <div className="border border-line bg-canvas p-2">
                <dt className="font-mono font-semibold text-fg">STOP_LIMIT</dt>
                <dd>Two prices: <strong className="text-fg">Stop price</strong> triggers the order, then places a <strong className="text-fg">LIMIT</strong> order at your <strong className="text-fg">Limit price</strong>. Example: hold at ₹300, set Stop ₹290 and Limit ₹288 so you exit if it drops to ₹290 without selling below ₹288.</dd>
              </div>
            </dl>
          </section>

          <section className="grid gap-3 sm:grid-cols-2">
            <div>
              <h3 className="mb-1 text-[11px] font-semibold uppercase tracking-wider text-fg">Time In Force (TIF)</h3>
              <ul className="space-y-1">
                <li><strong className="font-mono text-fg">DAY</strong> — Active until the current exchange session closes, then auto-expires.</li>
                <li><strong className="font-mono text-fg">GTC</strong> — Good-Till-Cancelled; persists across sessions until filled or cancelled.</li>
                <li><strong className="font-mono text-fg">IOC</strong> — Immediate-Or-Cancel; fills whatever matches right now and cancels the rest immediately.</li>
              </ul>
            </div>
            <div>
              <h3 className="mb-1 text-[11px] font-semibold uppercase tracking-wider text-fg">Chart &amp; Book Terms</h3>
              <ul className="space-y-1">
                <li><strong className="font-mono text-fg">MA(N) / SMA / EMA</strong> — Rolling Moving Point Average over the last <em>N</em> candles (updates live on every tick); EMA weights recent bars higher.</li>
                <li><strong className="font-mono text-fg">BB / RSI / MACD</strong> — Volatility envelope (20, 2σ), momentum oscillator (30 oversold / 70 overbought), and trend histogram.</li>
                <li><strong className="font-mono text-fg">Spread &amp; USERS</strong> — Best Bid / Best Ask gap; USERS column shows resting quantity from real trader accounts (prioritized before synthetic depth).</li>
                <li><strong className="font-mono text-fg">Tick &amp; Lot Size</strong> — Prices must be multiples of tick size (e.g. `0.05` on NSE-SIM, `0.01` on US-SIM); qty must be multiples of lot size.</li>
              </ul>
            </div>
          </section>
        </div>
      </div>
    </div>
  );
}
