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

import { api } from "@/lib/api";
import OrderTicket from "./OrderTicket";

const inst = { symbol: "RELIANCE", exchange_id: "NSE-SIM", currency: "INR", lot_size: 1, tick_size_minor: 5 };

beforeEach(() => vi.clearAllMocks());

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
    expect(key).toBe("idem-1");
    expect(await screen.findByText(/OPEN: BUY 15 RELIANCE/)).toBeInTheDocument();
  });

  it("surfaces backend rejections without clearing the ticket", async () => {
    api.submitOrder.mockRejectedValue(new Error("insufficient funds"));
    render(<OrderTicket instrument={inst} />);
    fireEvent.change(screen.getByLabelText(/quantity/i), { target: { value: "5" } });
    fireEvent.change(screen.getByLabelText(/limit price/i), { target: { value: "10.00" } });
    fireEvent.click(screen.getByRole("button", { name: /buy reliance/i }));
    expect(await screen.findByText("insufficient funds")).toBeInTheDocument();
    expect(screen.getByLabelText(/quantity/i)).toHaveValue("5");
  });
});
