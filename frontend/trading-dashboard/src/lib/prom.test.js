import { describe, expect, it } from "vitest";
import { parseProm, rates, snapshot, sumMetric } from "./prom";

const SAMPLE = `# HELP tickr_http_requests_total x
# TYPE tickr_http_requests_total counter
tickr_http_requests_total{method="GET",path="/a",service="gw",status="200"} 10
tickr_http_requests_total{method="GET",path="/b",service="gw",status="500"} 5
tickr_http_request_duration_seconds_sum{method="GET",path="/a",service="gw"} 1.5
tickr_http_request_duration_seconds_count{method="GET",path="/a",service="gw"} 15
go_goroutines 42
process_resident_memory_bytes 1.048576e+08
`;

describe("prometheus parsing", () => {
  it("parses labelled and bare samples, skipping comments", () => {
    const s = parseProm(SAMPLE);
    expect(s).toHaveLength(6);
    expect(sumMetric(s, "tickr_http_requests_total")).toBe(15);
    expect(sumMetric(s, "go_goroutines")).toBe(42);
    expect(sumMetric(s, "nope")).toBeNull();
  });
  it("derives rates only from real counter deltas", () => {
    const a = snapshot(parseProm(SAMPLE), 0);
    const b = { ...a, t: 2000, req: a.req + 20, durSum: a.durSum + 0.5, durCount: a.durCount + 5 };
    const r = rates(a, b);
    expect(r.rps).toBe(10);
    expect(r.avgMs).toBeCloseTo(100);
    expect(r.kafkaPs).toBeNull(); // metric absent => unavailable, never invented
  });
  it("returns null on counter reset or first sample", () => {
    const a = snapshot(parseProm(SAMPLE), 0);
    expect(rates(null, a).rps).toBeNull();
    expect(rates(a, { ...a, t: 1000, req: 1 }).rps).toBeNull();
  });
});
