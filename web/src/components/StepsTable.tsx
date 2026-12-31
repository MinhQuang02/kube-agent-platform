import type { Step, StepObject } from "@/api/types";
import { age } from "@/lib/format";
import { deniedBy, stepDetails, stepTarget } from "@/lib/steps";
import { AgentText } from "./AgentText";
import { KindLabel, OutcomeBadge } from "./badges";
import { AgentCell, RunLink } from "./links";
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
          <TH>Step</TH>
          <TH>Decision</TH>
          {showAgent && <TH>Agent</TH>}
          <TH>Run and pod</TH>
        </tr>
      </THead>
      <TBody>
        {steps.map(({ metadata, step: s }) => (
          <TR key={`${s.namespace}/${metadata.name}`} className="align-top hover:bg-raised/60">
            <TD className="text-muted tabular" title={s.time}>
              {age(s.time)}
            </TD>
            <TD className="w-full min-w-56">
              <StepCell step={s} />
            </TD>
            <TD>
              <OutcomeBadge step={s} />
            </TD>
            {showAgent && (
              <TD>
                <AgentCell namespace={s.namespace} name={s.agent} showNamespace={showNamespace} />
              </TD>
            )}
            <TD>
              {s.runID ? <RunLink namespace={s.namespace} agent={s.agent} run={s.runID} /> : <span className="text-muted">-</span>}
              {s.pod && <div className="mt-0.5 font-mono text-xs whitespace-nowrap text-muted">{s.pod}</div>}
            </TD>
          </TR>
        ))}
      </TBody>
    </Table>
  );
}

/** Shows what a step did in two lines, with denials and approvals below them. */
function StepCell({ step: s }: { step: Step }) {
  const target = stepTarget(s);
  const details = stepDetails(s);
  const reason = deniedBy(s);
  // Reasons and approvals take more than the rest of the first line.
  const below = !!reason || !!s.approval;
  return (
    <>
      <div className="flex flex-wrap items-center gap-x-3">
        <KindLabel kind={s.kind} />
        {!below && details && <span className="text-xs text-muted">{details}</span>}
      </div>
      {target && <div className="font-mono text-xs leading-5 wrap-anywhere"><AgentText>{target}</AgentText></div>}
      {below && (
        <div className="text-xs wrap-anywhere text-muted">
          {details && <div>{details}</div>}
          {reason && <div>{reason}</div>}
        </div>
      )}
    </>
  );
}
