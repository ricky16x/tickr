"use client";
import { useEffect, useMemo, useRef, useState } from "react";
import { api, newIdempotencyKey } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useFetch, useHotkey, useQuote } from "@/lib/hooks";
import { CURRENCY_SYMBOL, formatMinor, notionalMinor, parseDecimalToMinor } from "@/lib/money";
import { useToast } from "@/components/ui";

const TYPES = ["MARKET", "LIMIT", "STOP_MARKET", "STOP_LIMIT"];
const TIFS = ["DAY", "GTC", "IOC"];

export default function OrderTicket({ instrument, price, onPlaced }) {
  const { accessToken } = useAuth();
  const [side, setSide] = useState("BUY");
  const [type, setType] = useState("LIMIT");
  const [tif, setTif] = useState("DAY");
  const [qty, setQty] = useState("");
  const [limit, setLimit] = useState("");
  const [stop, setStop] = useState("");
  const [errors, setErrors] = useState({});
  const [pending, setPending] = useState(false);
  const [toast, show] = useToast();
  const idem = useRef(newIdempotencyKey()); // one key per ticket attempt => safe retries
  const qtyRef = useRef(null);
  const quote = useQuote(instrument?.symbol);
  const resetKey = () => {
    idem.current = newIdempotencyKey();
  };

  useEffect(() => {
    setLimit("");
    setStop("");
    setErrors({});
    resetKey();
  }, [instrument?.id, instrument?.symbol]);

  useEffect(() => {
    if (price !== undefined && price !== null) {
      setLimit(String(price));
      resetKey();
    }
  }, [price]);
  useHotkey("b", () => (setSide("BUY"), resetKey()));
  useHotkey("s", () => (setSide("SELL"), resetKey()));
  useHotkey("q", (e) => (e.preventDefault(), qtyRef.current?.focus()));

  const cur = instrument?.currency ?? "INR";
  const bal = useFetch((s) => api.balance(s), [accessToken], { enabled: !!accessToken });
  const account = bal.data?.accounts?.find((a) => a.currency === cur);

  const refPrice = type === "MARKET" || type === "STOP_MARKET" ? quote?.last ?? null : limit || null;
  const estMinor = useMemo(() => {
    const q = /^\d+$/.test(qty) && BigInt(qty) > 0n ? qty : null;
    return refPrice && q ? notionalMinor(refPrice, q) : null;
  }, [refPrice, qty]);

  function validate() {
    const e = {};
    const lot = BigInt(instrument?.lot_size || 1);
    if (!/^\d+$/.test(qty) || BigInt(qty) <= 0n) e.qty = "Whole-number quantity > 0";
    else if (BigInt(qty) % lot !== 0n) e.qty = `Must be a multiple of lot size ${lot}`;
    const needLimit = type === "LIMIT" || type === "STOP_LIMIT";
    const needStop = type === "STOP_MARKET" || type === "STOP_LIMIT";
    const tick = BigInt(instrument?.tick_size_minor || 1);
    for (const [on, v, k] of [[needLimit, limit, "limit"], [needStop, stop, "stop"]]) {
      if (!on) continue;
      const m = parseDecimalToMinor(v);
      if (m === null || m <= 0n) e[k] = "Enter a price with up to 2 decimals";
      else if (m % tick !== 0n) e[k] = `Price must align to tick ${formatMinor(tick)}`;
    }
    setErrors(e);
    return !Object.keys(e).length;
  }

  async function submit(ev) {
    ev.preventDefault();
    if (!accessToken) return show("Sign in to place orders", "error");
    if (!instrument || !validate()) return;
    const body = {
      exchange_id: instrument.exchange_id,
      symbol: instrument.symbol,
      side,
      order_type: type,
      time_in_force: tif,
      quantity: Number(qty),
    };
    if (type === "LIMIT" || type === "STOP_LIMIT") body.limit_price = limit;
    if (type === "STOP_MARKET" || type === "STOP_LIMIT") body.stop_price = stop;
    setPending(true);
    try {
      const o = await api.submitOrder(body, idem.current);
      show(`${o.status}: ${side} ${qty} ${instrument.symbol} · order ${String(o.order_id ?? "").slice(0, 8)}`);
      idem.current = newIdempotencyKey(); // next order gets a fresh key
      setQty("");
      setLimit(""); // fresh price for the next order (ladder click or typing)
      setStop("");
      onPlaced?.(o);
      bal.reload();
    } catch (err) {
      // Keep the same key ONLY for network errors or 5xx outages so retries do not double-submit;
      // regenerate after any 4xx business/validation rejection so edits can be resubmitted cleanly.
      if (err?.status >= 400 && err.status < 500) {
        resetKey();
      }
      show(err.message, "error");
    } finally {
      setPending(false);
    }
  }

  const err = (k) => errors[k] && <p className="mt-0.5 text-down">{errors[k]}</p>;
  return (
    <form id="order-ticket" onSubmit={submit} noValidate className="flex flex-col gap-2 p-2" aria-label="Order ticket">
      <div role="status" aria-live="polite" className={toast ? `border px-2 py-1.5 text-[12px] ${toast.kind === "error" ? "border-[#6b2c29] text-down" : "border-[#1d5a40] text-up"}` : "sr-only"}>
        {toast?.text}
      </div>
      <div className="grid grid-cols-2 gap-px">
        <button type="button" className={`btn ${side === "BUY" ? "btn-buy" : ""}`} aria-pressed={side === "BUY"} onClick={() => (setSide("BUY"), resetKey())}>
          Buy <kbd className="font-mono opacity-80">B</kbd>
        </button>
        <button type="button" className={`btn ${side === "SELL" ? "btn-sell" : ""}`} aria-pressed={side === "SELL"} onClick={() => (setSide("SELL"), resetKey())}>
          Sell <kbd className="font-mono opacity-80">S</kbd>
        </button>
      </div>
      <div className="grid grid-cols-2 gap-2">
        <div>
          <label className="lbl" htmlFor="ot-type">Type</label>
          <select id="ot-type" className="field" value={type} onChange={(e) => (setType(e.target.value), resetKey())}>
            {TYPES.map((t) => <option key={t}>{t}</option>)}
          </select>
        </div>
        <div>
          <label className="lbl" htmlFor="ot-tif">Time in force</label>
          <select id="ot-tif" className="field" value={tif} onChange={(e) => (setTif(e.target.value), resetKey())}>
            {TIFS.map((t) => <option key={t}>{t}</option>)}
          </select>
        </div>
      </div>
      <div>
        <label className="lbl" htmlFor="ot-qty">Quantity <span className="normal-case text-fg-faint">(Q)</span></label>
        <input id="ot-qty" ref={qtyRef} className="field num !text-left" inputMode="numeric" value={qty} onChange={(e) => (setQty(e.target.value.trim()), resetKey())} aria-invalid={!!errors.qty} />
        {err("qty")}
      </div>
      {(type === "LIMIT" || type === "STOP_LIMIT") && (
        <div>
          <label className="lbl" htmlFor="ot-limit">Limit price</label>
          <input id="ot-limit" className="field num !text-left" inputMode="decimal" value={limit} onChange={(e) => (setLimit(e.target.value.trim()), resetKey())} aria-invalid={!!errors.limit} />
          {err("limit")}
        </div>
      )}
      {(type === "STOP_MARKET" || type === "STOP_LIMIT") && (
        <div>
          <label className="lbl" htmlFor="ot-stop">Stop price</label>
          <input id="ot-stop" className="field num !text-left" inputMode="decimal" value={stop} onChange={(e) => (setStop(e.target.value.trim()), resetKey())} aria-invalid={!!errors.stop} />
          {err("stop")}
        </div>
      )}
      <dl className="grid grid-cols-2 gap-y-0.5 text-fg-dim">
        <dt>Est. value</dt>
        <dd className="num">{estMinor !== null ? `${CURRENCY_SYMBOL[cur] ?? ""}${formatMinor(estMinor)}` : "—"}</dd>
        <dt>Available</dt>
        <dd className="num">{account ? `${CURRENCY_SYMBOL[cur] ?? ""}${account.available.replace(/\B(?=(\d{3})+(?!\d))/g, ",")}` : accessToken ? "…" : "sign in"}</dd>
      </dl>
      <button className={`btn !h-8 ${side === "BUY" ? "btn-buy" : "btn-sell"}`} disabled={pending || !instrument} type="submit">
        {pending ? "Submitting…" : `${side} ${instrument?.symbol ?? ""}`}
      </button>
    </form>
  );
}
