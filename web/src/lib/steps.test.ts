import type { Step } from "@/api/types";
import { deniedBy, stepDetails, stepOutcome, stepTarget } from "./steps";

function step(s: Partial<Step>): Step {
  return {
    time: "2026-12-19T10:00:00Z",
    kind: "ModelCall",
    namespace: "team-a",
    agent: "triage",
    runID: "r1",
    decision: { allowed: true },
    durationMs: 0,
    ...s,
  };
}

describe("stepTarget", () => {
  it.each<[Partial<Step>, string]>([
    [{ kind: "ModelCall", provider: "openai", model: "gpt-5-mini" }, "openai/gpt-5-mini"],
    [{ kind: "ToolCall", server: "tickets", tool: "close" }, "tickets/close"],
    [{ kind: "AgentCall", peer: "team-b/researcher" }, "team-b/researcher"],
    [{ kind: "Egress", host: "api.github.com", port: 443 }, "api.github.com:443"],
    [{ kind: "NetworkConnect", host: "2001:db8::1", port: 443 }, "[2001:db8::1]:443"],
    [{ kind: "Egress", host: "example.com" }, "example.com"],
    [{ kind: "ProcessExec", process: { binary: "/bin/sh", arguments: "-c id", uid: 0 } }, "/bin/sh -c id"],
    [{ kind: "FileAccess", path: "/etc/shadow" }, "/etc/shadow"],
    [{ kind: "RunEnded" }, ""],
  ])("describes %o", (s, want) => {
    expect(stepTarget(step(s))).toBe(want);
  });
});

describe("stepOutcome", () => {
  it("distinguishes decisions, runtime events and run ends", () => {
    expect(stepOutcome(step({}))).toBe("allowed");
    expect(stepOutcome(step({ decision: { allowed: false } }))).toBe("denied");
    expect(stepOutcome(step({ kind: "FileAccess" }))).toBe("observed");
    expect(stepOutcome(step({ kind: "RunEnded" }))).toBe("ended");
  });
});

describe("deniedBy", () => {
  it("names the layer and rule", () => {
    expect(deniedBy(step({ decision: { allowed: false, source: "Policy", policy: "team-a/safety", rule: "no-bulk" } }))).toBe(
      "Policy team-a/safety/no-bulk",
    );
    expect(deniedBy(step({ decision: { allowed: false, source: "Limit", limit: "maxSteps" } }))).toBe("Limit maxSteps");
    expect(deniedBy(step({ decision: { allowed: false, source: "Capability" } }))).toBe("Capability");
  });
});

describe("stepDetails", () => {
  it("names the requested model of a call that a budget changed", () => {
    expect(stepDetails(step({ model: "gpt-5-mini", fallback: { requestedModel: "gpt-5", budget: "team" }, statusCode: 200 }))).toBe(
      "gpt-5 requested, replaced by budget team, HTTP 200",
    );
  });

  it("summarizes usage, status and denial reasons", () => {
    expect(
      stepDetails(
        step({
          usage: { inputTokens: 10, outputTokens: 5, costMicros: 1 },
          statusCode: 429,
          decision: { allowed: false, reason: "budget exhausted" },
        }),
      ),
    ).toBe("10/5 tokens, HTTP 429, budget exhausted");
    expect(
      stepDetails(step({ kind: "FileAccess", operation: "Write", process: { binary: "/bin/sh", container: "agent", uid: 1000 } })),
    ).toBe("write, by /bin/sh, container agent, uid 1000");
  });
});

describe("stepDetails of held tool calls", () => {
  const approval = { id: "ap1", state: "Pending" as const, waitMs: 30_000 };
  it("names the approval once", () => {
    expect(stepDetails(step({ approval, decision: { allowed: false, source: "Approval", reason: "approval ap1 is pending" } }))).toBe(
      "waited 30s, approval ap1 is pending",
    );
    expect(stepDetails(step({ approval: { ...approval, state: "Approved", reviewer: "alice" } }))).toMatch(/^approval ap1 approved by alice after 30s/);
  });
});

describe("stepDetails of agent calls", () => {
  it("names the method and the state of the task", () => {
    expect(stepDetails(step({ kind: "AgentCall", method: "SendMessage", taskState: "completed", statusCode: 200 }))).toBe(
      "SendMessage, task completed, HTTP 200",
    );
  });
});
