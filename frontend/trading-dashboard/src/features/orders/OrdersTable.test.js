import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

vi.mock("@/lib/api", () => ({ api: { cancelOrder: vi.fn() } }));
import OrdersTable from "./OrdersTable";

const mk = (id, over = {}) => ({ order_id: id, symbol: "RELIANCE", side: "BUY", order_type: "LIMIT", quantity: 5, filled_quantity: 0, limit_price: "2945.00", status: "OPEN", created_at: "2026-12-02T10:00:00Z", ...over });

describe("OrdersTable", () => {
  it("gives every Cancel button a distinct accessible name (side, qty, symbol, price, id)", () => {
    render(<OrdersTable orders={[mk("aaaaaaaa-1"), mk("bbbbbbbb-2", { side: "SELL", quantity: 9, limit_price: "2950.00" })]} />);
    const names = screen.getAllByRole("button", { name: /^Cancel / }).map((b) => b.getAttribute("aria-label"));
    expect(new Set(names).size).toBe(2);
    expect(names[0]).toMatch(/Cancel BUY 5 RELIANCE at 2945.00, order aaaaaaaa/);
  });
  it("does not offer Cancel for terminal orders and highlights the new row", () => {
    const { container } = render(<OrdersTable highlightId="x1" orders={[mk("x1"), mk("x2", { status: "FILLED" })]} />);
    expect(screen.getAllByRole("button", { name: /^Cancel / })).toHaveLength(1);
    expect(container.querySelector("tr.flash-up")).not.toBeNull();
  });
});
