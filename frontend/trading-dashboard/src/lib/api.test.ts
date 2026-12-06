import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api, ApiError, adminRequest } from "./api";
import { authStore, clearSession, refreshSession, setSession } from "./auth";
import { toBigInt } from "./money";

const json = (status: number, body: unknown) => ({ ok: status < 400, status, text: async () => JSON.stringify(body) });

beforeEach(() => {
  clearSession();
});
afterEach(() => vi.unstubAllGlobals());

describe("api client", () => {
  it("sends Bearer token and Idempotency-Key on order submit", async () => {
    setSession({ access_token: "tok", refresh_token: "r", expires_at: new Date(Date.now() + 3600e3).toISOString() });
    const f = vi.fn().mockResolvedValue(json(201, { order_id: "o1", status: "OPEN" }));
    vi.stubGlobal("fetch", f);
    await api.submitOrder({ symbol: "X" }, "key-1");
    const [url, init] = f.mock.calls[0] as [string, { headers: Record<string, string> }];
    expect(url).toBe("/gw/api/v1/orders");
    expect(init.headers.Authorization).toBe("Bearer tok");
    expect(init.headers["Idempotency-Key"]).toBe("key-1");
  });

  it("silently refreshes once on 401 then retries", async () => {
    setSession({ access_token: "old", refresh_token: "r1", expires_at: new Date(Date.now() + 3600e3).toISOString() });
    const f = vi
      .fn()
      .mockResolvedValueOnce(json(401, { error: { code: "UNAUTHORIZED", message: "expired" } }))
      .mockResolvedValueOnce({
        ok: true,
        status: 200,
        json: async () => ({ access_token: "new", refresh_token: "r2", expires_at: new Date(Date.now() + 3600e3).toISOString() }),
      })
      .mockResolvedValueOnce(json(200, { orders: [] }));
    vi.stubGlobal("fetch", f);
    const r = await api.orders({});
    expect(r).toEqual({ orders: [] });
    expect(f).toHaveBeenCalledTimes(3);
    expect((f.mock.calls[2][1] as { headers: Record<string, string> }).headers.Authorization).toBe("Bearer new");
    expect(authStore.get().refreshToken).toBe("r2");
  });

  it("normalises backend errors into ApiError", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(json(400, { error: { code: "INVALID_ARGUMENT", message: "bad qty" } })));
    await expect(api.exchanges()).rejects.toMatchObject({ name: "ApiError", status: 400, code: "INVALID_ARGUMENT", message: "bad qty" });
    expect(new ApiError(1, "c", "m")).toBeInstanceOf(Error);
  });

  it("admin calls go to /admin-api with X-Admin-API-Key and no bearer", async () => {
    setSession({ access_token: "tok", refresh_token: "r", expires_at: new Date(Date.now() + 3600e3).toISOString() });
    const f = vi.fn().mockResolvedValue(json(200, {}));
    vi.stubGlobal("fetch", f);
    await adminRequest("/status", { key: "k" });
    const [url, init] = f.mock.calls[0] as [string, { headers: Record<string, string> }];
    expect(url).toBe("/admin-api/api/v1/admin/simulation/status");
    expect(init.headers["X-Admin-API-Key"]).toBe("k");
    expect(init.headers.Authorization).toBeUndefined();
  });

  it("keeps session on transient 429/503 refresh failures and clears only on 401/403", async () => {
    setSession({ access_token: "tok", refresh_token: "r1", expires_at: new Date(Date.now() + 3600e3).toISOString() });
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValueOnce(json(429, { error: "rate limited" })).mockResolvedValueOnce(json(401, { error: "revoked" })),
    );

    expect(await refreshSession()).toBe(false);
    expect(authStore.get().refreshToken).toBe("r1");

    expect(await refreshSession()).toBe(false);
    expect(authStore.get().refreshToken).toBeNull();

    expect(toBigInt(undefined)).toBe(0n);
    expect(toBigInt("-4200")).toBe(-4200n);
  });
});
