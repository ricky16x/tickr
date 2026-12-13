"use client";
import { useEffect, useState } from "react";
import type { AdminSimulationStatus, Instrument } from "@/types";
import { adminRequest, api } from "@/lib/api";
import { invalidateInstrumentsCache } from "@/lib/instruments";
import { useFetch } from "@/lib/hooks";
import { ActionButton, Async, DataTable, MarketClocks, Pane, Toast, statusBadge, useToast } from "@/components/ui";

// Must match the scenario codes accepted by market-engine (sim.DefaultScenarios).
const SCENARIOS = ["NORMAL", "BULL_MARKET", "BEAR_MARKET", "HIGH_VOLATILITY", "MARKET_CRASH", "RECOVERY_RALLY"];
const KEY_STORE = "tickr.admin.key";

export default function AdminPage() {
  const [key, setKey] = useState("");
  const [draft, setDraft] = useState("");
  const [showKey, setShowKey] = useState(false);
  const [toast, show] = useToast();
  const [busy, setBusy] = useState<string | null>(null);
  const [speed, setSpeed] = useState("1");
  const [scenario, setScenario] = useState("NORMAL");
  const [shock, setShock] = useState({ exchange_id: "NSE-SIM", symbol: "", shock_bps: "-100", reason: "" });
  const [shockErr, setShockErr] = useState<Record<string, string>>({});
  const [confirmReset, setConfirmReset] = useState(false);
  const instQ = useFetch((s) => api.instruments({}, s), []);
  const sessionsQ = useFetch((s) => api.sessions(s), [], { refreshMs: 1000 });
  const list = instQ.data?.instruments ?? [];
  const sessions = sessionsQ.data?.sessions ?? [];

  useEffect(() => {
    const k = (window.sessionStorage.getItem(KEY_STORE) ?? "").trim();
    setKey(k);
    setDraft(k);
  }, []);

  const activeKey = key.trim();
  const [authPaused, setAuthPaused] = useState(false);
  const status = useFetch<AdminSimulationStatus>((s) => adminRequest("/status", { key: activeKey, signal: s }), [activeKey], {
    enabled: !!activeKey,
    refreshMs: authPaused ? 0 : 1000,
  });
  const st = status.data;

  useEffect(() => {
    const code = status.error?.status;
    if (code === 401 || code === 403 || code === 429) {
      setAuthPaused(true);
    } else if (st) {
      setAuthPaused(false);
    }
  }, [status.error?.status, st]);

  useEffect(() => {
    if (st?.active_scenario) setScenario(st.active_scenario);
    if (st?.speed_multiplier) setSpeed(String(st.speed_multiplier));
  }, [st?.active_scenario, st?.speed_multiplier]);

  async function act(name: string, path: string, method: string, body: unknown, ok: string) {
    setBusy(name);
    try {
      await adminRequest(path, { key: activeKey, method, body });
      show(ok);
      setAuthPaused(false);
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
    <div className="grid min-h-full grid-rows-[auto_auto_auto_1fr] gap-3 p-3">
      <Pane
        title={
          <span className="flex items-center gap-2">
            Authorisation
            {st ? (
              <span className="badge ok">Authenticated</span>
            ) : status.error ? (
              <span className="badge bad">Auth failed</span>
            ) : activeKey ? (
              <span className="badge warn">Checking…</span>
            ) : (
              <span className="badge warn">Key required</span>
            )}
          </span>
        }
        right={<Toast toast={toast} />}
      >
        <form
          className="flex flex-wrap items-end gap-3 p-3"
          onSubmit={(e) => {
            e.preventDefault();
            const cleaned = draft.trim();
            window.sessionStorage.setItem(KEY_STORE, cleaned);
            setDraft(cleaned);
            setAuthPaused(false);
            if (cleaned === activeKey) status.reload();
            else setKey(cleaned);
          }}
        >
          <div>
            <label className="lbl" htmlFor="ad-key">
              Admin API key (X-Admin-API-Key)
            </label>
            <div className="flex items-center gap-1">
              <input
                id="ad-key"
                className="field w-72"
                type={showKey ? "text" : "password"}
                autoComplete="off"
                placeholder="tickr_local_admin_key"
                value={draft}
                onChange={(e) => setDraft(e.target.value)}
              />
              <ActionButton type="button" variant="chip" onClick={() => setShowKey((s) => !s)}>
                {showKey ? "Hide" : "Show"}
              </ActionButton>
            </div>
          </div>
          <ActionButton variant="primary" type="submit" disabled={!draft.trim()}>
            Use key
          </ActionButton>
          <ActionButton
            type="button"
            onClick={() => {
              window.sessionStorage.removeItem(KEY_STORE);
              setAuthPaused(false);
              setKey("");
              setDraft("");
            }}
          >
            Forget
          </ActionButton>
          <span className="text-fg-faint">Held in this tab’s sessionStorage only and sent only to market-admin-service.</span>
        </form>
      </Pane>

      <Pane title="Simulation status">
        {!activeKey ? (
          <div className="p-3 text-fg-dim">
            Enter <code className="font-mono text-fg">ADMIN_API_KEY</code> above (default in <code className="font-mono text-fg">.env</code>:{" "}
            <code className="font-mono text-fg">tickr_local_admin_key</code>) and click <strong className="text-fg">Use key</strong> to load simulation controls.
          </div>
        ) : (
          <Async state={status} isEmpty={() => false}>
            {() =>
              st && (
                <div className="flex flex-wrap items-center gap-x-8 gap-y-2 p-3">
                  <div>{statusBadge(st.status)}</div>
                  <MarketClocks logicalTime={st.logical_time} />
                  <div>
                    <span className="text-fg-faint">UTC clock </span>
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
                  {sessions.length > 0 && (
                    <div className="flex flex-wrap items-center gap-3 border-l border-line pl-4">
                      {sessions.map((ses) => (
                        <span key={ses.exchange_id} className="flex items-center gap-1.5">
                          <span className="font-mono text-fg">{ses.exchange_id}</span>
                          {statusBadge(ses.state)}
                        </span>
                      ))}
                      <span className="text-[11px] text-fg-faint">
                        (India 09:15–15:30 IST · US 09:30–16:00 ET)
                      </span>
                    </div>
                  )}
                </div>
              )
            }
          </Async>
        )}
      </Pane>

      <div className="grid gap-3 lg:grid-cols-2">
        <Pane title="Run control">
          <div className="flex flex-col gap-3 p-3">
            <div className="flex flex-wrap gap-2">
              {(
                [
                  ["start", "Start", "/start", "Simulation started", "buy"],
                  ["stop", "Stop", "/stop", "Simulation stopped", "danger"],
                  ["pause", "Pause", "/pause", "Simulation paused", "default"],
                  ["resume", "Resume", "/resume", "Simulation resumed", "default"],
                ] as const
              ).map(([n, l, p, ok, variant]) => (
                <ActionButton
                  key={n}
                  type="button"
                  variant={variant}
                  loading={busy === n}
                  disabled={!!busy || !st}
                  onClick={() => void act(n, p, "POST", {}, ok)}
                >
                  {l}
                </ActionButton>
              ))}
            </div>
            <div className="flex items-end gap-2">
              <div>
                <label className="lbl" htmlFor="ad-speed">
                  Speed multiplier
                </label>
                <input
                  id="ad-speed"
                  className="field num text-left w-28"
                  inputMode="decimal"
                  value={speed}
                  onChange={(e) => setSpeed(e.target.value)}
                  aria-invalid={!speedOk}
                />
              </div>
              <ActionButton
                type="button"
                variant="primary"
                loading={busy === "speed"}
                disabled={!!busy || !speedOk || !st}
                onClick={() => void act("speed", "/speed", "PUT", { speed_multiplier: Number(speed) }, `Speed set to ${speed}×`)}
              >
                Apply
              </ActionButton>
              <div className="flex items-center gap-1">
                {[1, 10, 60, 300, 1000].map((v) => (
                  <ActionButton
                    key={v}
                    type="button"
                    variant="chip"
                    disabled={!!busy || !st}
                    onClick={() => {
                      setSpeed(String(v));
                      void act("speed", "/speed", "PUT", { speed_multiplier: v }, `Speed set to ${v}×`);
                    }}
                  >
                    {v}×
                  </ActionButton>
                ))}
              </div>
              {!speedOk && <span className="text-down">0 &lt; speed ≤ 1000</span>}
            </div>
            <div className="flex items-end gap-2">
              <div>
                <label className="lbl" htmlFor="ad-scn">
                  Scenario
                </label>
                <select id="ad-scn" className="field w-48" value={scenario} onChange={(e) => setScenario(e.target.value)}>
                  {SCENARIOS.map((s) => (
                    <option key={s}>{s}</option>
                  ))}
                </select>
              </div>
              <ActionButton
                type="button"
                variant="primary"
                loading={busy === "scenario"}
                disabled={!!busy || !st}
                onClick={() => void act("scenario", "/scenario", "POST", { scenario }, `Scenario → ${scenario}`)}
              >
                Apply
              </ActionButton>
            </div>
            <div className="border-t border-line pt-2">
              {!confirmReset ? (
                <ActionButton type="button" variant="danger" disabled={!!busy || !st} onClick={() => setConfirmReset(true)}>
                  Reset simulation…
                </ActionButton>
              ) : (
                <div role="alertdialog" aria-label="Confirm reset" className="flex flex-wrap items-center gap-2">
                  <span className="text-down">Reset restarts the simulation clock and clears stored price/candle history. Continue?</span>
                  <ActionButton
                    type="button"
                    variant="sell"
                    loading={busy === "reset"}
                    onClick={() => {
                      setConfirmReset(false);
                      void act("reset", "/reset", "POST", {}, "Simulation reset");
                    }}
                  >
                    Confirm reset
                  </ActionButton>
                  <ActionButton type="button" onClick={() => setConfirmReset(false)}>
                    Cancel
                  </ActionButton>
                </div>
              )}
            </div>
          </div>
        </Pane>
        <Pane title="Market shock injection">
          <form className="grid grid-cols-2 gap-3 p-3" onSubmit={sendShock} noValidate>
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
                className="field num text-left"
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
            <ActionButton className="col-span-2" variant="primary" loading={busy === "shock"} disabled={!st} type="submit">
              {busy === "shock" ? "Applying…" : "Inject shock"}
            </ActionButton>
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
                <ActionButton
                  type="button"
                  variant={i.trading_status === "ACTIVE" ? "danger" : "buy"}
                  className="btn-sm"
                  loading={busy === `inst-${i.id}`}
                  disabled={!!busy || !st}
                  onClick={() => toggle(i)}
                >
                  {i.trading_status === "ACTIVE" ? "Halt" : "Activate"}
                </ActionButton>
              ),
            },
          ]}
        />
      </Pane>
    </div>
  );
}
