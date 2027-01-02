// Types of the resources the console reads, as the Kubernetes API serves them.

export interface ObjectMeta {
  name: string;
  namespace?: string;
  uid?: string;
  creationTimestamp?: string;
  generation?: number;
  labels?: Record<string, string>;
  annotations?: Record<string, string>;
}

export interface ListMeta {
  continue?: string;
  resourceVersion?: string;
}

export interface List<T> {
  apiVersion?: string;
  kind?: string;
  metadata: ListMeta;
  items: T[];
}

export interface Condition {
  type: string;
  status: "True" | "False" | "Unknown";
  reason?: string;
  message?: string;
  lastTransitionTime?: string;
  observedGeneration?: number;
}

export interface LabelSelector {
  matchLabels?: Record<string, string>;
  matchExpressions?: { key: string; operator: string; values?: string[] }[];
}

// kap.dev/v1beta1

export type AgentMode = "Service" | "Task" | "Scheduled";

export interface ServiceLevelObjective {
  name: string;
  indicator: string;
  target: string;
  windowDays?: number;
  threshold?: string;
  operation?: string;
}

export interface Agent {
  metadata: ObjectMeta;
  spec: {
    mode?: AgentMode;
    owner?: string;
    description?: string;
    workload: { template?: unknown; selector?: LabelSelector };
    replicas?: number;
    schedule?: { cron: string; timeZone?: string; concurrencyPolicy?: string };
    runtime?: { runtimeClassName?: string; warmPool?: { size: number } };
    models?: { provider: string; allow?: string[] }[];
    tools?: { server: string; allow?: string[] }[];
    agents?: { agent: string; namespace?: string }[];
    users?: { identityProvider: string; audiences: string[]; required?: boolean };
    a2a?: { url: string; callers?: { namespace?: string; agent?: string }[]; agentsOnly?: boolean };
    egress?: { allowedHosts?: string[] };
    limits?: {
      maxSteps?: number;
      maxToolCalls?: number;
      maxTokens?: number;
      maxCost?: string;
      maxDuration?: string;
      maxDelegationDepth?: number;
      loopDetection?: { maxIdenticalToolCalls: number };
    };
    concurrency?: { maxRunsPerPod: number; maxWait?: string };
    observability?: { payloadCapture?: string };
    suspend?: boolean;
    quarantine?: { reason?: string };
    slos?: ServiceLevelObjective[];
    rollout?: RolloutSpec;
  };
  status?: {
    conditions?: Condition[];
    serviceAccountName?: string;
    workload?: { kind: string; name: string };
    pods: number;
    stableRevision?: string;
    candidateRevision?: string;
    rollout?: RolloutStatus;
    warmPool?: { name: string; size: number; ready: number; revision?: string };
  };
}

export type RolloutMeasure =
  | "ErrorRate"
  | "ToolErrorRate"
  | "DenialRate"
  | "CostPerRun"
  | "TokensPerRun"
  | "StepsPerRun"
  | "DurationPerRun"
  | "Score";

export interface RolloutGate {
  name: string;
  measure: RolloutMeasure;
  score?: string;
  threshold?: string;
  maxRegression?: string;
  minRuns?: number;
}

export interface RolloutSpec {
  steps?: { weight: number; minDuration?: string; minRuns?: number }[];
  gates?: RolloutGate[];
  promotion?: "Automatic" | "Manual";
}

export type RolloutPhase = "Progressing" | "AwaitingPromotion" | "Replacing" | "Complete" | "Rejected";

export interface RolloutStatus {
  phase: RolloutPhase;
  /** The revision with the settings of the agent's spec. */
  revision?: string;
  step?: number;
  weight?: number;
  startedAt?: string;
  stepStartedAt?: string;
  replacedRevision?: string;
  message?: string;
}

export interface GateStatus {
  name: string;
  result: "Pending" | "Passed" | "Failed";
  value?: string;
  stableValue?: string;
  limit?: string;
  message?: string;
}

/** A snapshot of the settings of an agent, which a rollout replaces as a whole. */
export interface AgentRevision {
  metadata: ObjectMeta;
  spec: {
    agent: string;
    revision: number;
    template?: { metadata?: unknown; spec?: { containers?: { name: string; image?: string; env?: unknown[] }[] } };
    runtime?: unknown;
    models?: unknown[];
    tools?: unknown[];
    agents?: unknown[];
    egress?: unknown;
    limits?: unknown;
    concurrency?: unknown;
  };
  status?: {
    phase?: "Candidate" | "Stable" | "Superseded" | "Rejected";
    promotedAt?: string;
    rejectedAt?: string;
    message?: string;
    analysis?: { observedAt: string; step: number; runs: number; stepRuns: number; stableRuns: number; gates?: GateStatus[] };
  };
}

export interface Reviewer {
  kind: "User" | "Group";
  name: string;
}

