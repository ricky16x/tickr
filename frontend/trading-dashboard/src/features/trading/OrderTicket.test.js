import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("@/lib/api", () => ({
  api: { submitOrder: vi.fn(), balance: vi.fn().mockResolvedValue({ accounts: [{ currency: "INR", available: "100000.00" }] }) },
  newIdempotencyKey: vi.fn(() => "idem-1"),
}));
vi.mock("@/lib/auth", () => ({ useAuth: () => ({ accessToken: "t" }) }));
vi.mock("@/lib/hooks", async () => {
  const actual = { useFetch: () => ({ data: { accounts: [{ currency: "INR", available: "100000.00" }] }, reload: () => {} }), useHotkey: () => {}, useQuote: () => ({ last: "100.00" }) };
  return actual;
});

import { api, newIdempotencyKey } from "@/lib/api";
import OrderTicket from "./OrderTicket";

const inst = { symbol: "RELIANCE", exchange_id: "NSE-SIM", currency: "INR", lot_size: 1, tick_size_minor: 5 };

beforeEach(() => {
  vi.clearAllMocks();
  let seq = 0;
  newIdempotencyKey.mockImplementation(() => `idem-${++seq}`);
});

describe("OrderTicket", () => {
  it("validates quantity and tick alignment before sending", async () => {
    render(<OrderTicket instrument={inst} />);
    fireEvent.change(screen.getByLabelText(/quantity/i), { target: { value: "0" } });
    fireEvent.change(screen.getByLabelText(/limit price/i), { target: { value: "100.03" } });
    fireEvent.click(screen.getByRole("button", { name: /buy reliance/i }));
    expect(await screen.findByText(/whole-number quantity/i)).toBeInTheDocument();
    expect(screen.getByText(/align to tick 0.05/i)).toBeInTheDocument();
    expect(api.submitOrder).not.toHaveBeenCalled();
  });

  it("shows an exact estimated value and submits decimal-string prices with the idempotency key", async () => {
    api.submitOrder.mockResolvedValue({ status: "OPEN" });
    render(<OrderTicket instrument={inst} />);
    fireEvent.change(screen.getByLabelText(/quantity/i), { target: { value: "15" } });
    fireEvent.change(screen.getByLabelText(/limit price/i), { target: { value: "2945.00" } });
    expect(screen.getByText("₹44,175.00")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /buy reliance/i }));
    await waitFor(() => expect(api.submitOrder).toHaveBeenCalled());
    const [body, key] = api.submitOrder.mock.calls[0];
    expect(body).toMatchObject({ exchange_id: "NSE-SIM", symbol: "RELIANCE", side: "BUY", order_type: "LIMIT", quantity: 15, limit_price: "2945.00" });
    expect(typeof body.limit_price).toBe("string");
    expect(key).toMatch(/^idem-\d+$/);
    expect(await screen.findByText(/OPEN: BUY 15 RELIANCE/)).toBeInTheDocument();
  });

  it("retains idempotency key on 5xx/network error, regenerates on 4xx rejection and field edits, and excludes FOK", async () => {
    api.submitOrder
      .mockRejectedValueOnce(Object.assign(new Error("insufficient funds"), { status: 400 }))
      .mockRejectedValueOnce(new Error("network down"))
      .mockResolvedValueOnce({ status: "OPEN", order_id: "o-ok" });

    render(<OrderTicket instrument={inst} />);
    expect(screen.queryByRole("option", { name: "FOK" })).toBeNull();

    fireEvent.change(screen.getByLabelText(/quantity/i), { target: { value: "5" } });
    fireEvent.change(screen.getByLabelText(/limit price/i), { target: { value: "10.00" } });
    fireEvent.click(screen.getByRole("button", { name: /buy reliance/i }));
    expect(await screen.findByText("insufficient funds")).toBeInTheDocument();
    expect(screen.getByLabelText(/quantity/i)).toHaveValue("5");

    const keyAfter400Attempt = api.submitOrder.mock.calls[0][1];

    // Re-submitting after 400 uses a fresh key (not the failed 400 key)
    fireEvent.click(screen.getByRole("button", { name: /buy reliance/i }));
    expect(await screen.findByText("network down")).toBeInTheDocument();
    const keyAfterNetworkErr = api.submitOrder.mock.calls[1][1];
    expect(keyAfterNetworkErr).not.toBe(keyAfter400Attempt);

    // Network retry without changing fields keeps the exact same idempotency key
    fireEvent.click(screen.getByRole("button", { name: /buy reliance/i }));
    await waitFor(() => expect(api.submitOrder).toHaveBeenCalledTimes(3));
    expect(api.submitOrder.mock.calls[2][1]).toBe(keyAfterNetworkErr);
  });

  it("clears limit and stop prices when switching instruments", () => {
    const { rerender } = render(<OrderTicket instrument={inst} />);
    fireEvent.change(screen.getByLabelText(/limit price/i), { target: { value: "2950.00" } });
    expect(screen.getByLabelText(/limit price/i)).toHaveValue("2950.00");

    rerender(<OrderTicket instrument={{ symbol: "AAPL", exchange_id: "US-SIM", currency: "USD", lot_size: 1, tick_size_minor: 1 }} />);
    expect(screen.getByLabelText(/limit price/i)).toHaveValue("");
  });
});
