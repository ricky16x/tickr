// Minimal Prometheus text-format parser (counters/gauges/histogram _sum/_count).
const LINE = /^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{([^}]*)\})?\s+([^\s]+)(?:\s+\d+)?$/;

export function parseProm(text) {
  const out = [];
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const m = LINE.exec(line);
    if (!m) continue;
    const v = Number(m[3]);
    if (Number.isNaN(v)) continue;
    out.push({ name: m[1], labels: m[2] ?? "", value: v });
  }
  return out;
}

/** Sum all series of `name` (any labels). Returns null when the metric is absent. */
export function sumMetric(samples, name) {
  let found = false;
  let total = 0;
  for (const s of samples) {
    if (s.name === name) {
      found = true;
      total += s.value;
    }
  }
  return found ? total : null;
}

const REQ = ["tickr_http_requests_total", "analytics_http_requests_total"];
const KAFKA = "tickr_kafka_messages_published_total";

/** Reduce one scrape to the handful of figures the observatory derives rates from. */
export function snapshot(samples, t) {
  let req = null;
  for (const n of REQ) req = req ?? sumMetric(samples, n);
  return {
    t,
    req,
    durSum: sumMetric(samples, "tickr_http_request_duration_seconds_sum"),
    durCount: sumMetric(samples, "tickr_http_request_duration_seconds_count"),
    kafka: sumMetric(samples, KAFKA),
    goroutines: sumMetric(samples, "go_goroutines"),
    rss: sumMetric(samples, "process_resident_memory_bytes"),
  };
}

/** Rates between two snapshots; null whenever an input is missing or a counter reset. */
export function rates(prev, cur) {
  if (!prev || !cur) return { rps: null, avgMs: null, kafkaPs: null };
  const dt = (cur.t - prev.t) / 1000;
  const delta = (a, b) => (a === null || b === null || b < a ? null : b - a);
  const dReq = delta(prev.req, cur.req);
  const dSum = delta(prev.durSum, cur.durSum);
  const dCnt = delta(prev.durCount, cur.durCount);
  const dK = delta(prev.kafka, cur.kafka);
  return {
    rps: dt > 0 && dReq !== null ? dReq / dt : null,
    avgMs: dSum !== null && dCnt ? (dSum / dCnt) * 1000 : null,
    kafkaPs: dt > 0 && dK !== null ? dK / dt : null,
  };
}
