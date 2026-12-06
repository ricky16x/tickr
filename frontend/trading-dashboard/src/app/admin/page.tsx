"use client";
import { useEffect, useState } from "react";
import type { AdminSimulationStatus, Instrument } from "@/types";
import { adminRequest, api } from "@/lib/api";
import { invalidateInstrumentsCache } from "@/lib/instruments";
import { useFetch } from "@/lib/hooks";
import { Async, DataTable, Pane, Toast, statusBadge, useToast } from "@/components/ui";

const SCENARIOS = ["NORMAL", "BULL_MARKET", "BEAR_MARKET", "CRASH", "HIGH_VOLATILITY", "SIDEWAYS"];
const KEY_STORE = "tickr.admin.key";

export default function AdminPage() {
  const [key, setKey] = useState("");
  const [draft, setDraft] = useState("");
  const [toast, show] = useToast();
  const [busy, setBusy] = useState<string | null>(null);
  const [speed, setSpeed] = useState("1");
  const [scenario, setScenario] = useState("NORMAL");
  const [shock, setShock] = useState({ exchange_id: "NSE-SIM", symbol: "", shock_bps: "-100", reason: "" });
  const [shockErr, setShockErr] = useState<Record<string, string>>({});
  const [confirmReset, setConfirmReset] = useState(false);
  const instQ = useFetch((s) => api.instruments({}, s), []);
  const list = instQ.data?.instruments ?? [];

  useEffect(() => {
    const k = window.sessionStorage.getItem(KEY_STORE) ?? "";
    setKey(k);
    setDraft(k);
  }, []);

  const status = useFetch<AdminSimulationStatus>((s) => adminRequest("/status", { key, signal: s }), [key], { refreshMs: 2000 });
  const st = status.data;
  useEffect(() => {
    if (st?.active_scenario) setScenario(st.active_scenario);
    if (st?.speed_multiplier) setSpeed(String(st.speed_multiplier));
  }, [st?.active_scenario, st?.speed_multiplier]);

  async function act(name: string, path: string, method: string, body: unknown, ok: string) {
    setBusy(name);
    try {
      await adminRequest(path, { key, method, body });
      show(ok);
      status.reload();
      if (path.startsWith("/instruments")) {
        invalidateInstrumentsCache();
        instQ.reload();
      }
    } catch (e: unknown) {
      const err = e as { status?: number; message?: string };
      if (path.startsWith("/instruments")) {
        invalidateInstrumentsCache();
        instQ.reload();
      }
      show(`${err?.status === 401 || err?.status === 403 ? "Not authorised: " : ""}${err?.message ?? "Request failed"}`, "error");
    } finally {
      setBusy(null);
    }
  }

  const speedOk = Number(speed) > 0 && Number(speed) <= 1000;

  function sendShock(e: React.FormEvent) {
    e.preventDefault();
    const er: Record<string, string> = {};
    const bps = Number(shock.shock_bps);
    if (!Number.isInteger(bps) || bps === 0 || Math.abs(bps) > 5000) er.shock_bps = "Non-zero integer within ±5000 bps";
    if (!shock.exchange_id) er.exchange_id = "Exchange required";
    setShockErr(er);
    if (Object.keys(er).length) return;
    void act(
      "shock",
      "/shock",
      "POST",
      { exchange_id: shock.exchange_id, symbol: shock.symbol, shock_bps: bps, reason: shock.reason || "operator shock" },
      `Shock ${bps} bps applied to ${shock.symbol || shock.exchange_id}`,
    );
  }

  function toggle(i: Instrument) {
    const next = i.trading_status === "ACTIVE" ? "HALTED" : "ACTIVE";
    void act(
      `inst-${i.id}`,
      `/instruments/${i.id}`,
      "PUT",
      {
        trading_status: next,
        volatility_annual_bps: i.volatility_annual_bps,
        drift_annual_bps: i.drift_annual_bps,
        tick_size_minor: i.tick_size_minor,
        lot_size: i.lot_size,
      },
      `${i.symbol} → ${next}`,
    );
  }

  return (
    <div className="grid min-h-full grid-rows-[auto_auto_auto_1fr] gap-px bg-line">
      <Pane title="Authorisation" right={<Toast toast={toast} />}>
        <form
          className="flex flex-wrap items-end gap-2 p-2"
          onSubmit={(e) => {
            e.preventDefault();
            window.sessionStorage.setItem(KEY_STORE, draft);
            setKey(draft);
          }}
        >
          <div>
            <label className="lbl" htmlFor="ad-key">
              Admin API key (X-Admin-API-Key)
            </label>
            <input
              id="ad-key"
              className="field !w-72"
              type="password"
              autoComplete="off"
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
            />
          </div>
          <button className="btn" type="submit">
            Use key
          </button>
          <button
            className="btn"
            type="button"
            onClick={() => {
              window.sessionStorage.removeItem(KEY_STORE);
              setKey("");
              setDraft("");
            }}
          >
            Forget
          </button>
          <span className="text-fg-faint">Held in this tab’s sessionStorage only and sent only to market-admin-service.</span>
        </form>
      </Pane>

      <Pane title="Simulation status">
        <Async state={status} isEmpty={() => false}>
          {() =>
            st && (
              <div className="flex flex-wrap items-center gap-x-8 gap-y-2 p-2">
                <div>{statusBadge(st.status)}</div>
                <div>
                  <span className="text-fg-faint">Logical clock </span>
                  <span className="num">{st.logical_time}</span>
                </div>
                <div>
                  <span className="text-fg-faint">Speed </span>
                  <span className="num">{st.speed_multiplier}×</span>
                </div>
                <div>
                  <span className="text-fg-faint">Scenario </span>
                  <span className="num">{st.active_scenario}</span>
                </div>
                <div>
                  <span className="text-fg-faint">Tick interval </span>
                  <span className="num">{st.tick_interval_ms} ms</span>
                </div>
                <div>
                  <span className="text-fg-faint">Tick seq </span>
                  <span className="num">{st.tick_sequence}</span>
                </div>
                <div>
                  <span className="text-fg-faint">PRNG seed </span>
                  <span className="num">{st.prng_seed}</span>
                </div>
                <div>
                  <span className="text-fg-faint">Active instruments </span>
                  <span className="num">{st.active_instruments}</span>
                </div>
              </div>
            )
          }
        </Async>
      </Pane>

      <div className="grid gap-px bg-line lg:grid-cols-2">
        <Pane title="Run control">
          <div className="flex flex-col gap-3 p-2">
            <div className="flex flex-wrap gap-2">
              {(
                [
                  ["start", "Start", "/start", "Simulation started"],
                  ["stop", "Stop", "/stop", "Simulation stopped"],
                  ["pause", "Pause", "/pause", "Simulation paused"],
                  ["resume", "Resume", "/resume", "Simulation resumed"],
                ] as const
              ).map(([n, l, p, ok]) => (
                <button key={n} type="button" className="btn" disabled={!!busy || !st} onClick={() => void act(n, p, "POST", {}, ok)}>
                  {busy === n ? "…" : l}
                </button>
              ))}
            </div>
            <div className="flex items-end gap-2">
              <div>
                <label className="lbl" htmlFor="ad-speed">
                  Speed multiplier
                </label>
                <input
                  id="ad-speed"
                  className="field num !w-28"
                  inputMode="decimal"
                  value={speed}
                  onChange={(e) => setSpeed(e.target.value)}
                  aria-invalid={!speedOk}
                />
              </div>
              <button
                type="button"
                className="btn"
                disabled={!!busy || !speedOk}
                onClick={() => void act("speed", "/speed", "PUT", { speed_multiplier: Number(speed) }, `Speed set to ${speed}×`)}
              >
                Apply
              </button>
              {!speedOk && <span className="text-down">0 &lt; speed ≤ 1000</span>}
            </div>
            <div className="flex items-end gap-2">
              <div>
                <label className="lbl" htmlFor="ad-scn">
                  Scenario
                </label>
                <select id="ad-scn" className="field !w-48" value={scenario} onChange={(e) => setScenario(e.target.value)}>
                  {SCENARIOS.map((s) => (
                    <option key={s}>{s}</option>
                  ))}
                </select>
              </div>
              <button
                type="button"
                className="btn"
                disabled={!!busy}
                onClick={() => void act("scenario", "/scenario", "POST", { scenario }, `Scenario → ${scenario}`)}
              >
                Apply
              </button>
            </div>
            <div className="border-t border-line pt-2">
              {!confirmReset ? (
                <button type="button" className="btn btn-sell" disabled={!!busy} onClick={() => setConfirmReset(true)}>
                  Reset simulation…
                </button>
              ) : (
                <div role="alertdialog" aria-label="Confirm reset" className="flex flex-wrap items-center gap-2">
                  <span className="text-down">Reset restarts the simulation clock and clears stored price/candle history. Continue?</span>
                  <button
                    type="button"
                    className="btn btn-sell"
                    onClick={() => {
                      setConfirmReset(false);
                      void act("reset", "/reset", "POST", {}, "Simulation reset");
                    }}
                  >
                    Confirm reset
                  </button>
                  <button type="button" className="btn" onClick={() => setConfirmReset(false)}>
                    Cancel
                  </button>
                </div>
              )}
            </div>
          </div>
        </Pane>
        <Pane title="Market shock injection">
          <form className="grid grid-cols-2 gap-2 p-2" onSubmit={sendShock} noValidate>
            <div>
              <label className="lbl" htmlFor="sh-ex">
                Exchange
              </label>
              <select id="sh-ex" className="field" value={shock.exchange_id} onChange={(e) => setShock({ ...shock, exchange_id: e.target.value })}>
                {["NSE-SIM", "US-SIM"].map((x) => (
                  <option key={x}>{x}</option>
                ))}
              </select>
            </div>
            <div>
              <label className="lbl" htmlFor="sh-sym">
                Symbol (blank = exchange-wide)
              </label>
              <select id="sh-sym" className="field" value={shock.symbol} onChange={(e) => setShock({ ...shock, symbol: e.target.value })}>
                <option value="">Whole exchange</option>
                {list
                  .filter((i) => i.exchange_id === shock.exchange_id)
                  .map((i) => (
                    <option key={i.id}>{i.symbol}</option>
                  ))}
              </select>
            </div>
            <div>
              <label className="lbl" htmlFor="sh-bps">
                Shock (bps)
              </label>
              <input
                id="sh-bps"
                className="field num"
                inputMode="numeric"
                value={shock.shock_bps}
                onChange={(e) => setShock({ ...shock, shock_bps: e.target.value })}
                aria-invalid={!!shockErr.shock_bps}
              />
              {shockErr.shock_bps && <p className="mt-0.5 text-down">{shockErr.shock_bps}</p>}
            </div>
            <div>
              <label className="lbl" htmlFor="sh-rs">
                Reason
              </label>
              <input id="sh-rs" className="field" value={shock.reason} onChange={(e) => setShock({ ...shock, reason: e.target.value })} />
            </div>
            <button className="btn btn-primary col-span-2" disabled={!!busy} type="submit">
              {busy === "shock" ? "Applying…" : "Inject shock"}
            </button>
          </form>
        </Pane>
      </div>

      <Pane title="Instrument configuration">
        <DataTable
          rows={list}
          rowKey={(i) => i.id}
          columns={[
            { key: "symbol", label: "Symbol", render: (i) => <span className="font-mono">{i.symbol}</span> },
            { key: "exchange_id", label: "Exchange" },
            { key: "trading_status", label: "Status", render: (i) => statusBadge(i.trading_status) },
            { key: "volatility_annual_bps", label: "Vol bps", align: "r" },
            { key: "drift_annual_bps", label: "Drift bps", align: "r" },
            { key: "tick_size_minor", label: "Tick", align: "r" },
            { key: "lot_size", label: "Lot", align: "r" },
            {
              key: "act",
              label: "",
              sortable: false,
              render: (i) => (
                <button type="button" className="btn !h-5" disabled={!!busy} onClick={() => toggle(i)}>
                  {i.trading_status === "ACTIVE" ? "Halt" : "Activate"}
                </button>
              ),
            },
          ]}
        />
      </Pane>
    </div>
  );
}
