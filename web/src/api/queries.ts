import { keepPreviousData, useInfiniteQuery, useMutation, useQuery, useQueryClient, type InfiniteData, type QueryKey } from "@tanstack/react-query";
import { bucketActivity, intervalStarts, localTimeZone, periods, type Period } from "@/lib/activity";
import { refOf, rootOf } from "@/lib/runTree";
import { ApiError, KAP, RECORDS, kubeGet, kubeList, kubeMergePatch, kubePost, kubePut, request, scoped } from "./client";
import type {
  ActivityInterval,
  Agent,
  AgentAccess,
  AgentBudget,
  AgentPolicy,
  AgentRevision,
  AgentSummary,
  Anomaly,
  AnomalyType,
  Approval,
  ApprovalState,
  AuditReport,
  ConsoleConfig,
  KubeEvent,
  List,
  Namespace,
  Pod,
  PolicySimulationStatus,
  Run,
  StepObject,
  User,
} from "./types";

/** How often lists and details are refreshed. Records cannot be watched. */
export const POLL_INTERVAL = 15_000;

const live = { refetchInterval: POLL_INTERVAL, placeholderData: keepPreviousData } as const;

const PAGE_SIZE = 200;

/** Reads a list of records in pages, the most recent first, as one list that grows. */
function useRecordList<T>(
  queryKey: QueryKey,
  path: string,
  { limit = PAGE_SIZE, ...query }: Record<string, string | number | undefined>,
  enabled = true,
) {
  return useInfiniteQuery({
    queryKey,
    enabled,
    queryFn: ({ pageParam }) => kubeGet<List<T>>(path, { ...query, limit, continue: pageParam }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.metadata.continue || undefined,
    select: ({ pages }: InfiniteData<List<T>>): List<T> => ({
      metadata: pages[pages.length - 1]!.metadata,
      items: pages.flatMap((p) => p.items),
    }),
    // Every page is read again, so longer lists are refreshed less often.
    refetchInterval: (q) => POLL_INTERVAL * Math.min(q.state.data?.pages.length ?? 1, 8),
    placeholderData: keepPreviousData,
  });
}

export function useConfig() {
  return useQuery({ queryKey: ["config"], queryFn: () => request<ConsoleConfig>("/api/config"), staleTime: Infinity });
}

export function useSession() {
  return useQuery({
    queryKey: ["session"],
    queryFn: () => request<User>("/api/session"),
    retry: false,
    staleTime: 5 * 60_000,
  });
}

export function useNamespaces() {
  return useQuery({
    queryKey: ["namespaces"],
    queryFn: () => kubeGet<List<Namespace>>("/api/v1/namespaces"),
    staleTime: 60_000,
    retry: false,
  });
}

export function useAgentSummaries(namespace: string | undefined) {
  return useQuery({
    queryKey: ["agentsummaries", namespace],
    queryFn: () => kubeList<AgentSummary>(scoped(RECORDS, namespace, "agentsummaries")),
    ...live,
  });
}

export function useAgentSummary(namespace: string, name: string) {
  return useQuery({
    queryKey: ["agentsummary", namespace, name],
    queryFn: () => kubeGet<AgentSummary>(`${RECORDS}/namespaces/${namespace}/agentsummaries/${name}`),
    ...live,
  });
}

export function useAgent(namespace: string, name: string) {
  return useQuery({
    queryKey: ["agent", namespace, name],
    queryFn: () => kubeGet<Agent>(`${KAP}/namespaces/${namespace}/agents/${name}`),
    ...live,
  });
}

/** Reads the activity in each hour or day of a period, of the fleet, a namespace or an agent. */
export function useActivity({ namespace, agent, period }: { namespace?: string; agent?: string; period: Period }) {
  return useQuery({
    queryKey: ["activityintervals", namespace, agent, period],
    queryFn: async () => {
      const starts = intervalStarts(period);
      const { interval } = periods[period];
      const list = await kubeGet<List<ActivityInterval>>(scoped(RECORDS, namespace, "activityintervals"), {
        labelSelector: agent ? `kap.dev/agent=${agent}` : undefined,
        interval,
        // Intervals are listed if they start later.
        since: new Date(starts[0]! - 1000).toISOString(),
        timeZone: interval === "Day" ? localTimeZone() : undefined,
      });
      return { period, buckets: bucketActivity(starts, list.items) };
    },
    refetchInterval: 60_000,
    placeholderData: keepPreviousData,
  });
}

/** Reads the revisions of an agent, the latest first. */
export function useAgentRevisions(namespace: string, agent: string) {
  return useQuery({
    queryKey: ["agentrevisions", namespace, agent],
    queryFn: async () => {
      const list = await kubeGet<List<AgentRevision>>(`${KAP}/namespaces/${namespace}/agentrevisions`);
      return list.items.filter((r) => r.spec.agent === agent).sort((a, b) => b.spec.revision - a.spec.revision);
    },
    ...live,
  });
}

export interface RunFilter {
  namespace?: string;
  agent?: string;
  /** The subject or name of the user that the runs acted for. */
  user?: string;
  /** The revision of the agent that executed the runs. */
  revision?: string;
  since?: string;
  limit?: number;
}

/** Escapes a value for use in a field selector. */
export function escapeSelectorValue(v: string): string {
  return v.replace(/[\\,=]/g, "\\$&");
}

/** Returns the field selector of a run filter. */
export function runFieldSelector(f: RunFilter): string | undefined {
  const fields: string[] = [];
  if (f.user) fields.push(`user=${escapeSelectorValue(f.user)}`);
  if (f.revision) fields.push(`revision=${escapeSelectorValue(f.revision)}`);
  return fields.length ? fields.join(",") : undefined;
}

export function useRuns(f: RunFilter) {
  const path =
    f.namespace && f.agent
      ? `${RECORDS}/namespaces/${f.namespace}/agents/${f.agent}/runs`
      : scoped(RECORDS, f.namespace, "runs");
  return useRecordList<Run>(["runs", f], path, {
    labelSelector: f.agent && !f.namespace ? `kap.dev/agent=${f.agent}` : undefined,
    fieldSelector: runFieldSelector(f),
    since: f.since,
    limit: f.limit,
  });
}

export function useRun(namespace: string, agent: string, run: string) {
  return useQuery({
    queryKey: ["run", namespace, agent, run],
    queryFn: () => kubeGet<Run>(`${RECORDS}/namespaces/${namespace}/agents/${agent}/runs/${run}`),
    refetchInterval: (q) => (q.state.data?.endedAt ? false : POLL_INTERVAL),
  });
}

export interface RunTree {
  runs: Run[];
  /** The only namespace whose runs could be listed. */
  partial?: string;
  truncated: boolean;
}

/** Reads the runs of the chain of calls between agents that a run belongs to. */
export function useRunTree(run: Run, enabled: boolean) {
  const self = refOf(run);
  const root = rootOf(run);
  const isRoot = !run.origin;
  return useQuery({
    queryKey: ["run-tree", root, self],
    enabled,
    queryFn: async (): Promise<RunTree> => {
      const list = (namespace?: string) =>
        kubeGet<List<Run>>(scoped(RECORDS, namespace, "runs"), {
          fieldSelector: `origin.root.namespace=${root.namespace},origin.root.agent=${root.agent},origin.root.run=${root.run}`,
          limit: 500,
        });
      let partial: string | undefined;
      const [descendants, rootRun] = await Promise.all([
        list().catch((err: unknown) => {
          if (!(err instanceof ApiError) || err.status !== 403) throw err;
          partial = self.namespace;
          return list(self.namespace);
        }),
        isRoot
          ? undefined
          : kubeGet<Run>(`${RECORDS}/namespaces/${root.namespace}/agents/${root.agent}/runs/${root.run}`, { limit: 1 }).catch(
              (err: unknown) => {
                if (err instanceof ApiError && (err.status === 403 || err.status === 404)) return undefined;
                throw err;
              },
            ),
      ]);
      return {
        // The run itself is included even if a list omits it.
        runs: [run, ...(rootRun ? [rootRun] : []), ...descendants.items],
        partial,
        truncated: Boolean(descendants.metadata.continue),
      };
    },
    ...live,
  });
}

export interface StepFilter {
  namespace?: string;
  agent?: string;
  run?: string;
  pod?: string;
  kind?: string;
  denied?: boolean;
  since?: string;
  limit?: number;
}

/** Returns the field selector of a step filter. */
export function stepFieldSelector(f: StepFilter): string | undefined {
  const fields: string[] = [];
  if (f.run) fields.push(`step.runID=${f.run}`);
  if (f.pod) fields.push(`step.pod=${f.pod}`);
  if (f.kind) fields.push(`step.kind=${f.kind}`);
  if (f.denied) fields.push("step.decision.allowed=false");
  return fields.length ? fields.join(",") : undefined;
}

export function useSteps(f: StepFilter, enabled = true) {
  const path =
    f.namespace && f.agent
      ? `${RECORDS}/namespaces/${f.namespace}/agents/${f.agent}/steps`
      : scoped(RECORDS, f.namespace, "steps");
  return useRecordList<StepObject>(
    ["steps", f],
    path,
    {
      labelSelector: f.agent && !f.namespace ? `kap.dev/agent=${f.agent}` : undefined,
      fieldSelector: stepFieldSelector(f),
      since: f.since,
      limit: f.limit,
    },
    enabled,
  );
}

export function useAccesses(namespace: string | undefined, fieldSelector?: string) {
  return useQuery({
    queryKey: ["agentaccesses", namespace, fieldSelector],
    queryFn: () => kubeList<AgentAccess>(scoped(RECORDS, namespace, "agentaccesses"), { fieldSelector }),
    ...live,
  });
}

export function useAccess(namespace: string, name: string) {
  return useQuery({
    queryKey: ["agentaccess", namespace, name],
    queryFn: () => kubeGet<AgentAccess>(`${RECORDS}/namespaces/${namespace}/agentaccesses/${name}`),
    ...live,
  });
}

export function usePolicies(namespace: string | undefined) {
  return useQuery({
    queryKey: ["agentpolicies", namespace],
    queryFn: () => kubeGet<List<AgentPolicy>>(scoped(KAP, namespace, "agentpolicies")),
    ...live,
  });
}

export function usePolicy(namespace: string, name: string) {
  return useQuery({
    queryKey: ["agentpolicy", namespace, name],
    queryFn: () => kubeGet<AgentPolicy>(`${KAP}/namespaces/${namespace}/agentpolicies/${name}`),
    ...live,
  });
}

export interface PolicySimulationRequest {
  namespace: string;
  name?: string;
  spec: unknown;
  period: string;
}

/** Evaluates a policy against recorded requests, without applying it. */
export function useSimulatePolicy() {
  return useMutation({
    mutationFn: async ({ namespace, name, spec, period }: PolicySimulationRequest) => {
      const simulation = await kubePost<{ status: PolicySimulationStatus }>(scoped(RECORDS, namespace, "policysimulations"), {
        apiVersion: "records.kap.dev/v1beta1",
        kind: "PolicySimulation",
        spec: { policyName: name, policy: spec, period },
      });
      return simulation.status;
    },
  });
}

export function useBudgets(namespace: string | undefined) {
  return useQuery({
    queryKey: ["agentbudgets", namespace],
    queryFn: () => kubeGet<List<AgentBudget>>(scoped(KAP, namespace, "agentbudgets")),
    ...live,
  });
}

export function useApprovals(namespace: string | undefined, state: ApprovalState | "", agent?: string, enabled = true) {
  return useRecordList<Approval>(
    ["approvals", namespace, state, agent],
    scoped(RECORDS, namespace, "approvals"),
    {
      fieldSelector: state ? `status.state=${state}` : undefined,
      labelSelector: agent ? `kap.dev/agent=${agent}` : undefined,
    },
    enabled,
  );
}

export interface AnomalyFilter {
  namespace?: string;
  agent?: string;
  run?: string;
  type?: AnomalyType;
  since?: string;
}

export function useAnomalies(f: AnomalyFilter) {
  const fields = [f.type && `type=${f.type}`, f.run && `run=${f.run}`].filter(Boolean).join(",");
  return useRecordList<Anomaly>(["anomalies", f], scoped(RECORDS, f.namespace, "anomalies"), {
    labelSelector: f.agent ? `kap.dev/agent=${f.agent}` : undefined,
    fieldSelector: fields || undefined,
    since: f.since,
  });
}

/** Approves or denies a held tool call through the approval subresource. */
export function useDecideApproval() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ approval, state, reason }: { approval: Approval; state: "Approved" | "Denied"; reason: string }) =>
      kubePut<Approval>(
        `${RECORDS}/namespaces/${approval.metadata.namespace}/approvals/${approval.metadata.name}/approval`,
        {
          apiVersion: "records.kap.dev/v1beta1",
          kind: "Approval",
          metadata: { name: approval.metadata.name, namespace: approval.metadata.namespace },
          status: { state, reason },
        },
      ),
    onSettled: () => qc.invalidateQueries({ queryKey: ["approvals"] }),
  });
}

