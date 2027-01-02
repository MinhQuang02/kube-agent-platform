import type { Activity, ActivityInterval } from "@/api/types";

export type Period = "24h" | "7d" | "30d";

export const periods: Record<Period, { label: string; interval: "Hour" | "Day"; intervals: number }> = {
  "24h": { label: "24 hours", interval: "Hour", intervals: 24 },
  "7d": { label: "7 days", interval: "Day", intervals: 7 },
  "30d": { label: "30 days", interval: "Day", intervals: 30 },
};

const HOUR = 3_600_000;

/** Returns the starts of the hours or local days of a period, the current one last. */
export function intervalStarts(period: Period, now: Date = new Date()): number[] {
  const { interval, intervals } = periods[period];
  return Array.from({ length: intervals }, (_, i) => {
    const back = intervals - 1 - i;
    return interval === "Hour"
      ? Math.floor(now.getTime() / HOUR) * HOUR - back * HOUR
      : new Date(now.getFullYear(), now.getMonth(), now.getDate() - back).getTime();
  });
}

/** The time zone in which the browser shows times, as the records API expects it. */
export function localTimeZone(): string {
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  return zone && zone !== "Etc/Unknown" ? zone : "UTC";
}

const zero: Activity = {
  runsEnded: 0,
  steps: 0,
  modelCalls: 0,
  toolCalls: 0,
  agentCalls: 0,
  egressConnections: 0,
  denials: 0,
  inputTokens: 0,
  outputTokens: 0,
  costMicros: 0,
};

export function addActivity(a: Activity, b: Activity): Activity {
  return {
    runsEnded: a.runsEnded + b.runsEnded,
    steps: a.steps + b.steps,
    modelCalls: a.modelCalls + b.modelCalls,
    toolCalls: a.toolCalls + b.toolCalls,
    agentCalls: (a.agentCalls ?? 0) + (b.agentCalls ?? 0),
    egressConnections: a.egressConnections + b.egressConnections,
    denials: a.denials + b.denials,
    inputTokens: a.inputTokens + b.inputTokens,
    outputTokens: a.outputTokens + b.outputTokens,
    costMicros: a.costMicros + b.costMicros,
  };
}

/** The activity in an hour or a day, in all namespaces and in each. */
export interface ActivityBucket {
  start: number;
  total: Activity;
  namespaces: Record<string, Activity>;
}

/** Assigns activity to the intervals of a period. Intervals without activity are zero. */
export function bucketActivity(starts: number[], items: ActivityInterval[]): ActivityBucket[] {
  const buckets = new Map<number, ActivityBucket>(starts.map((start) => [start, { start, total: zero, namespaces: {} }]));
  for (const item of items) {
    const start = Date.parse(item.start);
    const namespace = item.metadata.namespace ?? "";
    const b = buckets.get(start);
    if (!b) continue;
    b.total = addActivity(b.total, item.activity);
    b.namespaces[namespace] = addActivity(b.namespaces[namespace] ?? zero, item.activity);
  }
  return [...buckets.values()];
}

export function totalActivity(buckets: ActivityBucket[]): Activity {
  return buckets.reduce((sum, b) => addActivity(sum, b.total), zero);
}

/** Returns the namespaces with the highest cost, the highest first, without those that cost nothing. */
export function topNamespaces(buckets: ActivityBucket[], n: number): string[] {
  const costs = new Map<string, number>();
  for (const b of buckets) {
    for (const [namespace, a] of Object.entries(b.namespaces)) {
      costs.set(namespace, (costs.get(namespace) ?? 0) + a.costMicros);
    }
  }
  return [...costs]
    .filter(([, cost]) => cost > 0)
    .sort(([a, x], [b, y]) => y - x || a.localeCompare(b))
    .slice(0, n)
    .map(([namespace]) => namespace);
}

/**
 * Assigns each name a slot, such as a color. Names keep the slot they had, so that another
 * period does not give a namespace another color. Returns the previous slots if nothing changes.
 */
export function assignSlots(previous: readonly string[], names: string[]): readonly string[] {
  if (names.every((n) => previous.includes(n))) return previous;
  const slots = previous.map((n) => (names.includes(n) ? n : ""));
  for (const name of names) {
    if (slots.includes(name)) continue;
    const free = slots.indexOf("");
    if (free < 0) slots.push(name);
    else slots[free] = name;
  }
  return slots;
}

/** Returns round values from zero to at least max, for the axis of integers. */
export function axisTicks(max: number): number[] {
  if (max <= 0) return [0, 1];
  const raw = max / 3;
  const magnitude = 10 ** Math.floor(Math.log10(raw));
  const step = Math.max(1, [1, 2, 2.5, 5, 10].map((m) => m * magnitude).find((s) => s >= raw && Number.isInteger(s)) ?? 1);
  return Array.from({ length: Math.ceil(max / step) + 1 }, (_, i) => i * step);
}
