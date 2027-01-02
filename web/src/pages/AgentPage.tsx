import { AlertTriangle, Ban, CircleAlert, Coins, PauseCircle, PlayCircle, ShieldAlert, ShieldCheck, Sparkles, X } from "lucide-react";
import { useState, type ReactNode } from "react";
import { Link, useParams, useSearchParams } from "react-router";
import {
  useAccess,
  useAgent,
  useAgentAction,
  useAgentEvents,
  useAgentPods,
  useAgentRevisions,
  useAgentSummary,
  useAnomalies,
  useCan,
  useRuns,
  useSteps,
  type AgentAction,
} from "@/api/queries";
import type { Activity, Agent, AgentSummary, Condition } from "@/api/types";
import { ActivityCharts } from "@/components/ActivityCharts";
import { AccessDetails } from "@/components/AccessDetails";
import { AnomaliesTable } from "@/components/AnomaliesTable";
import { HealthBadge } from "@/components/badges";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { LoadMore } from "@/components/LoadMore";
import { PageHeader } from "@/components/PageHeader";
import { RevisionsTab } from "@/components/RevisionsTab";
import { RolloutCard } from "@/components/RolloutCard";
import { RunsTable } from "@/components/RunsTable";
import { ScaleAgent, scalable } from "@/components/ScaleAgent";
import { StatTile } from "@/components/StatTile";
import { StepFilters, useStepFilter } from "@/components/StepFilters";
import { StepsTable } from "@/components/StepsTable";
import { PeriodFilter } from "@/components/PeriodFilter";
import { Button } from "@/components/ui/button";
import { Card, CardHeader } from "@/components/ui/card";
import { Empty, QueryState } from "@/components/ui/state";
import { Tabs } from "@/components/ui/tabs";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { age, count, roundDollars } from "@/lib/format";
import { useDebounced } from "@/lib/useDebounced";
import { usePeriod } from "@/lib/usePeriod";

const tabs = ["overview", "activity", "revisions", "runs", "steps", "anomalies", "access", "pods"] as const;
type Tab = (typeof tabs)[number];

export function AgentPage() {
  const { namespace = "", name = "" } = useParams();
  const [params, setParams] = useSearchParams();
  const tab: Tab = tabs.find((t) => t === params.get("tab")) ?? "overview";
  const summary = useAgentSummary(namespace, name);
  const agent = useAgent(namespace, name);

  return (
    <>
      <PageHeader
        crumbs={[{ label: "Fleet", to: "/" }]}
        title={
          <span className="inline-flex flex-wrap items-center gap-3">
            {name}
            {summary.data && <HealthBadge agent={summary.data} />}
          </span>
        }
        description={
          <>
            {namespace}
            {summary.data?.description && <> · {summary.data.description}</>}
          </>
        }
        actions={agent.data && <AgentActions agent={agent.data} />}
      />
      <Tabs
        value={tab}
        onValueChange={(v) => setParams(v === "overview" ? {} : { tab: v }, { replace: true })}
        tabs={[
          {
            value: "overview",
            label: "Overview",
            content: <QueryState query={summary}>{(s) => <Overview summary={s} agent={agent.data} />}</QueryState>,
          },
          {
            value: "activity",
            label: "Activity",
            content: tab === "activity" && <AgentActivity namespace={namespace} name={name} />,
          },
          ...(agent.data?.spec.rollout
            ? [{ value: "revisions", label: "Revisions", content: tab === "revisions" && <RevisionsTab agent={agent.data} /> }]
            : []),
          {
            value: "runs",
            label: "Runs",
            content: tab === "runs" && (
              <AgentRuns
                namespace={namespace}
                name={name}
                revision={params.get("revision") ?? undefined}
                onShowAll={() => setParams({ tab: "runs" }, { replace: true })}
              />
            ),
          },
          { value: "steps", label: "Steps", content: tab === "steps" && <AgentSteps namespace={namespace} name={name} /> },
          {
            value: "anomalies",
            label: "Anomalies",
            content: tab === "anomalies" && <AgentAnomalies namespace={namespace} name={name} />,
          },
          { value: "access", label: "Access", content: tab === "access" && <AgentAccessTab namespace={namespace} name={name} /> },
          {
            value: "pods",
            label: "Pods & events",
            content: tab === "pods" && <PodsAndEvents namespace={namespace} name={name} />,
          },
        ]}
      />
    </>
  );
}

