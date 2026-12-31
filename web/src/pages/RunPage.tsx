import { ChevronRight, OctagonX } from "lucide-react";
import { useMemo, useState } from "react";
import { useParams } from "react-router";
import { STOP_RUN_PREFIX, useAgent, useAnomalies, useCan, useRun, useStopRun } from "@/api/queries";
import { RUNTIME_KINDS, type Run, type Step } from "@/api/types";
import { AgentText } from "@/components/AgentText";
import { AnomalyType } from "@/components/AnomaliesTable";
import { KindLabel, OutcomeBadge } from "@/components/badges";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { DelegationCard } from "@/components/DelegationCard";
import { AgentLink, RunLink } from "@/components/links";
import { PageHeader } from "@/components/PageHeader";
import { runStatus } from "@/components/RunsTable";
import { StatTile } from "@/components/StatTile";
import { UserName } from "@/components/UserName";
import { Button } from "@/components/ui/button";
import { Card, CardHeader } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/input";
import { Empty, QueryState } from "@/components/ui/state";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { count, dateTime, dollars, shortDuration } from "@/lib/format";
import { deniedBy, stepDetails, stepOutcome, stepTarget } from "@/lib/steps";
import { cn } from "@/lib/utils";

/** Run IDs that cannot form an annotation key cannot be stopped by annotation. */
const stoppable = /^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$/;

export function RunPage() {
  const { namespace = "", agent = "", run: runID = "" } = useParams();
  const run = useRun(namespace, agent, runID);
  return (
    <>
      <PageHeader
        crumbs={[
          { label: "Runs", to: "/runs" },
          { label: `${namespace}/${agent}`, to: `/agents/${namespace}/${agent}` },
        ]}
        title={<span className="font-mono text-lg">{runID}</span>}
        description={
          <>
            Run of <AgentLink namespace={namespace} name={agent} />
            {run.data?.user && (
              <>
                {" "}
                on behalf of <UserName user={run.data.user} />
              </>
            )}
            {run.data?.revision && <> · revision {run.data.revision}</>}
          </>
        }
        actions={run.data && !run.data.endedAt && <StopRun namespace={namespace} agent={agent} run={runID} />}
      />
      <QueryState query={run}>{(r) => <RunDetails run={r} />}</QueryState>
    </>
  );
}

function StopRun({ namespace, agent, run }: { namespace: string; agent: string; run: string }) {
  const [open, setOpen] = useState(false);
  const can = useCan({ verb: "patch", group: "kap.dev", resource: "agents", namespace, name: agent });
  const agentQuery = useAgent(namespace, agent);
  const stop = useStopRun(namespace, agent);
  if (!can.data || !stoppable.test(run)) return null;
  const requested = agentQuery.data?.metadata.annotations?.[STOP_RUN_PREFIX + run] !== undefined;
  if (requested) {
    return (
      <span className="inline-flex items-center gap-1.5 text-sm">
        <OctagonX className="size-4 text-critical" aria-hidden />
        Stop requested
      </span>
    );
  }
  return (
    <>
      <Button variant="danger" onClick={() => setOpen(true)}>
        <OctagonX aria-hidden />
        Stop run
      </Button>
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title="Stop this run?"
        description="The agent's sidecars deny every further model call, tool call and egress connection of the run within seconds. Other runs of the agent continue."
        confirmLabel="Stop run"
        danger
        reason="Reason reported to the agent"
        defaultReason="stopped from the console"
        onConfirm={(reason) => stop.mutateAsync({ run, reason: reason || "stopped from the console" })}
      />
    </>
  );
}

function RunDetails({ run }: { run: Run }) {
  const status = runStatus(run);
  const s = run.summary;
  const duration = Date.parse(status.end) - Date.parse(run.startedAt);
  return (
    <>
      <div className="mb-5 grid grid-cols-2 gap-3 md:grid-cols-3 xl:grid-cols-6">
        <StatTile label="Status" value={status.label} detail={`started ${dateTime(run.startedAt)}`} />
        <StatTile label="Duration" value={shortDuration(duration)} detail={run.mode ? `${run.mode} agent` : undefined} />
        <StatTile
          label="Steps"
          value={count(s.steps)}
          detail={`${s.modelCalls} model · ${s.toolCalls} tool${s.agentCalls ? ` · ${s.agentCalls} agent` : ""} · ${s.egressConnections} egress`}
        />
        <StatTile label="Denied requests" tone={s.denials > 0 ? "critical" : undefined} value={count(s.denials)} />
        <StatTile label="Tokens" value={count(s.inputTokens + s.outputTokens)} detail={`${count(s.inputTokens)} in · ${count(s.outputTokens)} out`} />
        <StatTile label="Cost" value={dollars(s.costMicros)} detail={s.runtimeEvents ? `${count(s.runtimeEvents)} runtime events` : undefined} />
      </div>
      <DelegationCard run={run} />
      <RunScores run={run} />
      <RunAnomalies run={run} />
      <Timeline run={run} />
    </>
  );
}

/** Lists the evaluation scores of a run, if it has any. */
function RunScores({ run }: { run: Run }) {
  if (!run.scores?.length) return null;
  return (
    <Card className="mb-5">
      <CardHeader title="Scores" description="How evaluators rated the run, from 0 to 1." />
      <Table aria-label="Scores of the run">
        <THead>
          <tr>
            <TH>Score</TH>
            <TH className="text-right">Value</TH>
            <TH>Comment</TH>
            <TH>Recorded by</TH>
          </tr>
        </THead>
        <TBody>
          {run.scores.map((s) => (
            <TR key={s.name}>
              <TD>{s.name}</TD>
              <TD className="text-right tabular">{s.value}</TD>
              <TD className="break-words">{s.comment ? <AgentText>{s.comment}</AgentText> : <span className="text-muted">-</span>}</TD>
              <TD className="break-all text-muted">{s.scorer ?? "-"}</TD>
            </TR>
          ))}
        </TBody>
      </Table>
    </Card>
  );
}

