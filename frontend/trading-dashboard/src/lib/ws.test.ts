import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { WsEnvelope } from "@/types";

class FakeWS {
  static instances: FakeWS[] = [];
  url: string;
  readyState = 0;
  sent: Array<Record<string, unknown>> = [];
  onopen: (() => void) | null = null;
  onclose: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onerror: (() => void) | null = null;

  constructor(url: string) {
    this.url = url;
    FakeWS.instances.push(this);
  }
  send(d: string) {
    this.sent.push(JSON.parse(d) as Record<string, unknown>);
  }
  close() {
    this.readyState = 3;
    this.onclose?.();
  }
  open() {
    this.readyState = 1;
    this.onopen?.();
  }
  emit(obj: Record<string, unknown>) {
    this.onmessage?.({ data: JSON.stringify(obj) });
  }
}

let rafQueue: Array<() => void>;
beforeEach(() => {
  FakeWS.instances = [];
  rafQueue = [];
  vi.stubGlobal("WebSocket", FakeWS);
  vi.stubGlobal("requestAnimationFrame", (fn: () => void) => rafQueue.push(fn));
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("ManagedSocket", () => {
  it("coalesces a burst of frames into one rAF batch", async () => {
    const { ManagedSocket } = await import("./ws");
    const batches: WsEnvelope[][] = [];
    const s = new ManagedSocket("/ws/v1/market", { onBatch: (b) => batches.push(b) });
    s.start();
    const ws = FakeWS.instances[0];
    ws.open();
    for (let i = 0; i < 500; i++) ws.emit({ type: "quote.updated", i });
    expect(batches).toHaveLength(0);
    expect(rafQueue).toHaveLength(1);
    rafQueue.shift()?.();
    expect(batches).toHaveLength(1);
    expect(batches[0]).toHaveLength(500);
    s.stop();
  });

  it("reconnects with increasing backoff if closed immediately after open", async () => {
    const { ManagedSocket } = await import("./ws");
    const s = new ManagedSocket("/ws/v1/market", {});
    s.start();
    FakeWS.instances[0].open();
    FakeWS.instances[0].close();
    expect(FakeWS.instances).toHaveLength(1);
    vi.advanceTimersByTime(250);
    expect(FakeWS.instances).toHaveLength(2);
    FakeWS.instances[1].open();
    FakeWS.instances[1].close();
    vi.advanceTimersByTime(300);
    expect(FakeWS.instances).toHaveLength(2);
    vi.advanceTimersByTime(250);
    expect(FakeWS.instances).toHaveLength(3);
    s.stop();
  });

  it("fetches WS tickets through same-origin /gw/api/v1/ws/ticket and resets private events cleanly", async () => {
    const { setSession, clearSession } = await import("./auth");
    const { ManagedSocket, privateEvents, resetPrivateEvents } = await import("./ws");
    const f = vi.fn().mockResolvedValue({ ok: true, status: 200, json: async () => ({ ticket: "tic-1" }) });
    vi.stubGlobal("fetch", f);
    setSession({ access_token: "tok-1", refresh_token: "r1", user: { id: "u1", email: "a@b.c" } });
    const priv = new ManagedSocket("/ws/v1/orders", { needsAuth: true });
    priv.start();
    await Promise.resolve();
    expect(f.mock.calls[0][0]).toBe("/gw/api/v1/ws/ticket");
    priv.stop();

    privateEvents.set({
      orders: 2,
      portfolio: 1,
      lastOrderEvent: { type: "x" },
      riskAlerts: [{ event_id: "1" }],
      lastTrade: { event_id: "2" },
    });
    resetPrivateEvents();
    expect(privateEvents.get()).toEqual({ orders: 0, portfolio: 0, lastOrderEvent: null, riskAlerts: [], lastTrade: null });
    clearSession();
  });

  it("re-sends active subscriptions when the market socket reopens", async () => {
    const ws = await import("./ws");
    const off = ws.subscribeMarket("quotes", "reliance");
    FakeWS.instances.at(-1)?.open();
    const sent = FakeWS.instances.at(-1)?.sent ?? [];
    expect(sent.some((m) => m.action === "subscribe" && Array.isArray(m.instruments) && m.instruments[0] === "RELIANCE")).toBe(true);
    off();
    ws.marketSocket.stop();
  });
});