const actionText: Record<
  AgentAction,
  { label: string; title: string; description: string; danger?: boolean; reason?: string; icon: typeof PauseCircle }
> = {
  suspend: {
    label: "Suspend",
    title: "Suspend this agent?",
    description:
      "Managed workloads are scaled to zero or their schedules paused, and the sidecars of running pods deny every model call, tool call and egress connection.",
    icon: PauseCircle,
  },
  resume: {
    label: "Resume",
    title: "Resume this agent?",
    description: "The agent's workload is restored and its requests are authorized again.",
    icon: PlayCircle,
  },
  quarantine: {
    label: "Quarantine",
    title: "Quarantine this agent?",
    description:
      "The agent's pods keep running for inspection, but a network policy isolates them and their sidecars deny every request. Use it to contain an agent that misbehaves.",
    danger: true,
    reason: "Reason",
    icon: ShieldAlert,
  },
  release: {
    label: "Release",
    title: "Release this agent from quarantine?",
    description: "The network isolation is removed and the agent's requests are authorized again.",
    icon: ShieldCheck,
  },
};

function AgentActions({ agent }: { agent: Agent }) {
  const namespace = agent.metadata.namespace ?? "";
  const name = agent.metadata.name;
  const can = useCan({ verb: "patch", group: "kap.dev", resource: "agents", namespace, name });
  const action = useAgentAction(namespace, name);
  const [open, setOpen] = useState<AgentAction>();
  if (!can.data) return null;
  const available: AgentAction[] = [
    agent.spec.suspend ? "resume" : "suspend",
    agent.spec.quarantine ? "release" : "quarantine",
  ];
  return (
    <>
      {scalable(agent) && <ScaleAgent agent={agent} />}
      {available.map((a) => {
        const t = actionText[a];
        return (
          <Button key={a} variant={t.danger ? "danger" : "secondary"} onClick={() => setOpen(a)}>
            <t.icon aria-hidden />
            {t.label}
          </Button>
        );
      })}
      {open && (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setOpen(undefined)}
          title={actionText[open].title}
          description={actionText[open].description}
          confirmLabel={actionText[open].label}
          danger={actionText[open].danger}
          reason={actionText[open].reason}
          defaultReason={open === "quarantine" ? "quarantined from the console" : ""}
          onConfirm={(reason) => action.mutateAsync({ action: open, reason: reason || "quarantined from the console" })}
        />
      )}
    </>
  );
}

function activityTiles(a: Activity | undefined, period: string) {
  return (
    <>
      <StatTile label={`Runs, ${period}`} icon={PlayCircle} value={a ? count(a.runsEnded) : "-"} detail={a && `${count(a.steps)} steps`} />
      <StatTile
        label={`Denied requests, ${period}`}
        icon={Ban}
        tone={a?.denials ? "critical" : undefined}
        value={a ? count(a.denials) : "-"}
        detail={a && `${count(a.modelCalls)} model calls · ${count(a.toolCalls)} tool calls${a.agentCalls ? ` · ${count(a.agentCalls)} agent calls` : ""} · ${count(a.egressConnections)} egress`}
      />
      <StatTile label={`Tokens, ${period}`} icon={Sparkles} value={a ? count(a.inputTokens + a.outputTokens) : "-"} detail={a && `${count(a.inputTokens)} in · ${count(a.outputTokens)} out`} />
      <StatTile label={`Cost, ${period}`} icon={Coins} value={a ? roundDollars(a.costMicros) : "-"} />
    </>
  );
}

function AgentActivity({ namespace, name }: { namespace: string; name: string }) {
  const [period, setPeriod] = usePeriod();
  return (
    <div className="flex flex-col gap-4">
      <PeriodFilter value={period} onChange={setPeriod} />
      <ActivityCharts namespace={namespace} agent={name} period={period} />
    </div>
  );
}

/** Says why an agent is not ready, and where to look further. */
function NotReady({ condition }: { condition: Condition | undefined }) {
  return (
    <div role="status" className="flex items-start gap-2.5 rounded-xl border border-line bg-surface px-4 py-3 text-sm shadow-card">
      <CircleAlert className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
      <div className="min-w-0">
        <p className="font-medium">This agent is not ready.</p>
        {condition?.status === "False" && <p className="break-words text-muted">{condition.message || condition.reason}</p>}
        {condition?.reason === "WaitingForPods" && (
          <Link to="?tab=pods" className="text-link hover:underline">
            Show its pods and events
          </Link>
        )}
      </div>
    </div>
  );
}

