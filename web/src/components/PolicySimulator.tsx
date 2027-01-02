import { CheckCircle2, CircleHelp, FlaskConical, Info, UserCheck, XCircle } from "lucide-react";
import { useEffect, useRef, useState, type ComponentType, type FormEvent, type ReactNode } from "react";
import { errorMessage } from "@/api/client";
import { useSimulatePolicy } from "@/api/queries";
import type { AgentPolicy, PolicySimulationStatus, SimulatedOutcome, SimulationCounts } from "@/api/types";
import { AgentText } from "@/components/AgentText";
import { KindLabel } from "@/components/badges";
import { AgentCell, RunLink } from "@/components/links";
import { PeriodFilter } from "@/components/PeriodFilter";
import { StatTile } from "@/components/StatTile";
import { Button } from "@/components/ui/button";
import { Card, CardHeader } from "@/components/ui/card";
import { Textarea } from "@/components/ui/input";
import { Empty, Loading } from "@/components/ui/state";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import type { Period } from "@/lib/activity";
import { age, count, dateTime, percent } from "@/lib/format";
import { parsePolicyManifest, policyManifest } from "@/lib/manifest";
import { cn } from "@/lib/utils";

const durations: Record<Period, string> = { "24h": "24h", "7d": "168h", "30d": "720h" };

/** What a result was computed from. */
interface Input {
  manifest: string;
  period: Period;
  namespace: string;
}

/** Edits the manifest of a policy and shows what the policy would have done to past requests. */
export function PolicySimulator({ policy }: { policy: Pick<AgentPolicy, "metadata" | "spec"> }) {
  // The policy is the starting point only: the edited manifest is kept when it is read again.
  const [manifest, setManifest] = useState(() => policyManifest(policy));
  const [period, setPeriod] = useState<Period>("7d");
  const [invalid, setInvalid] = useState<string>();
  const [input, setInput] = useState<Input>();
  const simulation = useSimulatePolicy();
  // The result is below the manifest, which can fill the screen.
  const below = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (simulation.data) below.current?.scrollIntoView?.({ behavior: "smooth", block: "start" });
  }, [simulation.data]);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    try {
      const { namespace = policy.metadata.namespace ?? "default", name, spec } = parsePolicyManifest(manifest);
      setInvalid(undefined);
      setInput({ manifest, period, namespace });
      simulation.mutate({ namespace, name, spec, period: durations[period] });
    } catch (error) {
      setInvalid(errorMessage(error));
      simulation.reset();
    }
  };

  const problem = invalid ?? (simulation.error ? errorMessage(simulation.error) : undefined);
  const outdated = !!input && (input.manifest !== manifest || input.period !== period);
  return (
    <div className="flex flex-col gap-4">
      <form onSubmit={submit}>
        <Card>
          <CardHeader
            title="Manifest"
            description="Evaluated as if it were enforced, in place of the policy with its name."
            actions={
              <>
                <PeriodFilter value={period} onChange={setPeriod} />
                <Button type="submit" variant="primary" disabled={simulation.isPending}>
                  <FlaskConical aria-hidden />
                  {simulation.isPending ? "Simulating…" : "Simulate"}
                </Button>
              </>
            }
          />
          <Textarea
            aria-label="Manifest of the policy"
            value={manifest}
            onChange={(e) => setManifest(e.target.value)}
            rows={Math.min(Math.max(manifest.split("\n").length, 10), 20)}
            spellCheck={false}
            autoCapitalize="off"
            autoCorrect="off"
            wrap="off"
            className="block w-full resize-y rounded-none border-0 px-4 py-3 leading-5"
          />
          {problem && (
            <p
              role="alert"
              className={cn(
                "border-t border-line px-4 py-3 text-sm wrap-anywhere whitespace-pre-wrap text-critical-ink",
                // Errors of conditions point at a column.
                problem.includes("\n") && "font-mono text-xs leading-5",
              )}
            >
              {problem}
            </p>
          )}
        </Card>
      </form>
      {simulation.isPending && <Loading label="Evaluating recorded requests" />}
      {simulation.data && input && (
        <div ref={below} className="flex scroll-mt-4 flex-col gap-4">
          {outdated && (
            <Note>The policy or the period has changed since this result. Simulate again to update it.</Note>
          )}
          <Result result={simulation.data} namespace={input.namespace} />
        </div>
      )}
    </div>
  );
}

function Note({ children }: { children: ReactNode }) {
  return (
    <p role="status" className="flex items-start gap-2 rounded-xl border border-line bg-raised px-4 py-3 text-sm">
      <Info className="mt-0.5 size-4 shrink-0 text-muted" aria-hidden />
      <span>{children}</span>
    </p>
  );
}

const outcomes: Record<SimulatedOutcome, { label: string; icon: ComponentType<{ className?: string }>; tone: string }> = {
  Denied: { label: "Would be denied", icon: XCircle, tone: "text-critical" },
  Held: { label: "Would be held", icon: UserCheck, tone: "text-warning" },
  Allowed: { label: "Would be allowed", icon: CheckCircle2, tone: "text-good" },
  Undetermined: { label: "Undetermined", icon: CircleHelp, tone: "text-muted" },
};

function OutcomeLabel({ outcome }: { outcome: SimulatedOutcome }) {
  const { label, icon: Icon, tone } = outcomes[outcome];
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <Icon className={cn("size-3.5", tone)} aria-hidden />
      {label}
    </span>
  );
}

function plural(n: number, noun: string): string {
  return `${n.toLocaleString("en-US")} ${noun}${n === 1 ? "" : "s"}`;
}

