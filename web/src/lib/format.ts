const MICROS_PER_DOLLAR = 1_000_000;

/** Formats millionths of a US dollar like the platform's CLI: $0.00631, $12.50. */
export function dollars(micros: number): string {
  const sign = micros < 0 ? "-" : "";
  const v = Math.abs(Math.trunc(micros));
  let s = `${Math.trunc(v / MICROS_PER_DOLLAR)}.${String(v % MICROS_PER_DOLLAR).padStart(6, "0")}`;
  while (s.endsWith("0") && s.length - s.indexOf(".") > 3) {
    s = s.slice(0, -1);
  }
  return `${sign}$${s}`;
}

const cents = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD" });
const fractions = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD", maximumFractionDigits: 4 });

/** Formats millionths of a US dollar for an overview, rounded to what matters: $1,204.57, $0.0063. */
export function roundDollars(micros: number): string {
  const amount = micros / MICROS_PER_DOLLAR;
  if (Math.abs(amount) >= 1) return cents.format(amount);
  return micros !== 0 && Math.abs(amount) < 0.0001 ? dollars(micros) : fractions.format(amount);
}

/** Returns a format for costs that are compared with each other: whole cents if the highest is at least a dollar. */
export function costFormat(highest: number): (micros: number) => string {
  if (highest < MICROS_PER_DOLLAR) return roundDollars;
  return (micros) => (micros > 0 && micros < 5000 ? "<$0.01" : cents.format(micros / MICROS_PER_DOLLAR));
}

const compactDollars = new Intl.NumberFormat("en-US", { notation: "compact", maximumFractionDigits: 1 });

/** Formats millionths of a US dollar on an axis, without cents from ten dollars on: $0.50, $20, $1.5K. */
export function axisDollars(micros: number): string {
  return micros === 0 ? "$0" : micros >= 10 * MICROS_PER_DOLLAR ? `$${compactDollars.format(micros / MICROS_PER_DOLLAR)}` : dollars(micros);
}

/** Parses a Money value, a decimal string of US dollars, into micros. */
export function moneyToMicros(money: string | undefined): number {
  if (!money) return 0;
  const [whole = "0", fraction = ""] = money.trim().split(".");
  const micros = Number(whole) * MICROS_PER_DOLLAR + Number(fraction.slice(0, 6).padEnd(6, "0"));
  return Number.isFinite(micros) ? micros : 0;
}

const compact = new Intl.NumberFormat("en-US", { notation: "compact", maximumFractionDigits: 1 });
const integer = new Intl.NumberFormat("en-US");

/** Formats a count, compactly from ten thousand on: 9,999, 12.3K, 4.5M. */
export function count(n: number): string {
  return Math.abs(n) >= 10_000 ? compact.format(n) : integer.format(n);
}

/** Formats the length of a list that may continue: 12, 200+. */
export function listCount(list: { metadata: { continue?: string }; items: unknown[] }): string {
  return `${count(list.items.length)}${list.metadata.continue ? "+" : ""}`;
}

/** Formats a duration like kubectl's ages: 45s, 5m, 3h12m, 4d. */
export function humanDuration(ms: number): string {
  const seconds = Math.max(0, Math.round(ms / 1000));
  if (seconds < 120) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 10) return `${minutes}m${seconds % 60 ? `${seconds % 60}s` : ""}`;
  if (minutes < 180) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  if (hours < 8) return `${hours}h${minutes % 60 ? `${minutes % 60}m` : ""}`;
  if (hours < 48) return `${hours}h`;
  const days = Math.floor(hours / 24);
  if (days < 8) return `${days}d${hours % 24 ? `${hours % 24}h` : ""}`;
  return `${days}d`;
}

/** Formats the time elapsed since a timestamp. */
export function age(timestamp: string | undefined, now: number = Date.now()): string {
  if (!timestamp) return "-";
  const t = Date.parse(timestamp);
  return Number.isNaN(t) ? "-" : humanDuration(now - t);
}

/** Formats the time left until a timestamp, or 0s once it passed. */
export function timeUntil(timestamp: string | undefined, now: number = Date.now()): string {
  if (!timestamp) return "-";
  const t = Date.parse(timestamp);
  return Number.isNaN(t) ? "-" : humanDuration(t - now);
}

/** Formats a short duration with fractions of a second: 830ms, 3.2s, 2m10s. */
export function shortDuration(ms: number): string {
  if (ms < 0) return "0s";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  return humanDuration(ms);
}

/** Formats an absolute time in the viewer's locale, with seconds. */
export function dateTime(timestamp: string | undefined): string {
  if (!timestamp) return "-";
  const d = new Date(timestamp);
  return Number.isNaN(d.getTime())
    ? "-"
    : d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "medium" });
}

/** Formats a fraction as a percentage with at most one decimal. */
export function percent(fraction: number): string {
  if (!Number.isFinite(fraction)) return "-";
  const p = fraction * 100;
  return `${p >= 10 || p === 0 ? Math.round(p) : p.toFixed(1)}%`;
}

/** Starts a message of the platform, which is a clause, like a sentence. */
export function sentence(message: string): string {
  return message.charAt(0).toUpperCase() + message.slice(1);
}