function WarmPool({ agent }: { agent: Agent }) {
  const pool = agent.status?.warmPool;
  if (pool) {
    return (
      <>
        {pool.ready} of {pool.size} sandboxes ready
      </>
    );
  }
  const condition = agent.status?.conditions?.find((c) => c.type === "WarmPoolReady");
  return (
    <span className="flex items-start gap-1.5">
      <AlertTriangle className="mt-0.5 size-4 shrink-0 text-warning" aria-hidden />
      <span className="min-w-0 break-words">{condition?.message || condition?.reason || "Not created yet"}</span>
    </span>
  );
}

function OpenRollout({ agent }: { agent: Agent }) {
  const revisions = useAgentRevisions(agent.metadata.namespace ?? "", agent.metadata.name);
  return <RolloutCard agent={agent} revisions={revisions.data} />;
}

function Overview({ summary, agent }: { summary: AgentSummary; agent: Agent | undefined }) {
  const spec = agent?.spec;
  const limits = spec?.limits;
  const rollout = agent?.status?.rollout;
  return (
    <div className="flex flex-col gap-4">
      {!summary.ready && <NotReady condition={agent?.status?.conditions?.find((c) => c.type === "Ready")} />}
      {agent && rollout && rollout.phase !== "Complete" && <OpenRollout agent={agent} />}
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">{activityTiles(summary.last24Hours, "last 24 hours")}</div>
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">{activityTiles(summary.last7Days, "last 7 days")}</div>
      <div className="grid gap-4 lg:grid-cols-2">
        <Card>
          <CardHeader title="Agent" />
          <dl className="grid grid-cols-[minmax(6rem,10rem)_minmax(0,1fr)] gap-x-4 gap-y-2 p-4 text-sm">
            <Field label="Mode">
              {summary.mode}
              {summary.workload === "Attached" && <span className="text-muted"> (attached workload)</span>}
            </Field>
            <Field label="Owner">{summary.owner || <span className="text-muted">-</span>}</Field>
            <Field label="Ready">{summary.ready ? "Yes" : "No"}</Field>
            <Field label="Pods">{summary.pods}</Field>
            {agent?.status?.stableRevision && (
              <Field label="Revision">
                <Link to="?tab=revisions" className="text-link hover:underline">
                  {agent.status.stableRevision}
                </Link>
              </Field>
            )}
            {spec?.schedule && (
              <Field label="Schedule">
                <code>{spec.schedule.cron}</code>
                {spec.schedule.timeZone && <span className="text-muted"> ({spec.schedule.timeZone})</span>}
              </Field>
            )}
            {spec?.users && (
              <Field label="Users">
                Authenticated by {spec.users.identityProvider}
                <span className="text-muted">{spec.users.required ? " (required)" : " (requests without a user are accepted)"}</span>
              </Field>
            )}
            {spec?.runtime?.runtimeClassName && <Field label="Runtime class">{spec.runtime.runtimeClassName}</Field>}
            {agent && spec?.runtime?.warmPool && (
              <Field label="Warm pool">
                <WarmPool agent={agent} />
              </Field>
            )}
            {agent?.status?.serviceAccountName && <Field label="Service account">{agent.status.serviceAccountName}</Field>}
            {spec?.quarantine && <Field label="Quarantine reason">{spec.quarantine.reason || "-"}</Field>}
            <Field label="Payload capture">{spec?.observability?.payloadCapture ?? "Metadata"}</Field>
            <Field label="Last activity">{summary.lastActivityTime ? `${age(summary.lastActivityTime)} ago` : "none recorded"}</Field>
          </dl>
        </Card>
        <Card>
          <CardHeader title="Capabilities" description="What the agent is granted. Policies can deny requests that grants allow." />
          <dl className="grid grid-cols-[minmax(6rem,10rem)_minmax(0,1fr)] gap-x-4 gap-y-2 p-4 text-sm">
            <Field label="Models">
              <List items={summary.models} />
            </Field>
            <Field label="Tools">
              <List items={summary.tools} />
            </Field>
            <Field label="Agents">
              <List items={summary.agents} />
            </Field>
            <Field label="Egress hosts">
              <List items={summary.hosts} />
            </Field>
          </dl>
        </Card>
        <Card>
          <CardHeader title="Run limits" description="Limits applied to each run. A run that reaches one is denied further requests." />
          <dl className="grid grid-cols-[minmax(6rem,10rem)_minmax(0,1fr)] gap-x-4 gap-y-2 p-4 text-sm">
            <Field label="Steps">{limits?.maxSteps ?? "-"}</Field>
            <Field label="Tool calls">{limits?.maxToolCalls ?? "-"}</Field>
            <Field label="Tokens">{limits?.maxTokens !== undefined ? count(limits.maxTokens) : "-"}</Field>
            <Field label="Cost">{limits?.maxCost ? `$${limits.maxCost}` : "-"}</Field>
            <Field label="Duration">{limits?.maxDuration ?? "-"}</Field>
            <Field label="Delegation depth">{limits?.maxDelegationDepth ?? "-"}</Field>
            <Field label="Identical tool calls">{limits?.loopDetection?.maxIdenticalToolCalls ?? "-"}</Field>
            {spec?.mode === "Service" && (
              <Field label="Runs per pod">
                {spec.concurrency ? `${spec.concurrency.maxRunsPerPod}, further requests wait up to ${spec.concurrency.maxWait ?? "30s"}` : "-"}
              </Field>
            )}
          </dl>
        </Card>
        <Card>
          <CardHeader title="Service level objectives" />
          {spec?.slos?.length ? (
            <Table>
              <THead>
                <tr>
                  <TH>Name</TH>
                  <TH>Indicator</TH>
                  <TH className="text-right">Target</TH>
                  <TH className="text-right">Window</TH>
                </tr>
              </THead>
              <TBody>
                {spec.slos.map((s) => (
                  <TR key={s.name}>
                    <TD>{s.name}</TD>
                    <TD>
                      {s.indicator}
                      {s.threshold && (
                        <span className="text-muted"> under {s.indicator === "RunCost" ? `$${s.threshold}` : s.threshold}</span>
                      )}
                      {s.operation && <span className="text-muted"> ({s.operation})</span>}
                    </TD>
                    <TD className="text-right tabular">{s.target}%</TD>
                    <TD className="text-right tabular">{s.windowDays ?? 28} days</TD>
                  </TR>
                ))}
              </TBody>
            </Table>
          ) : (
            <Empty>No objectives.</Empty>
          )}
        </Card>
      </div>
      <Card>
        <CardHeader title="Conditions" />
        <Conditions conditions={agent?.status?.conditions} />
      </Card>
    </div>
  );
}

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <>
      <dt className="text-muted">{label}</dt>
      <dd className="min-w-0 break-words">{children}</dd>
    </>
  );
}

