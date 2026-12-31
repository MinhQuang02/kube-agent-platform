import { ArrowRight, Check, RotateCcw, ThumbsDown, ThumbsUp } from "lucide-react";
import { useState, type ReactNode } from "react";
import { useCan, useRolloutAction, type RolloutAction } from "@/api/queries";
import type { Agent, AgentRevision, RolloutSpec, RolloutStatus } from "@/api/types";
import { AgentText } from "@/components/AgentText";
import { GateBadge, RolloutBadge } from "@/components/badges";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { Button } from "@/components/ui/button";
import { Card, CardHeader } from "@/components/ui/card";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { age, count, sentence } from "@/lib/format";
import { gateRows, gateValue, measureLabel, revisionChanges } from "@/lib/revisions";
import { cn } from "@/lib/utils";

const actionText: Record<RolloutAction, { label: string; title: string; description: string; danger?: boolean; icon: typeof Check }> = {
  promote: {
    label: "Promote",
    title: "Promote this revision?",
    description: "The revision takes over all work of the agent now, without waiting for the remaining steps and gates.",
    icon: ThumbsUp,
  },
  reject: {
    label: "Reject",
    title: "Reject this revision?",
    description: "The pods of the revision are removed, and the agent keeps running the stable revision until its settings change.",
    danger: true,
    icon: ThumbsDown,
  },
  retry: {
    label: "Retry",
    title: "Roll out this revision again?",
    description: "The same settings are rolled out as a new revision, starting with the first step.",
    icon: RotateCcw,
  },
};

/** Whether the status of the rollout refers to the agent's current spec. */
function observed(agent: Agent): boolean {
  const c = agent.status?.conditions?.find((i) => i.type === "RolledOut");
  return c !== undefined && c.observedGeneration === agent.metadata.generation;
}

/** Shows how a new revision of an agent takes over from the stable one, and lets the user decide it. */
export function RolloutCard({ agent, revisions }: { agent: Agent; revisions: AgentRevision[] | undefined }) {
  const spec = agent.spec.rollout;
  const status = agent.status?.rollout;
  if (!spec || !status) return null;
  const stable = agent.status?.stableRevision;
  const current = revisions?.find((r) => r.metadata.name === status.revision);
  const stableRevision = revisions?.find((r) => r.metadata.name === stable);
  const running = status.phase === "Progressing" || status.phase === "AwaitingPromotion";
  const contested = running || status.phase === "Rejected";
  const analysis = contested ? current?.status?.analysis : undefined;
  return (
    <Card>
      <CardHeader
        title={
          <span className="inline-flex flex-wrap items-center gap-2.5">
            Rollout
            <RolloutBadge phase={status.phase} />
          </span>
        }
        description={<Headline status={status} stable={stable} />}
        actions={status.revision && observed(agent) && <Decisions agent={agent} status={status} revision={status.revision} />}
      />
      {status.message && status.phase !== "Complete" && (
        <p className={cn("border-b border-line px-4 py-2.5 text-sm", status.phase === "Rejected" && "text-critical-ink")}>
          {status.phase === "Progressing" ? `Waiting: ${status.message}` : sentence(status.message)}
        </p>
      )}
      {running && <Progress spec={spec} status={status} />}
      {contested && !!spec.gates?.length && (
        <Section
          title="Gates"
          detail={analysis && `${count(analysis.runs)} runs of the new revision, ${count(analysis.stableRuns)} of the stable one`}
        >
          <Table aria-label="Gates">
            <THead>
              <tr>
                <TH>Gate</TH>
                <TH>Result</TH>
                <TH className="text-right">New</TH>
                <TH className="text-right">Stable</TH>
                <TH className="text-right">Limit</TH>
                <TH>Detail</TH>
              </tr>
            </THead>
            <TBody>
              {gateRows(spec.gates, analysis?.gates).map(({ gate, status: s }) => (
                <TR key={gate.name}>
                  <TD>
                    {gate.name}
                    <div className="text-xs text-muted">{gate.measure === "Score" ? `Score ${gate.score}` : measureLabel[gate.measure]}</div>
                  </TD>
                  <TD>
                    <GateBadge result={s.result} />
                  </TD>
                  <TD className="text-right tabular">{gateValue(gate.measure, s.value)}</TD>
                  <TD className="text-right tabular">{gateValue(gate.measure, s.stableValue)}</TD>
                  <TD className="text-right tabular">{gateValue(gate.measure, s.limit)}</TD>
                  <TD className="min-w-48 text-muted">{sentence(s.message ?? "")}</TD>
                </TR>
              ))}
            </TBody>
          </Table>
        </Section>
      )}
      {contested && current && stableRevision && <Changes from={stableRevision} to={current} />}
    </Card>
  );
}

function Headline({ status, stable }: { status: RolloutStatus; stable: string | undefined }) {
  const name = (n: string | undefined) => <span className="font-medium text-ink">{n}</span>;
  switch (status.phase) {
    case "Complete":
      return <>All work is done by revision {name(stable)}.</>;
    case "Replacing":
      return (
        <>
          Revision {name(stable)} replaces {name(status.replacedRevision)}.
        </>
      );
    case "Rejected":
      return (
        <>
          Revision {name(status.revision)} was rejected. The agent keeps running {name(stable)}.
        </>
      );
    default:
      return (
        <>
          Revision {name(status.revision)} takes over from {name(stable)}
          {status.startedAt && `, started ${age(status.startedAt)} ago`}.
        </>
      );
  }
}

function availableActions(status: RolloutStatus): RolloutAction[] {
  switch (status.phase) {
    case "Progressing":
    case "AwaitingPromotion":
      return ["reject", "promote"];
    case "Rejected":
      return ["retry", "promote"];
    default:
      return [];
  }
}