export interface PolicyRule {
  name: string;
  action: "Deny" | "Audit" | "RequireApproval";
  match?: { operations?: string[]; models?: string[]; tools?: string[]; agents?: string[]; hosts?: string[] };
  when?: string;
  message?: string;
  approval?: { timeout?: string; reviewers?: Reviewer[] };
}

export interface AgentPolicy {
  metadata: ObjectMeta;
  spec: { agentSelector?: LabelSelector; mode?: "Enforce" | "DryRun"; rules: PolicyRule[] };
  status?: { conditions?: Condition[]; matchedAgents: number };
}

/** The apiVersion of the policies that the console reads and simulates. */
export const POLICY_API_VERSION = "kap.dev/v1beta1";

export interface AgentBudget {
  metadata: ObjectMeta;
  spec: {
    agentSelector?: LabelSelector;
    scope?: "Shared" | "PerAgent";
    period: "Daily" | "Weekly" | "Monthly";
    limit: { cost?: string; tokens?: number };
    alertThresholds?: number[];
    onExhausted?: string;
    modelFallback?: { atPercent?: number; models: { provider: string; replace?: string[]; with: string }[] };
  };
  status?: {
    conditions?: Condition[];
    periodStart?: string;
    usage?: { cost?: string; tokens?: number };
    matchedAgents: number;
  };
}

// records.kap.dev/v1beta1

export interface SimulationCounts {
  evaluated: number;
  denied: number;
  held: number;
  allowed: number;
  undetermined: number;
}

export type SimulatedOutcome = "Denied" | "Held" | "Allowed" | "Undetermined";

export interface SimulatedRequest {
  outcome: SimulatedOutcome;
  rule?: string;
  step: string;
  time: string;
  agent: string;
  runID?: string;
  kind: StepKind;
  target: string;
}

export interface PolicySimulationStatus extends SimulationCounts {
  from: string;
  to: string;
  truncated?: boolean;
  rules: { name: string; action: PolicyRule["action"]; matched: number; failed: number; undetermined: number }[];
  agents: ({ name: string } & SimulationCounts)[];
  examples: SimulatedRequest[];
}

export interface Activity {
  runsEnded: number;
  steps: number;
  modelCalls: number;
  toolCalls: number;
  agentCalls?: number;
  egressConnections: number;
  denials: number;
  inputTokens: number;
  outputTokens: number;
  costMicros: number;
}

export type AgentState = "Active" | "Suspended" | "Quarantined";

export interface AgentSummary {
  metadata: ObjectMeta;
  owner?: string;
  description?: string;
  mode: AgentMode;
  workload: "Managed" | "Attached";
  state: AgentState;
  ready: boolean;
  /** The phase of the rollout of the latest revision, if the agent has revisions. */
  rollout?: RolloutPhase;
  pods: number;
  models?: string[];
  tools?: string[];
  agents?: string[];
  hosts?: string[];
  slos?: string[];
  lastActivityTime?: string;
  last24Hours?: Activity;
  last7Days?: Activity;
  last30Days?: Activity;
}

/** The activity of a namespace, or of one of its agents, in an hour or a day. */
export interface ActivityInterval {
  metadata: ObjectMeta;
  agent?: string;
  start: string;
  end: string;
  activity: Activity;
}

export type StepKind =
  | "ModelCall"
  | "ToolCall"
  | "AgentCall"
  | "Egress"
  | "RunEnded"
  | "ProcessExec"
  | "NetworkConnect"
  | "FileAccess";

export const RUNTIME_KINDS: readonly StepKind[] = ["ProcessExec", "NetworkConnect", "FileAccess"];

export interface RuleMatch {
  Policy: string;
  Rule: string;
  Action: string;
  DryRun?: boolean;
  Error?: string;
}

export interface Decision {
  allowed: boolean;
  source?: "Capability" | "Policy" | "Limit" | "AgentState" | "Budget" | "Approval" | "User";
  reason?: string;
  policy?: string;
  rule?: string;
  limit?: string;
  budget?: string;
  matches?: RuleMatch[];
}

export interface Step {
  id?: string;
  time: string;
  kind: StepKind;
  namespace: string;
  agent: string;
  mode?: AgentMode;
  pod?: string;
  runID: string;
  provider?: string;
  model?: string;
  endpoint?: string;
  stream?: boolean;
  usage?: {
    inputTokens: number;
    cachedInputTokens?: number;
    cacheWriteTokens?: number;
    outputTokens: number;
    costMicros: number;
  };
  fallback?: { requestedModel: string; budget: string };
  server?: string;
  tool?: string;
  toolResultError?: boolean;
  approval?: StepApproval;
  /** The called agent, as namespace/name, and the run the call started. */
  peer?: string;
  peerRun?: string;
  method?: string;
  taskID?: string;
  contextID?: string;
  taskState?: string;
  host?: string;
  port?: number;
  process?: {
    container?: string;
    binary: string;
    arguments?: string;
    pid?: number;
    uid: number;
    cwd?: string;
    parent?: string;
  };
  path?: string;
  operation?: string;
  decision: Decision;
  statusCode?: number;
  durationMs: number;
  error?: string;
  request?: unknown;
  response?: unknown;
}

