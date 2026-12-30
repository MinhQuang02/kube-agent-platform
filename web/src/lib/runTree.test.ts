import type { Run, RunRef } from "@/api/types";
import { rootOf, runTreeRows } from "./runTree";

const root: RunRef = { namespace: "team-a", agent: "front", run: "f1" };
const planner: RunRef = { namespace: "team-a", agent: "planner", run: "p1" };

function run(ref: RunRef, second: number, parent?: RunRef): Run {
  const time = new Date(Date.UTC(2026, 11, 19, 10, 0, second)).toISOString();
  return {
    metadata: { name: ref.run, namespace: ref.namespace },
    agent: ref.agent,
    startedAt: time,
    lastStepAt: time,
    origin: parent && { parent, root, depth: 1 },
    summary: { steps: 1, modelCalls: 0, toolCalls: 0, agentCalls: 0, egressConnections: 0, denials: 0, inputTokens: 0, outputTokens: 0, costMicros: 0 },
  };
}

function names(runs: Run[]) {
  return runTreeRows(root, runs).map((r) => `${r.depth} ${r.ref.run}${r.run ? "" : " unreadable"}`);
}

describe("runTreeRows", () => {
  const writer = run({ namespace: "team-b", agent: "writer", run: "w1" }, 4, planner);
  const researcher = run({ namespace: "team-b", agent: "researcher", run: "r1" }, 3, planner);

  it("orders runs depth first and siblings by start time", () => {
    expect(names([writer, researcher, run(planner, 2, root), run(root, 1)])).toEqual(["0 f1", "1 p1", "2 r1", "2 w1"]);
  });

  it("keeps the place of runs that cannot be read", () => {
    expect(names([writer])).toEqual(["0 f1 unreadable", "1 p1 unreadable", "2 w1"]);
  });

  it("does not loop on inconsistent origins", () => {
    const a = { namespace: "x", agent: "a", run: "a1" };
    expect(names([run(a, 1, a), run(root, 2, a)])).toEqual(["0 f1"]);
  });
});

describe("rootOf", () => {
  it("is the run itself without an origin", () => {
    expect(rootOf(run(planner, 1))).toEqual(planner);
    expect(rootOf(run(planner, 1, root))).toEqual(root);
  });
});
