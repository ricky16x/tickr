// Fixed-point money helpers. Money is NEVER handled as a JS float:
// decimal strings from the backend are parsed to BigInt minor units (scale 2).

const SCALE = 2;
const DEC_RE = /^(-)?(\d+)(?:\.(\d+))?$/;

/** Parse a decimal string ("2945.00") into BigInt minor units. Returns null if invalid. */
export function parseDecimalToMinor(str: string | number | null | undefined, scale = SCALE): bigint | null {
  if (str === null || str === undefined) return null;
  const m = DEC_RE.exec(String(str).trim());
  if (!m) return null;
  const [, neg, whole, frac = ""] = m;
  if (frac.length > scale) return null; // refuse silent rounding of user input
  const minor = BigInt(whole + frac.padEnd(scale, "0"));
  return neg ? -minor : minor;
}

/** Group integer digits with commas. */
function group(intStr: string): string {
  return intStr.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
}

/** Format BigInt/number minor units as "1,234.50" (no float math). */
export function formatMinor(
  minor: bigint | number | string | null | undefined,
  scale = SCALE,
  { sign = false }: { sign?: boolean } = {},
): string {
  if (minor === null || minor === undefined || minor === "") return "—";
  let v: bigint;
  try {
    v = BigInt(minor);
  } catch {
    return "—";
  }
  const neg = v < 0n;
  const abs = neg ? -v : v;
  const s = abs.toString().padStart(scale + 1, "0");
  const whole = s.slice(0, s.length - scale);
  const frac = s.slice(s.length - scale);
  const body = `${group(whole)}.${frac}`;
  if (neg) return `-${body}`;
  return sign && abs > 0n ? `+${body}` : body;
}

/** Format a backend decimal string with thousands grouping, preserving exact digits. */
export function formatDecimal(str: string | number | null | undefined, { sign = false }: { sign?: boolean } = {}): string {
  if (str === null || str === undefined || str === "") return "—";
  const m = DEC_RE.exec(String(str).trim());
  if (!m) return String(str);
  const [, neg, whole, frac] = m;
  const body = frac !== undefined ? `${group(whole)}.${frac}` : group(whole);
  const isZero = /^0*(\.0*)?$/.test(`${whole}${frac ? "." + frac : ""}`);
  if (neg && !isZero) return `-${body}`;
  return sign && !isZero ? `+${body}` : body;
}

/** -1 | 0 | 1 for a decimal string or minor-unit value, used for P&L colouring. */
export function signOf(v: string | number | bigint | null | undefined): -1 | 0 | 1 {
  if (v === null || v === undefined || v === "") return 0;
  if (typeof v === "string" && v.includes(".")) {
    const minor = parseDecimalToMinor(v, v.split(".")[1].length);
    if (minor === null) return 0;
    return minor === 0n ? 0 : minor < 0n ? -1 : 1;
  }
  try {
    const b = BigInt(v);
    return b === 0n ? 0 : b < 0n ? -1 : 1;
  } catch {
    return 0;
  }
}

/** Order value in minor units = price(minor) * quantity, all BigInt. */
export function notionalMinor(priceDecimal: string | number, quantity: string | number | bigint): bigint | null {
  const p = parseDecimalToMinor(priceDecimal);
  if (p === null) return null;
  let q: bigint;
  try {
    q = BigInt(quantity);
  } catch {
    return null;
  }
  if (q < 0n) return null;
  return p * q;
}

/** Display-only conversion for chart libraries (never used for authoritative maths). */
export function minorToChartNumber(minor: bigint | number | string, scale = SCALE): number {
  return Number(minor) / 10 ** scale;
}

/** Percent change (display only) between two minor-unit values, as a number. */
export function pctChange(fromMinor: bigint | number | string, toMinor: bigint | number | string): number | null {
  const a = BigInt(fromMinor);
  if (a === 0n) return null;
  const bps = ((BigInt(toMinor) - a) * 10000n) / a;
  return Number(bps) / 100;
}

/** Backend percent strings carry a "%" suffix ("1.25%"); strip it so the value is numeric. */
export function normalizePct(v: string | number | null | undefined): string | undefined {
  if (v === null || v === undefined) return undefined;
  const s = String(v).trim().replace(/%$/, "");
  return s === "" ? undefined : s;
}

export const CURRENCY_SYMBOL: Record<string, string> = { INR: "₹", USD: "$" };

/** Safe BigInt conversion for sort callbacks when minor-unit fields are missing/null. */
export function toBigInt(v: string | number | bigint | null | undefined): bigint {
  if (v === null || v === undefined || v === "") return 0n;
  try {
    return BigInt(v);
  } catch {
    return 0n;
  }
}

/** Integer minor units -> plain decimal string ("294500" -> "2945.00"), exact, no float. */
export function minorToDecimal(minor: bigint | number | string | null | undefined, scale = SCALE): string {
  const f = formatMinor(minor, scale);
  return f === "—" ? f : f.replace(/,/g, "");
}
