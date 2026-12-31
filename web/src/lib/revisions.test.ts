import type { AgentRevision } from "@/api/types";
import { gateRows, gateValue, revisionChanges } from "./revisions";

const revision = (n: number, spec: Partial<AgentRevision["spec"]>): AgentRevision => ({
  metadata: { name: `triage-${n}`, namespace: "team-a" },
  spec: { agent: "triage", revision: n, ...spec },
});
const template = (image: string, env: { name: string; value: string }[] = []) => ({
  spec: { containers: [{ name: "agent", image, env }] },
});

describe("revisionChanges", () => {
  it("lists changed, added and removed settings", () => {
    const from = revision(1, {
      template: template("triage:1", [{ name: "PROMPT", value: "short" }]),
      tools: [{ server: "tickets", allow: ["search"] }, { server: "crm" }],
      limits: { maxSteps: 50 },
    });
    const to = revision(2, {
      template: template("triage:2", [{ name: "PROMPT", value: "long" }, { name: "MODE", value: "fast" }]),
      tools: [{ server: "tickets", allow: ["search", "close"] }],
      limits: { maxSteps: 50, maxCost: "1" },
    });
    expect(revisionChanges(from, to)).toEqual([
      { path: "limits.maxCost", before: undefined, after: "1" },
      { path: "containers[agent].env[PROMPT].value", before: "short", after: "long" },
      { path: "containers[agent].env[MODE]", before: undefined, after: '{"name":"MODE","value":"fast"}' },
      { path: "containers[agent].image", before: "triage:1", after: "triage:2" },
      { path: "tools[tickets].allow", before: "search", after: "search, close" },
      { path: "tools[crm]", before: '{"server":"crm"}', after: undefined },
    ]);
  });

  it("reports a list that only changed its order", () => {
    const from = revision(1, { limits: { maxSteps: 1 }, tools: [{ server: "a" }, { server: "b" }] });
    const to = revision(2, { limits: { maxSteps: 2 }, tools: [{ server: "b" }, { server: "a" }] });
    expect(revisionChanges(from, to).slice(1)).toEqual([{ path: "tools", before: '[{"server":"a"},{"server":"b"}]', after: '[{"server":"b"},{"server":"a"}]' }]);
  });

  it("compares lists without identities as a whole", () => {
    const from = revision(1, { agents: [{ agent: "x", namespace: "a" }, { agent: "x", namespace: "b" }] });
    const to = revision(2, { agents: [{ agent: "x", namespace: "a" }] });
    expect(revisionChanges(from, to)).toHaveLength(1);
    expect(revisionChanges(from, from)).toEqual([]);
  });

  it("reports the first grants of a kind", () => {
    expect(revisionChanges(revision(1, {}), revision(2, { egress: { allowedHosts: ["a.example", "b.example"] } }))).toEqual([
      { path: "egress.allowedHosts", before: undefined, after: "a.example, b.example" },
    ]);
  });
});

it("formats the values of gates", () => {
  expect([gateValue("ErrorRate", "1.5"), gateValue("CostPerRun", "0.012"), gateValue("DurationPerRun", "12"), gateValue("Score", "0.9"), gateValue("Score", undefined)]).toEqual([
    "1.5%",
    "$0.012",
    "12s",
    "0.9",
    "-",
  ]);
});

it("shows gates without an outcome as pending", () => {
  const rows = gateRows([{ name: "a", measure: "ErrorRate" }, { name: "b", measure: "Score", score: "x" }], [{ name: "b", result: "Passed" }]);
  expect(rows.map((r) => r.status.result)).toEqual(["Pending", "Passed"]);
});
