import { Eye, FlaskConical, ShieldCheck } from "lucide-react";
import { Link, useParams } from "react-router";
import { useCan, usePolicies, usePolicy, useSteps } from "@/api/queries";
import type { AgentPolicy, Condition, LabelSelector, Step, StepObject } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { PageHeader } from "@/components/PageHeader";
import { StepsTable } from "@/components/StepsTable";
import { Button } from "@/components/ui/button";
import { Card, CardHeader } from "@/components/ui/card";
import { Empty, QueryState } from "@/components/ui/state";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { age } from "@/lib/format";
import { Conditions } from "./AgentPage";

export function ModeLabel({ mode }: { mode: AgentPolicy["spec"]["mode"] }) {
  return mode === "DryRun" ? (
    <span className="inline-flex items-center gap-1.5">
      <Eye className="size-3.5 text-muted" aria-hidden />
      Dry run
    </span>
  ) : (
    <span className="inline-flex items-center gap-1.5">
      <ShieldCheck className="size-3.5 text-good" aria-hidden />
      Enforce
    </span>
  );
}

/** Renders a label selector as kubectl does. An empty selector selects every agent. */
export function selectorText(s: LabelSelector | undefined): string {
  const parts = [
    ...Object.entries(s?.matchLabels ?? {}).map(([k, v]) => `${k}=${v}`),
    ...(s?.matchExpressions ?? []).map((e) => {
      switch (e.operator) {
        case "In":
          return `${e.key} in (${(e.values ?? []).join(",")})`;
        case "NotIn":
          return `${e.key} notin (${(e.values ?? []).join(",")})`;
        case "Exists":
          return e.key;
        case "DoesNotExist":
          return `!${e.key}`;
        default:
          return `${e.key} ${e.operator}`;
      }
    }),
  ];
  return parts.length ? parts.join(", ") : "all agents in the namespace";
}

function ready(conditions: Condition[] | undefined) {
  const c = conditions?.find((x) => x.type === "Ready");
  if (!c) return <span className="text-muted">-</span>;
  return c.status === "True" ? "Ready" : <span className="text-critical-ink">{c.reason ?? "Not ready"}</span>;
}

/** Links to the simulation of a policy, for users who may simulate. */
function SimulateLink({ to, namespace, children }: { to: string; namespace?: string; children: string }) {
  const can = useCan({ verb: "create", group: "records.kap.dev", resource: "policysimulations", namespace });
  if (!can.data) return null;
  return (
    <Button asChild>
      <Link to={to}>
        <FlaskConical aria-hidden />
        {children}
      </Link>
    </Button>
  );
}

export function PoliciesPage() {
  const { namespace } = useNamespace();
  const policies = usePolicies(namespace);
  return (
    <>
      <PageHeader
        title="Policies"
        description="Guardrails evaluated for every model call, tool call and egress connection of the agents they select."
        actions={
          <SimulateLink to="/policies/simulate" namespace={namespace}>
            Simulate a policy
          </SimulateLink>
        }
      />
      <Card>
        <QueryState query={policies} empty={(l) => !l.items.length && <Empty art="policies" hint="An AgentPolicy denies, audits or holds requests of the agents it selects.">No policies.</Empty>}>
          {(list) => (
            <Table>
              <THead>
                <tr>
                  <TH>Policy</TH>
                  {!namespace && <TH>Namespace</TH>}
                  <TH>Mode</TH>
                  <TH>Selects</TH>
                  <TH className="text-right">Rules</TH>
                  <TH className="text-right">Agents</TH>
                  <TH>Status</TH>
                  <TH className="text-right">Age</TH>
                </tr>
              </THead>
              <TBody>
                {list.items.map((p) => {
                  const ns = p.metadata.namespace ?? "";
                  return (
                    <TR key={`${ns}/${p.metadata.name}`} className="hover:bg-raised/60">
                      <TD>
                        <Link to={`/policies/${ns}/${p.metadata.name}`} className="font-medium text-link hover:underline">
                          {p.metadata.name}
                        </Link>
                      </TD>
                      {!namespace && <TD className="text-muted">{ns}</TD>}
                      <TD>
                        <ModeLabel mode={p.spec.mode} />
                      </TD>
                      <TD className="font-mono text-xs">{selectorText(p.spec.agentSelector)}</TD>
                      <TD className="text-right tabular">{p.spec.rules.length}</TD>
                      <TD className="text-right tabular">{p.status?.matchedAgents ?? 0}</TD>
                      <TD>{ready(p.status?.conditions)}</TD>
                      <TD className="text-right text-muted tabular">{age(p.metadata.creationTimestamp)}</TD>
                    </TR>
                  );
                })}
              </TBody>
            </Table>
          )}
        </QueryState>
      </Card>
    </>
  );
}