/** Lists the anomalies of a run, if there are any the user may read. */
function RunAnomalies({ run }: { run: Run }) {
  const anomalies = useAnomalies({ namespace: run.metadata.namespace, agent: run.agent, run: run.metadata.name });
  const items = anomalies.data?.items ?? [];
  if (items.length === 0) return null;
  return (
    <Card className="mb-5">
      <CardHeader title="Anomalies" description="How the run deviates from the agent's recent history." />
      <ul aria-label="Anomalies of the run" className="divide-y divide-line">
        {items.map((a) => (
          <li key={a.metadata.name} className="flex flex-wrap items-baseline gap-x-4 gap-y-1 px-4 py-2.5 text-sm">
            <AnomalyType type={a.type} />
            <span>{a.message}</span>
          </li>
        ))}
      </ul>
    </Card>
  );
}

function Timeline({ run }: { run: Run }) {
  const [runtime, setRuntime] = useState(true);
  const [deniedOnly, setDeniedOnly] = useState(false);
  const steps = useMemo(() => run.steps ?? [], [run.steps]);
  const hasRuntime = steps.some((st) => RUNTIME_KINDS.includes(st.kind));
  const shown = steps.filter(
    (st) => (runtime || !RUNTIME_KINDS.includes(st.kind)) && (!deniedOnly || stepOutcome(st) === "denied"),
  );
  const start = Date.parse(run.startedAt);
  const end = Math.max(Date.parse(runStatus(run).end), ...steps.map((st) => Date.parse(st.time) + st.durationMs));
  const total = Math.max(end - start, 1);
  return (
    <Card>
      <CardHeader
        title="Timeline"
        description={`${shown.length} of ${steps.length} steps`}
        actions={
          <>
            {hasRuntime && <Checkbox label="Runtime events" checked={runtime} onChange={(e) => setRuntime(e.target.checked)} />}
            <Checkbox label="Denied only" checked={deniedOnly} onChange={(e) => setDeniedOnly(e.target.checked)} />
          </>
        }
      />
      {shown.length === 0 ? (
        <Empty>No steps to show.</Empty>
      ) : (
        <ol aria-label="Steps of the run">
          {shown.map((st, i) => (
            <TimelineRow key={st.id ?? i} step={st} start={start} total={total} />
          ))}
        </ol>
      )}
    </Card>
  );
}

function TimelineRow({ step, start, total }: { step: Step; start: number; total: number }) {
  const offset = Date.parse(step.time) - start;
  const outcome = stepOutcome(step);
  const left = Math.min(Math.max(offset / total, 0), 1);
  const width = Math.min(Math.max(step.durationMs / total, 0), 1 - left);
  return (
    <li className="border-b border-line last:border-b-0">
      <details className="group">
        <summary className="grid cursor-pointer list-none grid-cols-[1.25rem_minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 px-4 py-2.5 md:grid-cols-[1.25rem_5.5rem_9rem_minmax(0,1fr)_auto] hover:bg-raised/60 lg:grid-cols-[1.25rem_5.5rem_9rem_minmax(0,1fr)_auto_10rem]">
          <ChevronRight className="size-4 text-muted transition-transform group-open:rotate-90" aria-hidden />
          <span className="hidden font-mono text-xs text-muted tabular md:block">+{(offset / 1000).toFixed(3)}s</span>
          <span className="hidden md:block">
            <KindLabel kind={step.kind} />
          </span>
          <span className="min-w-0">
            <span className="mb-0.5 block text-xs md:hidden">
              <KindLabel kind={step.kind} />
            </span>
            <span className="block truncate font-mono text-xs"><AgentText>{stepTarget(step) || "-"}</AgentText></span>
            {stepDetails(step) && (
              <span className={cn("block text-xs text-muted", outcome === "denied" ? "break-words" : "truncate")}>{stepDetails(step)}</span>
            )}
            {deniedBy(step) && <span className="block text-xs break-words text-muted">{deniedBy(step)}</span>}
          </span>
          <OutcomeBadge step={step} />
          <span
            className="relative hidden h-2 rounded-full bg-raised lg:block"
            title={`+${shortDuration(offset)}, ${shortDuration(step.durationMs)}`}
            aria-hidden
          >
            <span
              className={cn(
                "absolute inset-y-0 min-w-1 rounded-full",
                outcome === "denied" ? "bg-critical" : outcome === "observed" ? "bg-line-strong" : "bg-accent",
              )}
              style={{ left: `${left * 100}%`, width: `${width * 100}%` }}
            />
          </span>
        </summary>
        {step.peerRun && step.peer && <PeerRun peer={step.peer} run={step.peerRun} />}
        <pre className="mx-4 mb-3 max-h-96 overflow-auto rounded-md bg-raised p-3 font-mono text-xs">
          {JSON.stringify(step, null, 2)}
        </pre>
      </details>
    </li>
  );
}

function PeerRun({ peer, run }: { peer: string; run: string }) {
  const [namespace = "", agent = ""] = peer.split("/");
  return (
    <p className="mx-4 mb-2 text-xs text-muted">
      Started run <RunLink namespace={namespace} agent={agent} run={run} /> of {peer}
    </p>
  );
}
