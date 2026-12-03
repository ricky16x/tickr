import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import RouteError from "./error";

beforeEach(() => window.sessionStorage.clear());

describe("RouteError boundary", () => {
  it("offers Try again for ordinary render errors", () => {
    const reset = vi.fn();
    render(<RouteError error={new Error("boom")} reset={reset} />);
    expect(screen.getByRole("alert")).toHaveTextContent("failed to render");
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(reset).toHaveBeenCalled();
  });
  it("treats a ChunkLoadError as a stale deployment and offers Reload", () => {
    const err = Object.assign(new Error("Loading chunk 789 failed"), { name: "ChunkLoadError" });
    window.sessionStorage.setItem("tickr.chunk-reload", "1"); // already reloaded once: no loop
    render(<RouteError error={err} reset={() => {}} />);
    expect(screen.getByRole("alert")).toHaveTextContent("out of date");
    expect(screen.getByRole("button", { name: "Reload" })).toBeInTheDocument();
  });
});
