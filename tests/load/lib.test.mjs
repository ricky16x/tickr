import test from "node:test";
import assert from "node:assert/strict";
import { offsetPrice, parseArgs, percentile, pool, summarize } from "./lib.mjs";

test("percentile uses nearest rank", () => {
  const v = Array.from({ length: 100 }, (_, i) => i + 1);
  assert.equal(percentile(v, 50), 50);
  assert.equal(percentile(v, 95), 95);
  assert.equal(percentile(v, 99), 99);
  assert.equal(percentile([], 50), null);
  assert.equal(percentile([7], 99), 7);
});

test("summarize reports count/mean/max", () => {
  const s = summarize([1, 2, 3, 4]);
  assert.equal(s.count, 4);
  assert.equal(s.mean, 2.5);
  assert.equal(s.max, 4);
  assert.deepEqual(summarize([]), { count: 0 });
});

test("parseArgs coerces numbers and rejects unknown flags", () => {
  const d = { base: "http://x", users: 5, verbose: false };
  assert.deepEqual(parseArgs(["--users", "9", "--verbose"], d), { base: "http://x", users: 9, verbose: true });
  assert.throws(() => parseArgs(["--nope", "1"], d), /unknown option/);
  assert.throws(() => parseArgs(["--users", "abc"], d), /needs a number/);
});

test("offsetPrice does exact fixed-point arithmetic (no float drift)", () => {
  assert.equal(offsetPrice("2945.00", 0), "2945.00");
  assert.equal(offsetPrice("2945.00", 3), "2945.15");
  assert.equal(offsetPrice("2945.1", -2), "2945.00");
  assert.equal(offsetPrice("0.10", 1), "0.15");
  assert.throws(() => offsetPrice("0.05", -2), /underflow/);
});

test("pool bounds concurrency and preserves order", async () => {
  let active = 0, peak = 0;
  const tasks = Array.from({ length: 20 }, (_, i) => async () => {
    active++; peak = Math.max(peak, active);
    await new Promise((r) => setTimeout(r, 2));
    active--; return i;
  });
  const out = await pool(tasks, 4);
  assert.deepEqual(out, Array.from({ length: 20 }, (_, i) => i));
  assert.ok(peak <= 4);
});
