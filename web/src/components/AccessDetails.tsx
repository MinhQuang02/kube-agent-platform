import { AlertTriangle, CircleDashed, XCircle } from "lucide-react";
import { lazy, Suspense, type ComponentType } from "react";
import type { AgentAccess, Finding, Grant } from "@/api/types";
import { age, count, dateTime } from "@/lib/format";
import { Card, CardHeader } from "./ui/card";
import { Empty, Loading } from "./ui/state";
import { TBody, TD, TH, THead, TR, Table } from "./ui/table";

// The graph library is loaded with the first access graph shown.
const AccessGraph = lazy(() => import("./AccessGraph").then((m) => ({ default: m.AccessGraph })));

const findingStyle: Record<Finding["type"], { icon: ComponentType<{ className?: string }>; tone: string; label: string }> = {
  DeniedAccess: { icon: XCircle, tone: "text-critical", label: "Denied access" },
  BroadGrant: { icon: AlertTriangle, tone: "text-warning", label: "Broad grant" },
  UnusedGrant: { icon: CircleDashed, tone: "text-muted", label: "Unused grant" },
};

export function FindingLabel({ type }: { type: Finding["type"] }) {
  const s = findingStyle[type];
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <s.icon className={`size-3.5 ${s.tone}`} aria-hidden />
      {s.label}
    </span>
  );
}

/** Counts findings by type, for list columns. */
export function findingCounts(findings: Finding[] | undefined): Record<Finding["type"], number> {
  const c = { DeniedAccess: 0, BroadGrant: 0, UnusedGrant: 0 };
  for (const f of findings ?? []) c[f.type]++;
  return c;
}

export function AccessDetails({ access }: { access: AgentAccess }) {
  const recorded = access.observedSince !== undefined;
  return (
    <div className="flex flex-col gap-4">
      <Card>
        <CardHeader
          title="Access graph"
          description={
            recorded
              ? `Grants, secrets and service accounts, with the targets requested since ${dateTime(access.observedSince)}.`
              : "Grants, secrets and service accounts. Requests are not shown because recording is not configured."
          }
        />
        <div className="p-4">
          <Suspense fallback={<Loading label="Loading the graph" />}>
            <AccessGraph access={access} />
          </Suspense>
        </div>
      </Card>

      <Card>
        <CardHeader title="Findings" description="Grants to review: denied requests, broad grants and grants left unused." />
        {access.findings?.length ? (
          <Table>
            <THead>
              <tr>
                <TH>Finding</TH>
                <TH>Kind</TH>
                <TH>Target</TH>
                <TH>Details</TH>
              </tr>
            </THead>
            <TBody>
              {access.findings.map((f) => (
                <TR key={`${f.type}|${f.kind}|${f.target}`}>
                  <TD>
                    <FindingLabel type={f.type} />
                  </TD>
                  <TD>{f.kind}</TD>
                  <TD className="font-mono text-xs break-all">{f.target}</TD>
                  <TD className="text-muted">{f.message}</TD>
                </TR>
              ))}
            </TBody>
          </Table>
        ) : (
          <Empty>No findings.</Empty>
        )}
      </Card>

      <Card>
        <CardHeader title="Grants" description="Models, tools, agents and egress hosts the agent may request, with the allowed requests each covered." />
        <GrantsTable access={access} recorded={recorded} />
      </Card>

      {recorded && (
        <Card>
          <CardHeader title="Observed requests" description="Every model, tool, agent and host the agent requested, with the grant that covers it." />
          {access.observed?.length ? (
            <Table>
              <THead>
                <tr>
                  <TH>Kind</TH>
                  <TH>Target</TH>
                  <TH>Grant</TH>
                  <TH className="text-right">Allowed</TH>
                  <TH className="text-right">Denied</TH>
                  <TH className="text-right">Last allowed</TH>
                  <TH className="text-right">Last denied</TH>
                </tr>
              </THead>
              <TBody>
                {access.observed.map((o) => (
                  <TR key={`${o.kind}|${o.target}`}>
                    <TD>{o.kind}</TD>
                    <TD className="font-mono text-xs break-all">{o.target}</TD>
                    <TD className="font-mono text-xs">{o.grant ?? <span className="text-muted">none</span>}</TD>
                    <TD className="text-right tabular">{count(o.allowed)}</TD>
                    <TD className="text-right tabular">
                      <span className={o.denied > 0 ? "font-medium text-critical-ink" : ""}>{count(o.denied)}</span>
                    </TD>
                    <TD className="text-right text-muted tabular">{age(o.lastAllowed)}</TD>
                    <TD className="text-right text-muted tabular">{age(o.lastDenied)}</TD>
                  </TR>
                ))}
              </TBody>
            </Table>
          ) : (
            <Empty>No requests recorded.</Empty>
          )}
        </Card>
      )}

      <Card>
        <CardHeader
          title="Secrets"
          description="Secrets the platform uses on the agent's behalf, and secrets the agent's pods can read."
        />
        {access.credentials?.length || access.secrets?.length ? (
          <Table>
            <THead>
              <tr>
                <TH>Secret</TH>
                <TH>Access</TH>
                <TH>Via</TH>
              </tr>
            </THead>
            <TBody>
              {(access.credentials ?? []).map((c) => (
                <TR key={`c|${c.secret}|${c.key}`}>
                  <TD className="font-mono text-xs">
                    {access.metadata.namespace}/{c.secret} <span className="text-muted">key {c.key}</span>
                  </TD>
                  <TD>used by the platform</TD>
                  <TD className="text-muted">{c.via}</TD>
                </TR>
              ))}
              {(access.secrets ?? []).map((s) => (
                <TR key={`s|${s.namespace}|${s.name}|${s.via}`}>
                  <TD className="font-mono text-xs">
                    {s.namespace || "*"}/{s.name}
                  </TD>
                  <TD>{s.verbs.join(", ")}</TD>
                  <TD className="text-muted">{s.via}</TD>
                </TR>
              ))}
            </TBody>
          </Table>
        ) : (
          <Empty>No secrets.</Empty>
        )}
      </Card>

      <Card>
        <CardHeader
          title="Kubernetes permissions"
          description={
            access.serviceAccounts?.length
              ? `RBAC rules of the service accounts ${access.serviceAccounts.join(", ")}.`
              : "RBAC rules of the agent's service accounts."
          }
        />
        {access.permissions?.length ? (
          <Table>
            <THead>
              <tr>
                <TH>Namespace</TH>
                <TH>Resources</TH>
                <TH>Verbs</TH>
                <TH>Via</TH>
              </tr>
            </THead>
            <TBody>
              {access.permissions.map((p) => (
                <TR key={`${p.namespace}|${p.via}|${(p.resources ?? p.nonResourceURLs ?? []).join(",")}|${p.verbs.join(",")}`}>
                  <TD>{p.namespace ?? <span className="text-muted">cluster-wide</span>}</TD>
                  <TD className="font-mono text-xs break-all">{permissionTarget(p)}</TD>
                  <TD className="font-mono text-xs">{p.verbs.join(", ")}</TD>
                  <TD className="text-muted">{p.via}</TD>
                </TR>
              ))}
            </TBody>
          </Table>
        ) : (
          <Empty>No permissions.</Empty>
        )}
      </Card>
    </div>
  );
}

