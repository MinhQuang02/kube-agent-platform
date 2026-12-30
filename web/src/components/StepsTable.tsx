import type { StepObject } from "@/api/types";
import { age } from "@/lib/format";
import { stepDetails, stepTarget } from "@/lib/steps";
import { KindLabel, OutcomeBadge } from "./badges";
import { AgentLink, RunLink } from "./links";
import { Empty } from "./ui/state";
import { TBody, TD, TH, THead, TR, Table } from "./ui/table";

export function StepsTable({
  steps,
  showAgent = true,
  showNamespace = false,
}: {
  steps: StepObject[];
  showAgent?: boolean;
  showNamespace?: boolean;
}) {
  if (steps.length === 0) return <Empty art="search">No steps match.</Empty>;
  return (
    <Table>
      <THead>
        <tr>
          <TH>Age</TH>
          {showNamespace && <TH>Namespace</TH>}
          {showAgent && <TH>Agent</TH>}
          <TH>Kind</TH>
          <TH>Target</TH>
          <TH>Decision</TH>
          <TH>Details</TH>
          <TH>Run</TH>
          <TH>Pod</TH>
        </tr>
      </THead>
      <TBody>
        {steps.map(({ metadata, step: s }) => (
          <TR key={`${s.namespace}/${metadata.name}`} className="align-top hover:bg-raised/60">
            <TD className="text-muted tabular" title={s.time}>
              {age(s.time)}
            </TD>
            {showNamespace && <TD className="text-muted">{s.namespace}</TD>}
            {showAgent && (
              <TD>
                <AgentLink namespace={s.namespace} name={s.agent} />
              </TD>
            )}
            <TD>
              <KindLabel kind={s.kind} />
            </TD>
            <TD className="max-w-80 font-mono text-xs break-all">{stepTarget(s) || "-"}</TD>
            <TD>
              <OutcomeBadge step={s} />
            </TD>
            <TD className="max-w-96 text-xs text-muted">{stepDetails(s)}</TD>
            <TD>{s.runID ? <RunLink namespace={s.namespace} agent={s.agent} run={s.runID} /> : <span className="text-muted">-</span>}</TD>
            <TD className="font-mono text-xs text-muted">{s.pod || "-"}</TD>
          </TR>
        ))}
      </TBody>
    </Table>
  );
}
