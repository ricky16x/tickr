"use client";
import { useEffect, useMemo, useRef, useState } from "react";
import type { Instrument, OrderRecord, OrderSide, OrderType, SubmitOrderRequest, TimeInForce } from "@/types";
import { api, newIdempotencyKey } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useFetch, useHotkey, useQuote } from "@/lib/hooks";
import { CURRENCY_SYMBOL, formatMinor, notionalMinor, parseDecimalToMinor } from "@/lib/money";
import { ActionButton, useToast } from "@/components/ui";

const TYPES: readonly OrderType[] = ["MARKET", "LIMIT", "STOP_MARKET", "STOP_LIMIT"];
const TIFS: readonly TimeInForce[] = ["DAY", "GTC", "IOC"];

export default function OrderTicket({
  instrument,
  price,
  onPlaced,
}: {
  instrument: Instrument | null;
  price?: string | number;
  onPlaced?: (order: OrderRecord) => void;
}) {
  const { accessToken } = useAuth();
  const [side, setSide] = useState<OrderSide>("BUY");
  const [type, setType] = useState<OrderType>("LIMIT");
  const [tif, setTif] = useState<TimeInForce>("DAY");
  const [qty, setQty] = useState("");
  const [limit, setLimit] = useState("");
  const [stop, setStop] = useState("");
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [pending, setPending] = useState(false);
  const [limitFlash, setLimitFlash] = useState(false);
  const [toast, show] = useToast();
  const idem = useRef(newIdempotencyKey());
  const qtyRef = useRef<HTMLInputElement | null>(null);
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
      setLimitFlash(true);
      const t = setTimeout(() => setLimitFlash(false), 240);
      return () => clearTimeout(t);
    }
  }, [price]);

  useHotkey("b", () => {
    setSide("BUY");
    resetKey();
  });
  useHotkey("s", () => {
    setSide("SELL");
    resetKey();
  });
  useHotkey("q", (e) => {
    e.preventDefault();
    qtyRef.current?.focus();
  });

  const cur = instrument?.currency ?? "INR";
  const bal = useFetch((s) => api.balance(s), [accessToken], { enabled: !!accessToken });
  const account = bal.data?.accounts?.find((a) => a.currency === cur);

  const refPrice = type === "MARKET" || type === "STOP_MARKET" ? quote?.last ?? null : limit || null;
  const estMinor = useMemo(() => {
    const q = /^\d+$/.test(qty) && BigInt(qty) > 0n ? qty : null;
    return refPrice && q ? notionalMinor(refPrice, q) : null;
  }, [refPrice, qty]);

  function addQty(delta: number) {
    const curVal = /^\d+$/.test(qty) ? Number(qty) : 0;
    const lot = Math.max(1, instrument?.lot_size || 1);
    const next = Math.max(0, curVal + delta * lot);
    setQty(next === 0 ? "" : String(next));
    resetKey();
  }

  function validate(): boolean {
    const e: Record<string, string> = {};
    const lot = BigInt(instrument?.lot_size || 1);
    if (!/^\d+$/.test(qty) || BigInt(qty) <= 0n) e.qty = "Whole-number quantity > 0";
    else if (BigInt(qty) % lot !== 0n) e.qty = `Must be a multiple of lot size ${lot}`;
    const needLimit = type === "LIMIT" || type === "STOP_LIMIT";
    const needStop = type === "STOP_MARKET" || type === "STOP_LIMIT";
    const tick = BigInt(instrument?.tick_size_minor || 1);
    const checks: Array<[boolean, string, string]> = [
      [needLimit, limit, "limit"],
      [needStop, stop, "stop"],
    ];
    for (const [on, v, k] of checks) {
      if (!on) continue;
      const m = parseDecimalToMinor(v);
      if (m === null || m <= 0n) e[k] = "Enter a price with up to 2 decimals";
      else if (m % tick !== 0n) e[k] = `Price must align to tick ${formatMinor(tick)}`;
    }
    setErrors(e);
    return !Object.keys(e).length;
  }

  async function submit(ev: React.FormEvent) {
    ev.preventDefault();
    if (!accessToken) return show("Sign in to place orders", "error");
    if (!instrument || !validate()) return;
    const body: SubmitOrderRequest = {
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
      idem.current = newIdempotencyKey();
      setQty("");
      setLimit("");
      setStop("");
      onPlaced?.(o);
      bal.reload();
    } catch (err: unknown) {
      const apiErr = err as { status?: number; message?: string };
      if (apiErr?.status && apiErr.status >= 400 && apiErr.status < 500) {
        resetKey();
      }
      show(apiErr?.message ?? "Order failed", "error");
    } finally {
      setPending(false);
    }
  }

  const err = (k: string) => errors[k] && <p className="mt-0.5 text-down">{errors[k]}</p>;
  const quickPrice = (target: "limit" | "stop", val?: string) => {
    if (!val) return;
    if (target === "limit") setLimit(val);
    else setStop(val);
    resetKey();
  };

  return (
    <form id="order-ticket" onSubmit={submit} noValidate className="flex flex-col gap-3 p-3" aria-label="Order ticket">
      <div
        role="status"
        aria-live="polite"
        className={toast ? `rounded-md border px-3 py-2 text-[13px] ${toast.kind === "error" ? "border-[#7f1d1d] text-down" : "border-[#065f46] text-up"}` : "sr-only"}
      >
        {toast?.text}
      </div>
      <div className="grid grid-cols-2 gap-2">
        <button
          type="button"
          className={`btn ${side === "BUY" ? "btn-buy" : ""}`}
          aria-pressed={side === "BUY"}
          onClick={() => {
            setSide("BUY");
            resetKey();
          }}
        >
          Buy <kbd className="font-mono text-[11px] opacity-60">B</kbd>
        </button>
        <button
          type="button"
          className={`btn ${side === "SELL" ? "btn-sell" : ""}`}
          aria-pressed={side === "SELL"}
          onClick={() => {
            setSide("SELL");
            resetKey();
          }}
        >
          Sell <kbd className="font-mono text-[11px] opacity-60">S</kbd>
        </button>
      </div>
      <div className="grid grid-cols-2 gap-2">
        <div>
          <label className="lbl" htmlFor="ot-type">
            Type
          </label>
          <select
            id="ot-type"
            className="field"
            value={type}
            onChange={(e) => {
              setType(e.target.value as OrderType);
              resetKey();
            }}
          >
            {TYPES.map((t) => (
              <option key={t} value={t}>
                {t}
              </option>
            ))}
          </select>
        </div>
        <div>
          <label className="lbl" htmlFor="ot-tif">
            Time in force
          </label>
          <select
            id="ot-tif"
            className="field"
            value={tif}
            onChange={(e) => {
              setTif(e.target.value as TimeInForce);
              resetKey();
            }}
          >
            {TIFS.map((t) => (
              <option key={t} value={t}>
                {t}
              </option>
            ))}
          </select>
        </div>
      </div>
      <div>
        <div className="mb-1 flex items-center justify-between">
          <label className="lbl mb-0" htmlFor="ot-qty">
            Quantity <span className="normal-case text-fg-faint">(Q)</span>
          </label>
          <div className="flex gap-1">
            {[1, 5, 10].map((n) => (
              <button key={n} type="button" className="btn btn-chip" onClick={() => addQty(n)}>
                +{n}
              </button>
            ))}
            {qty && (
              <button
                type="button"
                className="btn btn-chip"
                onClick={() => {
                  setQty("");
                  resetKey();
                }}
              >
                Clear
              </button>
            )}
          </div>
        </div>
        <input
          id="ot-qty"
          ref={qtyRef}
          className="field num text-left"
          inputMode="numeric"
          value={qty}
          onChange={(e) => {
            setQty(e.target.value.trim());
            resetKey();
          }}
          aria-invalid={!!errors.qty}
        />
        {err("qty")}
      </div>
      {(type === "LIMIT" || type === "STOP_LIMIT") && (
        <div>
          <div className="mb-1 flex items-center justify-between">
            <label className="lbl mb-0" htmlFor="ot-limit">
              Limit price
            </label>
            <div className="flex gap-1">
              {quote?.bid && (
                <button type="button" className="btn btn-chip up" onClick={() => quickPrice("limit", quote.bid)}>
                  Bid
                </button>
              )}
              {quote?.last && (
                <button type="button" className="btn btn-chip" onClick={() => quickPrice("limit", quote.last)}>
                  Last
                </button>
              )}
              {quote?.ask && (
                <button type="button" className="btn btn-chip down" onClick={() => quickPrice("limit", quote.ask)}>
                  Ask
                </button>
              )}
            </div>
          </div>
          <input
            id="ot-limit"
            className={`field num text-left ${limitFlash ? "flash-up" : ""}`}
            inputMode="decimal"
            value={limit}
            onChange={(e) => {
              setLimit(e.target.value.trim());
              resetKey();
            }}
            aria-invalid={!!errors.limit}
          />
          {err("limit")}
        </div>
      )}
      {(type === "STOP_MARKET" || type === "STOP_LIMIT") && (
        <div>
          <div className="mb-1 flex items-center justify-between">
            <label className="lbl mb-0" htmlFor="ot-stop">
              Stop price
            </label>
            <div className="flex gap-1">
              {quote?.last && (
                <button type="button" className="btn btn-chip" onClick={() => quickPrice("stop", quote.last)}>
                  Last
                </button>
              )}
            </div>
          </div>
          <input
            id="ot-stop"
            className="field num text-left"
            inputMode="decimal"
            value={stop}
            onChange={(e) => {
              setStop(e.target.value.trim());
              resetKey();
            }}
            aria-invalid={!!errors.stop}
          />
          {err("stop")}
        </div>
      )}
      <dl className="grid grid-cols-2 gap-y-0.5 text-fg-dim">
        <dt>Est. value</dt>
        <dd className="num">{estMinor !== null ? `${CURRENCY_SYMBOL[cur] ?? ""}${formatMinor(estMinor)}` : "—"}</dd>
        <dt>Available</dt>
        <dd className="num">
          {account ? `${CURRENCY_SYMBOL[cur] ?? ""}${account.available.replace(/\B(?=(\d{3})+(?!\d))/g, ",")}` : accessToken ? "…" : "sign in"}
        </dd>
      </dl>
      <ActionButton className="h-10 text-[13px]" variant={side === "BUY" ? "buy" : "sell"} loading={pending} disabled={!instrument} type="submit">
        {pending ? "Submitting…" : `${side} ${instrument?.symbol ?? ""}`}
      </ActionButton>
    </form>
  );
}
