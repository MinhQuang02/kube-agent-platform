import type { Agent, AgentRevision, AgentSummary, Run, StepObject } from "@/api/types";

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

const revision = (n: number, image: string, status: AgentRevision["status"], more = {}): AgentRevision => ({
  metadata: { name: `triage-${n}`, namespace: "team-a", creationTimestamp: "2026-12-19T09:00:00Z" },
  spec: { agent: "triage", revision: n, template: { spec: { containers: [{ name: "agent", image }] } }, ...more },
  status,
});

/** The revisions of the agent in rollingOut, in the order in which the API lists them. */
export const revisions: AgentRevision[] = [
  revision(1, "triage:1.0", { phase: "Superseded", promotedAt: "2026-12-10T09:00:00Z" }),
  revision(2, "triage:1.1", { phase: "Stable", promotedAt: "2026-12-12T09:00:00Z" }),
  revision(
    3,
    "triage:1.2",
    {
      phase: "Candidate",
      analysis: {
        observedAt: "2026-12-19T10:00:00Z",
        step: 1,
        runs: 34,
        stepRuns: 34,
        stableRuns: 412,
        gates: [{ name: "errors", result: "Passed", value: "1.2", stableValue: "0.9", limit: "2.9" }],
      },
    },
    { tools: [{ server: "crm" }] },
  ),
  { ...revision(1, "billing:1.0", { phase: "Stable" }), metadata: { name: "billing-1", namespace: "team-a" }, spec: { agent: "billing", revision: 1 } },
];

export const rollingOut: Agent = {
  metadata: { ...agent.metadata, generation: 4 },
  spec: {
    ...agent.spec,
    rollout: {
      steps: [{ weight: 10, minRuns: 50 }, { weight: 50, minDuration: "30m0s" }],
      gates: [
        { name: "errors", measure: "ErrorRate", maxRegression: "2" },
        { name: "answers", measure: "Score", score: "groundedness", threshold: "0.8" },
      ],
      promotion: "Manual",
    },
  },
  status: {
    pods: 2,
    stableRevision: "triage-2",
    candidateRevision: "triage-3",
    rollout: {
      phase: "Progressing",
      revision: "triage-3",
      step: 1,
      weight: 10,
      startedAt: "2026-12-19T09:30:00Z",
      stepStartedAt: "2026-12-19T09:30:00Z",
      message: "34 of 50 runs of the step have ended",
    },
    conditions: [{ type: "RolledOut", status: "False", reason: "Progressing", observedGeneration: 4 }],
  },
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