export function useAgentPods(namespace: string, agent: string) {
  return useQuery({
    queryKey: ["pods", namespace, agent],
    queryFn: () =>
      kubeGet<List<Pod>>(`/api/v1/namespaces/${namespace}/pods`, { labelSelector: `kap.dev/agent=${agent}` }),
    ...live,
  });
}

export function useAgentEvents(namespace: string, agent: string) {
  return useQuery({
    queryKey: ["events", namespace, agent],
    queryFn: () =>
      kubeGet<List<KubeEvent>>(`/api/v1/namespaces/${namespace}/events`, {
        fieldSelector: `involvedObject.kind=Agent,involvedObject.name=${agent}`,
      }),
    ...live,
  });
}

export interface AccessAttributes {
  verb: string;
  group: string;
  resource: string;
  namespace?: string;
  name?: string;
  subresource?: string;
}

/** Reports whether the user may perform an action, to show only the actions they may take. */
export function useCan(attrs: AccessAttributes) {
  return useQuery({
    queryKey: ["can", attrs],
    queryFn: async () => {
      const review = await kubePost<{ status?: { allowed?: boolean } }>(
        "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews",
        {
          apiVersion: "authorization.k8s.io/v1",
          kind: "SelfSubjectAccessReview",
          spec: { resourceAttributes: attrs },
        },
      );
      return review.status?.allowed === true;
    },
    staleTime: 60_000,
  });
}

