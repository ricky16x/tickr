import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { MarketClocks, Async, DataTable, Pnl, Seg, type TableColumn } from "./ui";

interface TestRow {
  id: string;
  sym: string;
  qty: number;
  pnl: string;
}

const rows: TestRow[] = [
  { id: "a", sym: "TCS", qty: 5, pnl: "-1.00" },
  { id: "b", sym: "INFY", qty: 20, pnl: "3.50" },
  { id: "c", sym: "RELIANCE", qty: 10, pnl: "0.00" },
];
const cols: TableColumn<TestRow>[] = [
  { key: "sym", label: "Symbol" },
  { key: "qty", label: "Qty", align: "r" },
  { key: "pnl", label: "P&L", align: "r", render: (r) => <Pnl value={r.pnl} /> },
];

describe("DataTable", () => {
  it("renders right-aligned numeric columns and sorts on header click", () => {
    render(<DataTable columns={cols} rows={rows} rowKey={(r) => r.id} />);
    const qtyHeader = screen.getByRole("button", { name: /qty/i });
    expect(qtyHeader).toHaveClass("r");
    fireEvent.click(qtyHeader);
    const body = () => screen.getAllByRole("row").slice(1).map((r) => within(r).getAllByRole("cell")[0].textContent);
    expect(body()).toEqual(["INFY", "RELIANCE", "TCS"]);
    fireEvent.click(qtyHeader);
    expect(body()).toEqual(["TCS", "RELIANCE", "INFY"]);
    expect(qtyHeader).toHaveAttribute("aria-sort", "ascending");
  });
  it("shows the empty state", () => {
    render(<DataTable columns={cols} rows={[]} rowKey={(r) => r.id} empty="Nothing here" />);
    expect(screen.getByText("Nothing here")).toBeInTheDocument();
  });
  it("colours P&L by sign using the decimal string", () => {
    render(<DataTable columns={cols} rows={rows} rowKey={(r) => r.id} />);
    expect(screen.getByText("-1.00")).toHaveClass("down");
    expect(screen.getByText("+3.50")).toHaveClass("up");
  });
});

describe("Seg", () => {
  it("exposes pressed state and calls onChange", () => {
    let v = "a";
    const { rerender } = render(<Seg label="x" options={["a", "b"]} value={v} onChange={(n) => (v = n)} />);
    expect(screen.getByRole("button", { name: "a" })).toHaveAttribute("aria-pressed", "true");
    fireEvent.click(screen.getByRole("button", { name: "b" }));
    expect(v).toBe("b");
    rerender(<Seg label="x" options={["a", "b"]} value={v} onChange={() => {}} />);
    expect(screen.getByRole("button", { name: "b" })).toHaveAttribute("aria-pressed", "true");
  });
});

describe("Async", () => {
  it("does not call isEmpty/children before data exists", () => {
    const isEmpty = (d: { items: number[] }) => d.items.length === 0;
    render(<Async state={{ data: null, error: null }} isEmpty={isEmpty}>{() => <div>content</div>}</Async>);
    expect(screen.getByRole("status")).toBeInTheDocument();
  });
  it("renders error with retry, empty text, then content", () => {
    const { rerender } = render(
      <Async state={{ data: null, error: new Error("boom"), reload: () => {} }}>{() => null}</Async>,
    );
    expect(screen.getByRole("alert")).toHaveTextContent("boom");
    rerender(
      <Async state={{ data: { items: [] as number[] }, error: null }} isEmpty={(d) => !d.items.length} empty="nothing">
        {() => <div>content</div>}
      </Async>,
    );
    expect(screen.getByText("nothing")).toBeInTheDocument();
    rerender(
      <Async state={{ data: { items: [1] }, error: null }} isEmpty={(d) => !d.items.length} empty="nothing">
        {() => <div>content</div>}
      </Async>,
    );
    expect(screen.getByText("content")).toBeInTheDocument();
  });

  it("MarketClocks shows the simulation time in both exchange timezones", () => {
    render(<MarketClocks logicalTime="2026-12-01T04:00:00Z" compact />);
    expect(screen.getByText("09:30:00")).toBeInTheDocument();
    expect(screen.getByText("IST")).toBeInTheDocument();
    expect(screen.getByText("EST")).toBeInTheDocument();
  });
});