/** Reports whether a rule of a policy matched a step. */
export function matchesPolicy(s: Step, key: string): boolean {
  return s.decision.policy === key || (s.decision.matches ?? []).some((m) => m.Policy === key);
}

export function PolicyPage() {
  const { namespace = "", name = "" } = useParams();
  const policy = usePolicy(namespace, name);
  return (
    <>
      <PageHeader
        crumbs={[{ label: "Policies", to: "/policies" }]}
        title={name}
        description={namespace}
        actions={
          <SimulateLink to={`/policies/${namespace}/${name}/simulate`} namespace={namespace}>
            Simulate a change
          </SimulateLink>
        }
      />
      <QueryState query={policy}>{(p) => <PolicyDetails policy={p} />}</QueryState>
    </>
  );
}

function PolicyDetails({ policy }: { policy: AgentPolicy }) {
  const namespace = policy.metadata.namespace ?? "";
  const key = `${namespace}/${policy.metadata.name}`;
  // Steps cannot be selected by policy, so recent steps are filtered here.
  const steps = useSteps({ namespace, since: "168h", limit: 1000 });
  return (
    <div className="flex flex-col gap-4">
      <Card>
        <dl className="grid grid-cols-[minmax(6rem,10rem)_minmax(0,1fr)] gap-x-4 gap-y-2 p-4 text-sm">
          <dt className="text-muted">Mode</dt>
          <dd>
            <ModeLabel mode={policy.spec.mode} />
            {policy.spec.mode === "DryRun" && (
              <span className="ml-2 text-muted">Matches are recorded on the steps they apply to, but nothing is denied.</span>
            )}
          </dd>
          <dt className="text-muted">Selects</dt>
          <dd className="font-mono text-xs">{selectorText(policy.spec.agentSelector)}</dd>
          <dt className="text-muted">Matched agents</dt>
          <dd>{policy.status?.matchedAgents ?? 0}</dd>
        </dl>
      </Card>
      <Card>
        <CardHeader
          title="Rules"
          description="Every rule that matches a request is recorded on its step. A Deny rule denies the request, an Audit rule only records it. A condition that fails to evaluate counts as a match."
        />
        <Table>
          <THead>
            <tr>
              <TH>Rule</TH>
              <TH>Action</TH>
              <TH>Matches</TH>
              <TH>Condition</TH>
              <TH>Message</TH>
            </tr>
          </THead>
          <TBody>
            {policy.spec.rules.map((r) => (
              <TR key={r.name} className="align-top">
                <TD className="font-medium">{r.name}</TD>
                <TD>{r.action}</TD>
                <TD className="text-xs">
                  <RuleMatchText match={r.match} />
                </TD>
                <TD>
                  {r.when ? (
                    <pre className="max-w-xl overflow-x-auto rounded bg-raised px-2 py-1 font-mono text-xs whitespace-pre-wrap">{r.when}</pre>
                  ) : (
                    <span className="text-muted">always</span>
                  )}
                </TD>
                <TD className="text-muted">{r.message ?? "-"}</TD>
              </TR>
            ))}
          </TBody>
        </Table>
      </Card>
      <Card>
        <CardHeader
          title="Recent matches"
          description="Steps of the last 7 days that rules of the policy matched, among the 1,000 most recent steps of the namespace."
        />
        <QueryState query={steps}>
          {(list) => <MatchedSteps steps={list.items.filter((s) => matchesPolicy(s.step, key))} />}
        </QueryState>
      </Card>
      <Card>
        <CardHeader title="Conditions" />
        <Conditions conditions={policy.status?.conditions} />
      </Card>
    </div>
  );
}

function MatchedSteps({ steps }: { steps: StepObject[] }) {
  if (!steps.length) return <Empty>No recent step matched the policy.</Empty>;
  return <StepsTable steps={steps} />;
}

function RuleMatchText({ match }: { match: AgentPolicy["spec"]["rules"][number]["match"] }) {
  const rows = [
    ["Operations", match?.operations],
    ["Models", match?.models],
    ["Tools", match?.tools],
    ["Agents", match?.agents],
    ["Hosts", match?.hosts],
  ].filter((r): r is [string, string[]] => Array.isArray(r[1]) && r[1].length > 0);
  if (!rows.length) return <span className="text-muted">every request</span>;
  return (
    <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-2">
      {rows.map(([label, values]) => (
        <div key={label} className="contents">
          <dt className="text-muted">{label}</dt>
          <dd className="font-mono break-all">{values.join(", ")}</dd>
        </div>
      ))}
    </dl>
  );
}