function Decisions({ agent, status, revision }: { agent: Agent; status: RolloutStatus; revision: string }) {
  const namespace = agent.metadata.namespace ?? "";
  const name = agent.metadata.name;
  const can = useCan({ verb: "patch", group: "kap.dev", resource: "agents", namespace, name });
  const action = useRolloutAction(namespace, name);
  const [open, setOpen] = useState<RolloutAction>();
  if (!can.data) return null;
  return (
    <>
      {availableActions(status).map((a) => {
        const t = actionText[a];
        return (
          <Button key={a} variant={a === "promote" && status.phase === "AwaitingPromotion" ? "primary" : "secondary"} onClick={() => setOpen(a)}>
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
          description={
            <>
              <span className="font-medium text-ink">{revision}</span>: {actionText[open].description}
            </>
          }
          confirmLabel={actionText[open].label}
          danger={actionText[open].danger}
          onConfirm={() => action.mutateAsync({ action: open, revision })}
        />
      )}
    </>
  );
}

function Section({ title, detail, children }: { title: string; detail?: ReactNode; children: ReactNode }) {
  return (
    <section aria-label={title} className="border-t border-line">
      <div className="flex flex-wrap items-baseline justify-between gap-x-4 px-4 pt-3 pb-2">
        <h3 className="text-sm font-medium">{title}</h3>
        {detail && <span className="text-xs text-muted">{detail}</span>}
      </div>
      {children}
    </section>
  );
}

/** The steps of a rollout, and the share of the work that each revision does now. */
function Progress({ spec, status }: { spec: RolloutSpec; status: RolloutStatus }) {
  const waiting = status.phase === "AwaitingPromotion";
  const weight = status.weight ?? 0;
  return (
    <div className="flex flex-col gap-4 p-4">
      <div>
        <div className="mb-1.5 flex justify-between gap-4 text-xs text-muted">
          <span>
            New revision <span className="font-medium text-ink tabular">{weight}%</span>
          </span>
          <span>
            Stable revision <span className="font-medium text-ink tabular">{100 - weight}%</span>
          </span>
        </div>
        <div role="img" aria-label={`The new revision does ${weight}% of the work`} className="flex h-2.5 gap-0.5 overflow-hidden rounded-full">
          <span className="bg-accent" style={{ width: `${weight}%` }} />
          <span className="flex-1 bg-line-strong/40" />
        </div>
      </div>
      <ol aria-label="Steps" className="flex flex-wrap gap-2">
        {(spec.steps ?? []).map((s, i) => {
          const n = i + 1;
          const active = !waiting && n === status.step;
          const needs = [s.minRuns && `${count(s.minRuns)} runs`, s.minDuration && `at least ${shortSpan(s.minDuration)}`].filter(Boolean);
          return (
            <Step
              key={n}
              done={waiting || n < (status.step ?? 0)}
              active={active}
              title={`${s.weight}%`}
              detail={active ? `for ${age(status.stepStartedAt)} so far` : needs.join(", ") || "when available"}
            />
          );
        })}
        <Step last active={waiting} title="100%" detail={spec.promotion === "Manual" ? "when promoted" : "automatically"} />
      </ol>
    </div>
  );
}

function Step({ done, active, title, detail, last }: { done?: boolean; active: boolean; title: string; detail: string; last?: boolean }) {
  return (
    <li aria-current={active ? "step" : undefined} className="flex items-center gap-2">
      <span className={cn("flex min-w-28 flex-col rounded-lg border px-3 py-2", active ? "border-accent bg-accent-soft" : "border-line")}>
        <span className={cn("inline-flex items-center gap-1.5 text-sm font-semibold tabular", !done && !active && "text-muted")}>
          {done && <Check className="size-3.5 text-good" aria-label="Completed" />}
          {title}
        </span>
        <span className={cn("text-xs", active ? "text-ink" : "text-muted")}>{detail}</span>
      </span>
      {!last && <ArrowRight className="size-4 shrink-0 text-muted" aria-hidden />}
    </li>
  );
}

/** Shortens a duration such as 30m0s to 30m. */
function shortSpan(d: string): string {
  return d.replace(/^(\d+h)0m0s$/, "$1").replace(/^((?:\d+h)?\d+m)0s$/, "$1");
}

/** The settings that differ between two revisions. */
export function Changes({ from, to }: { from: AgentRevision; to: AgentRevision }) {
  const changes = revisionChanges(from, to);
  return (
    <Section title="Changes" detail={changes.length === 1 ? "1 setting" : `${changes.length} settings`}>
      {changes.length === 0 ? (
        <p className="px-4 pb-4 text-sm text-muted">The settings are the same.</p>
      ) : (
        <Table aria-label="Changes" className="min-w-160 table-fixed">
          <THead>
            <tr>
              <TH className="w-1/3">Setting</TH>
              <TH>{from.metadata.name}</TH>
              <TH>{to.metadata.name}</TH>
            </tr>
          </THead>
          <TBody>
            {changes.map((c) => (
              <TR key={c.path} className="align-top">
                <TD className="font-mono text-xs break-words">{c.path}</TD>
                <TD>
                  <Value text={c.before} />
                </TD>
                <TD>
                  <Value text={c.after} />
                </TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
    </Section>
  );
}

function Value({ text }: { text: string | undefined }) {
  if (text === undefined) return <span className="text-muted">not set</span>;
  return (
    <span className="block max-h-40 overflow-y-auto font-mono text-xs break-words whitespace-pre-wrap">
      <AgentText>{text}</AgentText>
    </span>
  );
}
