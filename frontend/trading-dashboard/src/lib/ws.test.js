import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

class FakeWS {
  static instances = [];
  constructor(url) {
    this.url = url;
    this.readyState = 0;
    this.sent = [];
    FakeWS.instances.push(this);
  }
  send(d) { this.sent.push(JSON.parse(d)); }
  close() { this.readyState = 3; this.onclose?.(); }
  open() { this.readyState = 1; this.onopen?.(); }
  emit(obj) { this.onmessage?.({ data: JSON.stringify(obj) }); }
}

let rafQueue;
beforeEach(() => {
  FakeWS.instances = [];
  rafQueue = [];
  vi.stubGlobal("WebSocket", FakeWS);
  vi.stubGlobal("requestAnimationFrame", (fn) => rafQueue.push(fn));
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("ManagedSocket", () => {
  it("coalesces a burst of frames into one rAF batch", async () => {
    const { ManagedSocket } = await import("./ws");
    const batches = [];
    const s = new ManagedSocket("/ws/v1/market", { onBatch: (b) => batches.push(b) });
    s.start();
    const ws = FakeWS.instances[0];
    ws.open();
    for (let i = 0; i < 500; i++) ws.emit({ type: "quote.updated", i });
    expect(batches).toHaveLength(0); // nothing rendered synchronously
    expect(rafQueue).toHaveLength(1); // exactly one frame scheduled
    rafQueue.shift()();
    expect(batches).toHaveLength(1);
    expect(batches[0]).toHaveLength(500);
    s.stop();
  });

  it("reconnects with backoff after an unexpected close", async () => {
    const { ManagedSocket } = await import("./ws");
    const s = new ManagedSocket("/ws/v1/market", {});
    s.start();
    FakeWS.instances[0].open();
    FakeWS.instances[0].close();
    expect(FakeWS.instances).toHaveLength(1);
    vi.advanceTimersByTime(300);
    expect(FakeWS.instances).toHaveLength(2);
    s.stop();
  });

  it("re-sends active subscriptions when the market socket reopens", async () => {
    const ws = await import("./ws");
    const off = ws.subscribeMarket("quotes", "reliance");
    FakeWS.instances.at(-1).open();
    const sent = FakeWS.instances.at(-1).sent;
    expect(sent.some((m) => m.action === "subscribe" && m.instruments[0] === "RELIANCE")).toBe(true);
    off();
    ws.marketSocket.stop();
  });
});
