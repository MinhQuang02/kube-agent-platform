import type { Activity, ActivityInterval } from "@/api/types";
import { assignSlots, axisTicks, bucketActivity, intervalStarts, topNamespaces, totalActivity } from "./activity";

const activity = (more: Partial<Activity>): Activity => ({
  runsEnded: 0,
  steps: 0,
  modelCalls: 0,
  toolCalls: 0,
  egressConnections: 0,
  denials: 0,
  inputTokens: 0,
  outputTokens: 0,
  costMicros: 0,
  ...more,
});

const interval = (namespace: string, start: number, more: Partial<Activity>): ActivityInterval => ({
  metadata: { name: `${start}`, namespace },
  start: new Date(start).toISOString(),
  end: new Date(start + 3_600_000).toISOString(),
  activity: activity(more),
});

describe("intervalStarts", () => {
  it("returns whole hours, the current one last", () => {
    const starts = intervalStarts("24h", new Date("2026-12-19T10:42:07Z"));
    expect(starts).toHaveLength(24);
    expect(new Date(starts[23]!).toISOString()).toBe("2026-12-19T10:00:00.000Z");
    expect(new Date(starts[0]!).toISOString()).toBe("2026-12-18T11:00:00.000Z");
  });

  it("returns local days, also across the end of a month", () => {
    const starts = intervalStarts("30d", new Date(2027, 0, 2, 9, 30));
    expect(starts).toHaveLength(30);
    expect(starts[29]).toBe(new Date(2027, 0, 2).getTime());
    expect(starts[0]).toBe(new Date(2026, 11, 4).getTime());
  });
});

describe("bucketActivity", () => {
  const starts = intervalStarts("24h", new Date("2026-12-19T10:42:07Z"));
  const buckets = bucketActivity(starts, [
    interval("team-a", starts[20]!, { runsEnded: 2, costMicros: 300 }),
    interval("team-b", starts[20]!, { runsEnded: 1, costMicros: 900 }),
    interval("team-a", starts[23]!, { denials: 4, costMicros: 100 }),
    interval("team-c", starts[23]!, { steps: 3 }),
    interval("team-a", starts[0]! - 3_600_000, { costMicros: 5_000 }),
  ]);

  it("fills intervals without activity and sums namespaces", () => {
    expect(buckets).toHaveLength(24);
    expect(buckets[0]!.total.costMicros).toBe(0);
    expect(buckets[20]!.total).toMatchObject({ runsEnded: 3, costMicros: 1200 });
    expect(buckets[20]!.namespaces["team-b"]!.runsEnded).toBe(1);
  });

  it("totals only the intervals of the period", () => {
    expect(totalActivity(buckets)).toMatchObject({ runsEnded: 3, denials: 4, steps: 3, costMicros: 1300 });
  });

  it("ranks namespaces by cost", () => {
    expect(topNamespaces(buckets, 4)).toEqual(["team-b", "team-a"]);
    expect(topNamespaces(buckets, 1)).toEqual(["team-b"]);
  });
});

describe("assignSlots", () => {
  it("keeps the slots of names that remain", () => {
    const first = assignSlots([], ["a", "b", "c"]);
    expect(first).toEqual(["a", "b", "c"]);
    expect(assignSlots(first, ["c", "a"])).toBe(first);
    expect(assignSlots(first, ["d", "c", "a"])).toEqual(["a", "d", "c"]);
  });
});

describe("axisTicks", () => {
  it.each([
    [0, [0, 1]],
    [1, [0, 1]],
    [3, [0, 1, 2, 3]],
    [7, [0, 5, 10]],
    [100, [0, 50, 100]],
    [1_234_567, [0, 500_000, 1_000_000, 1_500_000]],
  ])("divides %d into round steps", (max, ticks) => {
    expect(axisTicks(max)).toEqual(ticks);
  });
});