function List({ items }: { items: string[] | undefined }) {
  if (!items?.length) return <span className="text-muted">none</span>;
  return (
    <ul className="flex flex-wrap gap-1.5">
      {items.map((i) => (
        <li key={i} className="rounded border border-line bg-raised px-1.5 py-0.5 font-mono text-xs">
          {i}
        </li>
      ))}
    </ul>
  );
}

export function Conditions({ conditions }: { conditions: Condition[] | undefined }) {
  if (!conditions?.length) return <Empty>No conditions reported.</Empty>;
  return (
    <Table>
      <THead>
        <tr>
          <TH>Type</TH>
          <TH>Status</TH>
          <TH>Reason</TH>
          <TH>Message</TH>
          <TH className="text-right">Changed</TH>
        </tr>
      </THead>
      <TBody>
        {conditions.map((c) => (
          <TR key={c.type}>
            <TD>{c.type}</TD>
            <TD>{c.status}</TD>
            <TD>{c.reason ?? "-"}</TD>
            <TD className="text-muted">{c.message ?? "-"}</TD>
            <TD className="text-right text-muted tabular">{age(c.lastTransitionTime)}</TD>
          </TR>
        ))}
      </TBody>
    </Table>
  );
}

function AgentRuns({ namespace, name, revision, onShowAll }: { namespace: string; name: string; revision?: string; onShowAll: () => void }) {
  const runs = useRuns({ namespace, agent: name, revision });
  return (
    <Card>
      {revision && (
        <div className="flex flex-wrap items-center gap-x-3 border-b border-line px-4 py-2 text-sm">
          <span>
            Runs of revision <span className="font-medium">{revision}</span>
          </span>
          <Button size="sm" variant="ghost" onClick={onShowAll}>
            <X aria-hidden />
            Show all runs
          </Button>
        </div>
      )}
      <QueryState query={runs}>{(list) => <RunsTable runs={list.items} showAgent={false} />}</QueryState>
      <LoadMore list={runs} noun="runs" />
    </Card>
  );
}