function Result({ result: r, namespace }: { result: PolicySimulationStatus; namespace: string }) {
  if (!r.agents.length) {
    return (
      <Card>
        <Empty art="search" hint={`The agentSelector of the policy matches no agent in the namespace ${namespace}.`}>
          The policy selects no agent.
        </Empty>
      </Card>
    );
  }
  if (!r.evaluated) {
    return (
      <Card>
        <Empty art="search" hint="Select a longer period, or apply the policy in DryRun mode to observe it.">
          The selected agents made no request in this period.
        </Empty>
      </Card>
    );
  }
  const share = (n: number) => {
    if (!n) return "No request";
    return `${n / r.evaluated < 0.001 ? "Less than 0.1%" : percent(n / r.evaluated)} of requests`;
  };
  const changed = r.denied + r.held + r.allowed;
  return (
    <section aria-label="Result" className="flex flex-col gap-4">
      <p role="status" className="text-sm text-muted">
        <strong className="font-semibold text-ink">
          {changed ? `${plural(changed, "request")} would have had another outcome.` : "No request is known to have had another outcome."}
        </strong>{" "}
        {plural(r.evaluated, "request")} of {plural(r.agents.length, "agent")} since {dateTime(r.from)} evaluated.
        {r.truncated && " The period has more requests, of which only the latest were evaluated."}
      </p>
      <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
        <StatTile label="Would be denied" value={count(r.denied)} detail={share(r.denied)} icon={XCircle} tone={r.denied ? "critical" : undefined} />
        <StatTile label="Would be held for approval" value={count(r.held)} detail={share(r.held)} icon={UserCheck} />
        <StatTile label="Would be allowed" value={count(r.allowed)} detail={r.allowed ? "Were denied or held" : "No request"} icon={CheckCircle2} />
        <StatTile label="Undetermined" value={count(r.undetermined)} detail={share(r.undetermined)} icon={CircleHelp} />
      </div>
      {r.undetermined > 0 && (
        <Note>
          The outcome of {plural(r.undetermined, "request")} depends on values that were not recorded, such as the arguments of tool calls of agents
          without full payload capture, the groups of a user, or the totals of runs that started before the period.
        </Note>
      )}
      <Card>
        <CardHeader title="Rules" description="The requests that each rule matches, whether or not their outcome changes." />
        <Table>
          <THead>
            <tr>
              <TH className="w-full">Rule</TH>
              <TH>Action</TH>
              <TH className="text-right">Matched</TH>
              <TH className="text-right">Condition failed</TH>
              <TH className="text-right">Undetermined</TH>
            </tr>
          </THead>
          <TBody>
            {r.rules.map((rule) => (
              <TR key={rule.name}>
                <TD className="font-medium">{rule.name}</TD>
                <TD>{rule.action}</TD>
                <Count n={rule.matched} />
                <Count n={rule.failed} tone="text-critical-ink" />
                <Count n={rule.undetermined} />
              </TR>
            ))}
          </TBody>
        </Table>
      </Card>
      <Card>
        <CardHeader title="Agents" />
        <Table>
          <THead>
            <tr>
              <TH className="w-full">Agent</TH>
              <TH className="text-right">Requests</TH>
              <TH className="text-right">Denied</TH>
              <TH className="text-right">Held</TH>
              <TH className="text-right">Allowed</TH>
              <TH className="text-right">Undetermined</TH>
            </tr>
          </THead>
          <TBody>
            {[...r.agents].sort((a, b) => changes(b) - changes(a)).map((a) => (
              <TR key={a.name}>
                <TD>
                  <AgentCell namespace={namespace} name={a.name} />
                </TD>
                <Count n={a.evaluated} />
                <Count n={a.denied} tone="text-critical-ink" />
                <Count n={a.held} />
                <Count n={a.allowed} />
                <Count n={a.undetermined} />
              </TR>
            ))}
          </TBody>
        </Table>
      </Card>
      {r.examples.length > 0 && (
        <Card>
          <CardHeader title="Requests" description="The ten latest of each outcome." />
          <Table>
            <THead>
              <tr>
                <TH>Age</TH>
                <TH>Request</TH>
                <TH>Outcome</TH>
                <TH>Rule</TH>
                <TH>Agent and run</TH>
              </tr>
            </THead>
            <TBody>
              {r.examples.map((e) => (
                <TR key={e.step} className="align-top hover:bg-raised/60">
                  <TD className="text-muted tabular" title={e.time}>
                    {age(e.time)}
                  </TD>
                  <TD className="w-full min-w-56">
                    <KindLabel kind={e.kind} />
                    <div className="font-mono text-xs leading-5 wrap-anywhere">
                      <AgentText>{e.target}</AgentText>
                    </div>
                  </TD>
                  <TD>
                    <OutcomeLabel outcome={e.outcome} />
                  </TD>
                  <TD className="whitespace-nowrap">{e.rule ?? <span className="text-muted">-</span>}</TD>
                  <TD>
                    <AgentCell namespace={namespace} name={e.agent} />
                    {e.runID && <RunLink namespace={namespace} agent={e.agent} run={e.runID} />}
                  </TD>
                </TR>
              ))}
            </TBody>
          </Table>
        </Card>
      )}
    </section>
  );
}

/** Orders agents by the requests that a policy affects. */
function changes(c: SimulationCounts): number {
  return c.denied + c.held + c.allowed + c.undetermined;
}

function Count({ n, tone }: { n: number; tone?: string }) {
  return <TD className={cn("text-right tabular", n === 0 ? "text-muted" : tone)}>{n.toLocaleString("en-US")}</TD>;
}
