import type { Agent, AgentSummary, Run, StepObject } from "@/api/types";

export const summary: AgentSummary = {
  metadata: { name: "triage", namespace: "team-a" },
  owner: "support-team",
  description: "Triages support tickets",
  mode: "Service",
  workload: "Managed",
  state: "Active",
  ready: true,
  pods: 2,
  models: ["openai/gpt-5-mini"],
  tools: ["tickets/*"],
  hosts: ["api.github.com"],
  lastActivityTime: "2026-12-19T10:00:00Z",
  last24Hours: {
    runsEnded: 12,
    steps: 140,
    modelCalls: 80,
    toolCalls: 50,
    egressConnections: 10,
    denials: 3,
    inputTokens: 10_000,
    outputTokens: 2_000,
    costMicros: 1_250_000,
  },
};

export const agent: Agent = {
  metadata: { name: "triage", namespace: "team-a", annotations: {} },
  spec: { mode: "Service", workload: {}, limits: { maxSteps: 50 } },
  status: { pods: 2, conditions: [{ type: "Ready", status: "True", reason: "WorkloadReady" }] },
};

export const step: StepObject = {
  metadata: { name: "s1", namespace: "team-a" },
  step: {
    id: "s1",
    time: "2026-12-19T10:00:01Z",
    kind: "ToolCall",
    namespace: "team-a",
    agent: "triage",
    runID: "run-1",
    server: "tickets",
    tool: "close_all",
    decision: { allowed: false, source: "Policy", policy: "team-a/safety", rule: "no-bulk-close", reason: "bulk close" },
    durationMs: 2,
  },
};

export const run: Run = {
  metadata: { name: "run-1", namespace: "team-a" },
  agent: "triage",
  mode: "Service",
  startedAt: "2026-12-19T10:00:00Z",
  lastStepAt: "2026-12-19T10:00:05Z",
  summary: { steps: 3, modelCalls: 1, toolCalls: 1, egressConnections: 0, denials: 1, inputTokens: 100, outputTokens: 20, costMicros: 6310 },
  steps: [
    {
      id: "s0",
      time: "2026-12-19T10:00:00Z",
      kind: "ModelCall",
      namespace: "team-a",
      agent: "triage",
      runID: "run-1",
      provider: "openai",
      model: "gpt-5-mini",
      usage: { inputTokens: 100, outputTokens: 20, costMicros: 6310 },
      decision: { allowed: true },
      durationMs: 900,
    },
    step.step,
  ],
};