function AgentAnomalies({ namespace, name }: { namespace: string; name: string }) {
  const anomalies = useAnomalies({ namespace, agent: name });
  return (
    <Card>
      <CardHeader title="Anomalies" description="Behavior that deviates from the agent's own recent history." />
      <QueryState query={anomalies}>{(list) => <AnomaliesTable anomalies={list.items} showAgent={false} />}</QueryState>
      <LoadMore list={anomalies} noun="anomalies" />
    </Card>
  );
}

function AgentSteps({ namespace, name }: { namespace: string; name: string }) {
  const [filter, setFilter] = useStepFilter();
  const debounced = useDebounced(filter);
  const steps = useSteps({ ...debounced, namespace, agent: name });
  return (
    <Card>
      <div className="border-b border-line px-4 py-3">
        <StepFilters filter={filter} onChange={setFilter} agentField={false} />
      </div>
      <QueryState query={steps}>{(list) => <StepsTable steps={list.items} showAgent={false} />}</QueryState>
      <LoadMore list={steps} noun="steps" />
    </Card>
  );
}

function AgentAccessTab({ namespace, name }: { namespace: string; name: string }) {
  const access = useAccess(namespace, name);
  return <QueryState query={access}>{(a) => <AccessDetails access={a} />}</QueryState>;
}

function PodsAndEvents({ namespace, name }: { namespace: string; name: string }) {
  const pods = useAgentPods(namespace, name);
  const events = useAgentEvents(namespace, name);
  return (
    <div className="flex flex-col gap-4">
      <Card>
        <CardHeader title="Pods" />
        <QueryState query={pods} empty={(l) => !l.items.length && <Empty>No pods.</Empty>}>
          {(list) => (
            <Table>
              <THead>
                <tr>
                  <TH>Name</TH>
                  <TH>Phase</TH>
                  <TH>Containers</TH>
                  <TH className="text-right">Restarts</TH>
                  <TH>Node</TH>
                  <TH className="text-right">Age</TH>
                </tr>
              </THead>
              <TBody>
                {list.items.map((p) => {
                  const statuses = p.status.containerStatuses ?? [];
                  return (
                    <TR key={p.metadata.name}>
                      <TD className="font-mono text-xs">{p.metadata.name}</TD>
                      <TD>{p.status.phase ?? "-"}</TD>
                      <TD className="text-xs">
                        {statuses.length
                          ? statuses.map((c) => `${c.name}${c.ready ? "" : " (not ready)"}`).join(", ")
                          : p.spec.containers.map((c) => c.name).join(", ")}
                      </TD>
                      <TD className="text-right tabular">{statuses.reduce((n, c) => n + c.restartCount, 0)}</TD>
                      <TD className="text-muted">{p.spec.nodeName ?? "-"}</TD>
                      <TD className="text-right text-muted tabular">{age(p.status.startTime ?? p.metadata.creationTimestamp)}</TD>
                    </TR>
                  );
                })}
              </TBody>
            </Table>
          )}
        </QueryState>
      </Card>
      <Card>
        <CardHeader title="Events" description="Kubernetes events of the agent." />
        <QueryState query={events} empty={(l) => !l.items.length && <Empty>No events.</Empty>}>
          {(list) => (
            <Table>
              <THead>
                <tr>
                  <TH>Type</TH>
                  <TH>Reason</TH>
                  <TH>Message</TH>
                  <TH className="text-right">Count</TH>
                  <TH className="text-right">Last seen</TH>
                </tr>
              </THead>
              <TBody>
                {[...list.items]
                  .sort((a, b) => Date.parse(eventTime(b) ?? "0") - Date.parse(eventTime(a) ?? "0"))
                  .map((e) => (
                    <TR key={e.metadata.name}>
                      <TD className={e.type === "Warning" ? "font-medium text-critical-ink" : ""}>{e.type ?? "-"}</TD>
                      <TD>{e.reason ?? "-"}</TD>
                      <TD className="text-muted">{e.message ?? "-"}</TD>
                      <TD className="text-right tabular">{e.count ?? 1}</TD>
                      <TD className="text-right text-muted tabular">{age(eventTime(e))}</TD>
                    </TR>
                  ))}
              </TBody>
            </Table>
          )}
        </QueryState>
      </Card>
    </div>
  );
}

function eventTime(e: { lastTimestamp?: string; eventTime?: string; metadata: { creationTimestamp?: string } }) {
  return e.lastTimestamp ?? e.eventTime ?? e.metadata.creationTimestamp;
}