export type AgentAction = "suspend" | "resume" | "quarantine" | "release";

export function agentPatch(action: AgentAction, reason?: string): unknown {
  switch (action) {
    case "suspend":
      return { spec: { suspend: true } };
    case "resume":
      return { spec: { suspend: null } };
    case "quarantine":
      return { spec: { quarantine: { reason: reason ?? "" } } };
    case "release":
      return { spec: { quarantine: null } };
  }
}

export function useAgentAction(namespace: string, name: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ action, reason }: { action: AgentAction; reason?: string }) =>
      kubeMergePatch<Agent>(`${KAP}/namespaces/${namespace}/agents/${name}`, agentPatch(action, reason)),
    onSuccess: () => qc.invalidateQueries({ predicate: (q) => q.queryKey[0] !== "can" }),
  });
}

/** Changes the number of pods of a managed Service agent. */
export function useScaleAgent(namespace: string, name: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (replicas: number) => kubeMergePatch<Agent>(`${KAP}/namespaces/${namespace}/agents/${name}`, { spec: { replicas } }),
    onSuccess: () => qc.invalidateQueries({ predicate: (q) => q.queryKey[0] !== "can" }),
  });
}

export type RolloutAction = "promote" | "reject" | "retry";

/** The annotations that decide a rollout. Promoting and rejecting a revision exclude each other. */
export function rolloutPatch(action: RolloutAction, revision: string): unknown {
  const key = (a: RolloutAction) => `rollout.kap.dev/${a}`;
  const annotations: Record<string, string | null> = { [key(action)]: revision };
  if (action === "promote") annotations[key("reject")] = null;
  if (action === "reject") annotations[key("promote")] = null;
  return { metadata: { annotations } };
}

export function useRolloutAction(namespace: string, name: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ action, revision }: { action: RolloutAction; revision: string }) =>
      kubeMergePatch<Agent>(`${KAP}/namespaces/${namespace}/agents/${name}`, rolloutPatch(action, revision)),
    onSuccess: () => qc.invalidateQueries({ predicate: (q) => q.queryKey[0] !== "can" }),
  });
}

/** The annotation prefix that stops a run of an agent. */
export const STOP_RUN_PREFIX = "stop.kap.dev/";

export function useStopRun(namespace: string, agent: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ run, reason }: { run: string; reason: string }) =>
      kubeMergePatch<Agent>(`${KAP}/namespaces/${namespace}/agents/${agent}`, {
        metadata: { annotations: { [STOP_RUN_PREFIX + run]: reason } },
      }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["agent", namespace, agent] }),
  });
}

export function useAuditVerify() {
  return useMutation({
    mutationFn: ({ namespace, agent }: { namespace: string; agent: string }) =>
      request<AuditReport>(
        `/api/audit/verify?namespace=${encodeURIComponent(namespace)}&agent=${encodeURIComponent(agent)}`,
      ),
  });
}
