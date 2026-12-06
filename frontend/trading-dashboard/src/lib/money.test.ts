import { describe, expect, it } from "vitest";
import { formatDecimal, formatMinor, minorToDecimal, notionalMinor, parseDecimalToMinor, pctChange, signOf } from "./money";

describe("fixed-point money", () => {
  it("parses decimal strings exactly (no float drift)", () => {
    expect(parseDecimalToMinor("2945.00")).toBe(294500n);
    expect(parseDecimalToMinor("0.10")).toBe(10n);
    expect(parseDecimalToMinor("-12.5")).toBe(-1250n);
    expect(parseDecimalToMinor("100000")).toBe(10000000n);
  });
  it("rejects malformed or over-precise input instead of rounding", () => {
    expect(parseDecimalToMinor("1.234")).toBeNull();
    expect(parseDecimalToMinor("abc")).toBeNull();
    expect(parseDecimalToMinor("")).toBeNull();
    expect(parseDecimalToMinor("1e3")).toBeNull();
  });
  it("formats minor units with grouping", () => {
    expect(formatMinor(294500n)).toBe("2,945.00");
    expect(formatMinor(-5n)).toBe("-0.05");
    expect(formatMinor(10000000000n, 2, { sign: true })).toBe("+100,000,000.00");
    expect(minorToDecimal(294500)).toBe("2945.00");
  });
  it("keeps backend digits when formatting decimal strings", () => {
    expect(formatDecimal("1234567.80")).toBe("1,234,567.80");
    expect(formatDecimal("-0.00")).toBe("0.00");
    expect(formatDecimal("12.50", { sign: true })).toBe("+12.50");
    expect(formatDecimal(undefined)).toBe("—");
  });
  it("0.1 + 0.2 style sums stay exact via BigInt", () => {
    const sum = (parseDecimalToMinor("0.10") ?? 0n) + (parseDecimalToMinor("0.20") ?? 0n);
    expect(formatMinor(sum)).toBe("0.30");
  });
  it("computes notional as price × quantity in BigInt", () => {
    expect(notionalMinor("2945.00", 15)).toBe(4417500n);
    expect(notionalMinor("bad", 1)).toBeNull();
    expect(notionalMinor("1.00", -1)).toBeNull();
  });
  it("signs P&L strings correctly", () => {
    expect(signOf("12.00")).toBe(1);
    expect(signOf("-0.01")).toBe(-1);
    expect(signOf("0.00")).toBe(0);
    expect(signOf(-4)).toBe(-1);
  });
  it("derives percent change from integers", () => {
    expect(pctChange(10000n, 10500n)).toBe(5);
    expect(pctChange(0n, 5n)).toBeNull();
  });
});
