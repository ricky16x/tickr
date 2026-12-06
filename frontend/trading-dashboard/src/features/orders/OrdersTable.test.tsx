import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { OrderRecord } from "@/types";

vi.mock("@/lib/api", () => ({ api: { cancelOrder: vi.fn() } }));
import OrdersTable from "./OrdersTable";

const mk = (id: string, over: Partial<OrderRecord> = {}): OrderRecord => ({
  order_id: id,
  symbol: "RELIANCE",
  side: "BUY",
  order_type: "LIMIT",
  quantity: 5,
  filled_quantity: 0,
  limit_price: "2945.00",
  status: "OPEN",
  created_at: "2026-12-02T10:00:00Z",
  ...over,
});

describe("OrdersTable", () => {
  it("gives every Cancel button a distinct accessible name (side, qty, symbol, price, id)", () => {
    render(<OrdersTable orders={[mk("aaaaaaaa-1"), mk("bbbbbbbb-2", { side: "SELL", quantity: 9, limit_price: "2950.00" })]} />);
    const names = screen.getAllByRole("button", { name: /^Cancel / }).map((b) => b.getAttribute("aria-label"));
    expect(new Set(names).size).toBe(2);
    expect(names[0]).toMatch(/Cancel BUY 5 RELIANCE at 2945.00, order aaaaaaaa/);
  });
  it("does not offer Cancel for terminal orders, allows retrying PENDING_CANCEL, and highlights the new row", () => {
    const { container } = render(
      <OrdersTable highlightId="x1" orders={[mk("x1"), mk("x2", { status: "FILLED" }), mk("x3", { status: "PENDING_CANCEL" })]} />,
    );
    const buttons = screen.getAllByRole("button", { name: /^Cancel / });
    expect(buttons).toHaveLength(2);
    expect(buttons[1]).not.toBeDisabled();
    expect(container.querySelector("tr.flash-up")).not.toBeNull();
  });
});