/** The approval of a tool call that a RequireApproval rule held. */
export interface StepApproval {
  id: string;
  state: ApprovalState;
  reviewer?: string;
  reason?: string;
  waitMs: number;
}

export type ApprovalState = "Pending" | "Approved" | "Denied" | "Expired" | "Canceled";

export interface Approval {
  apiVersion?: string;
  kind?: string;
  metadata: ObjectMeta;
  spec: {
    agent: string;
    run?: string;
    user?: RunUser;
    pod?: string;
    toolServer: string;
    tool: string;
    arguments?: unknown;
    argumentsOmitted?: boolean;
    rules: { policy: string; rule: string; message?: string; reviewers?: Reviewer[] }[];
    timeout: string;
  };
  status: {
    state: ApprovalState;
    expiresAt: string;
    reviewer?: string;
    reason?: string;
    decidedAt?: string;
    usedAt?: string;
  };
}

export type AnomalyType = "NewAccess" | "RunOutlier";

/** Behavior of an agent that deviates from its own recent history. */
export interface Anomaly {
  metadata: ObjectMeta;
  agent: string;
  run?: string;
  type: AnomalyType;
  message: string;
  access?: { kind: "Model" | "Tool" | "Agent" | "Host" | "Program" | "File"; target: string };
  metric?: { name: string; value: number; threshold: number; percentile95: number; runs: number };
}

export interface RunSummary {
  steps: number;
  modelCalls: number;
  toolCalls: number;
  agentCalls?: number;
  egressConnections: number;
  denials: number;
  inputTokens: number;
  outputTokens: number;
  costMicros: number;
  runtimeEvents?: number;
}

export interface RunRef {
  namespace: string;
  agent: string;
  run: string;
}

/** The chain of calls between agents that started a run. */
export interface RunOrigin {
  parent: RunRef;
  root: RunRef;
  depth: number;
}

/** The user that a run acted for, as the identity provider described it. */
export interface RunUser {
  issuer: string;
  subject: string;
  name?: string;
}

export interface Run {
  metadata: ObjectMeta;
  agent: string;
  mode?: AgentMode;
  startedAt: string;
  lastStepAt: string;
  endedAt?: string;
  origin?: RunOrigin;
  user?: RunUser;
  /** The revision of the agent that executed the run, if the agent has revisions. */
  revision?: string;
  scores?: RunScore[];
  summary: RunSummary;
  steps?: Step[];
}

/** How well a run went in one respect, from 0 to 1. */
export interface RunScore {
  name: string;
  value: number;
  comment?: string;
  scorer?: string;
}

export interface StepObject {
  metadata: ObjectMeta;
  step: Step;
}

export interface Grant {
  grant: string;
  endpoint?: string;
  allowed: number;
  lastAllowed?: string;
}

export interface ObservedAccess {
  kind: "Model" | "Tool" | "Agent" | "Host" | "Secret";
  target: string;
  grant?: string;
  allowed: number;
  denied: number;
  lastAllowed?: string;
  lastDenied?: string;
}

export interface Finding {
  type: "UnusedGrant" | "DeniedAccess" | "BroadGrant";
  kind: string;
  target: string;
  message: string;
}

export interface AgentAccess {
  metadata: ObjectMeta;
  observedSince?: string;
  models?: Grant[];
  tools?: Grant[];
  agents?: Grant[];
  hosts?: Grant[];
  credentials?: { secret: string; key: string; via: string }[];
  serviceAccounts?: string[];
  secrets?: { namespace: string; name: string; verbs: string[]; via: string }[];
  permissions?: {
    namespace?: string;
    apiGroups?: string[];
    resources?: string[];
    resourceNames?: string[];
    nonResourceURLs?: string[];
    verbs: string[];
    via: string;
  }[];
  observed?: ObservedAccess[];
  findings?: Finding[];
}

export interface AuditReport {
  namespace: string;
  agent: string;
  firstSeq: number;
  lastSeq: number;
  records: number;
  prunedData: number;
  checkpoints: number;
  attestedSeq: number;
  lastCheckpoint?: string;
  problems?: string[];
}

// core/v1

export interface Pod {
  metadata: ObjectMeta;
  spec: { nodeName?: string; containers: { name: string; image?: string }[] };
  status: {
    phase?: string;
    podIP?: string;
    startTime?: string;
    containerStatuses?: { name: string; ready: boolean; restartCount: number; state?: Record<string, unknown> }[];
  };
}

export interface KubeEvent {
  metadata: ObjectMeta;
  involvedObject: { kind?: string; name?: string; namespace?: string };
  reason?: string;
  message?: string;
  type?: string;
  count?: number;
  lastTimestamp?: string;
  eventTime?: string;
}

export interface Namespace {
  metadata: ObjectMeta;
}

// Console backend

export interface ConsoleConfig {
  auth: "token" | "header";
  version: string;
}

export interface User {
  username: string;
  groups?: string[];
}