function permissionTarget(p: NonNullable<AgentAccess["permissions"]>[number]): string {
  if (p.nonResourceURLs?.length) return p.nonResourceURLs.join(", ");
  const groups = (p.apiGroups ?? [""]).map((g) => g || "core");
  const resources = (p.resources ?? []).join(", ");
  const names = p.resourceNames?.length ? ` (${p.resourceNames.join(", ")})` : "";
  return `${resources}${names} [${groups.join(", ")}]`;
}

function GrantsTable({ access, recorded }: { access: AgentAccess; recorded: boolean }) {
  const rows: { kind: string; g: Grant }[] = [
    ...(access.models ?? []).map((g) => ({ kind: "Model", g })),
    ...(access.tools ?? []).map((g) => ({ kind: "Tool", g })),
    ...(access.agents ?? []).map((g) => ({ kind: "Agent", g })),
    ...(access.hosts ?? []).map((g) => ({ kind: "Host", g })),
  ];
  if (!rows.length) return <Empty>No grants.</Empty>;
  return (
    <Table>
      <THead>
        <tr>
          <TH>Kind</TH>
          <TH>Grant</TH>
          <TH>Endpoint</TH>
          {recorded && <TH className="text-right">Allowed</TH>}
          {recorded && <TH className="text-right">Last allowed</TH>}
        </tr>
      </THead>
      <TBody>
        {rows.map(({ kind, g }) => (
          <TR key={`${kind}|${g.grant}`}>
            <TD>{kind}</TD>
            <TD className="font-mono text-xs">{g.grant}</TD>
            <TD className="font-mono text-xs text-muted break-all">{g.endpoint ?? "-"}</TD>
            {recorded && <TD className="text-right tabular">{count(g.allowed)}</TD>}
            {recorded && <TD className="text-right text-muted tabular">{age(g.lastAllowed)}</TD>}
          </TR>
        ))}
      </TBody>
    </Table>
  );
}
