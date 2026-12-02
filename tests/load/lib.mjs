// Pure helpers for loadtest.mjs (unit-tested in lib.test.mjs).

/** Nearest-rank percentile of a numeric array (ms). */
export function percentile(values, p) {
  if (!values.length) return null;
  const s = [...values].sort((a, b) => a - b);
  const rank = Math.ceil((p / 100) * s.length);
  return s[Math.min(s.length - 1, Math.max(0, rank - 1))];
}

export function summarize(values) {
  if (!values.length) return { count: 0 };
  const sum = values.reduce((a, b) => a + b, 0);
  return {
    count: values.length,
    min: Math.min(...values),
    mean: sum / values.length,
    p50: percentile(values, 50),
    p95: percentile(values, 95),
    p99: percentile(values, 99),
    max: Math.max(...values),
  };
}

export function parseArgs(argv, defaults) {
  const out = { ...defaults };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (!a.startsWith("--")) continue;
    const key = a.slice(2);
    if (!(key in defaults)) throw new Error(`unknown option --${key}`);
    const next = argv[i + 1];
    if (typeof defaults[key] === "boolean") out[key] = true;
    else {
      out[key] = typeof defaults[key] === "number" ? Number(next) : next;
      if (typeof defaults[key] === "number" && !Number.isFinite(out[key])) throw new Error(`--${key} needs a number`);
      i++;
    }
  }
  return out;
}

/** Price (decimal string, 2dp) offset by `ticks` * tickMinor from a decimal reference price, using BigInt minor units. */
export function offsetPrice(refDecimal, ticks, tickMinor = 5n) {
  const m = /^(\d+)(?:\.(\d{1,2}))?$/.exec(String(refDecimal));
  if (!m) throw new Error(`bad price ${refDecimal}`);
  const minor = BigInt(m[1]) * 100n + BigInt((m[2] ?? "").padEnd(2, "0") || "0") + BigInt(ticks) * tickMinor;
  if (minor <= 0n) throw new Error("price underflow");
  const s = minor.toString().padStart(3, "0");
  return `${s.slice(0, -2)}.${s.slice(-2)}`;
}

/** Run `tasks` (array of async fns) with bounded concurrency; resolves to the results in order. */
export async function pool(tasks, concurrency) {
  const results = new Array(tasks.length);
  let next = 0;
  async function worker() {
    while (true) {
      const i = next++;
      if (i >= tasks.length) return;
      results[i] = await tasks[i]();
    }
  }
  await Promise.all(Array.from({ length: Math.min(concurrency, tasks.length) }, worker));
  return results;
}
