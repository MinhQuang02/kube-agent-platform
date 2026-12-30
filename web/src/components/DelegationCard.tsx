import { CornerDownRight } from "lucide-react";
import { useRunTree } from "@/api/queries";
import type { Run } from "@/api/types";
import { count, dollars, shortDuration } from "@/lib/format";
import { refKey, refOf, rootOf, runTreeRows } from "@/lib/runTree";
import { AgentLink, RunLink } from "./links";
import { runStatus } from "./RunsTable";
import { Card, CardHeader } from "./ui/card";
import { QueryState } from "./ui/state";
import { TBody, TD, TH, THead, TR, Table } from "./ui/table";

/** Shows the runs that a chain of calls between agents connects to a run. */
export function DelegationCard({ run }: { run: Run }) {
  const delegated = run.origin !== undefined || (run.summary.agentCalls ?? 0) > 0;
  const tree = useRunTree(run, delegated);
  if (!delegated) return null;
  const root = rootOf(run);
  return (
    <Card className="mb-5">
      <CardHeader
        title="Delegation"
        description="The runs connected by calls between agents, from the run that started the chain."
      />
      <QueryState query={tree}>
        {({ runs, partial, truncated }) => (
          <>
            <Table aria-label="Delegation">
              <THead>
                <tr>
                  <TH>Agent</TH>
                  <TH>Run</TH>
                  <TH>Status</TH>
                  <TH className="text-right">Steps</TH>
                  <TH className="text-right">Denials</TH>
                  <TH className="text-right">Tokens</TH>
                  <TH className="text-right">Cost</TH>
                  <TH className="text-right">Duration</TH>
                </tr>
              </THead>
              <TBody>
                {runTreeRows(root, runs).map(({ ref, depth, run: r }) => {
                  const current = refKey(ref) === refKey(refOf(run));
                  const status = r && runStatus(r);
                  return (
                    <TR key={refKey(ref)} aria-current={current || undefined} className={current ? "bg-raised" : undefined}>
                      <TD>
                        <span className="inline-flex items-center gap-1.5" style={{ paddingLeft: `${Math.max(0, depth - 1) * 1.25}rem` }}>
                          {depth > 0 && <CornerDownRight className="size-3.5 shrink-0 text-muted" aria-hidden />}
                          <AgentLink namespace={ref.namespace} name={ref.agent}>
                            {ref.namespace}/{ref.agent}
                          </AgentLink>
                        </span>
                      </TD>
                      <TD>{current ? <span className="font-mono text-xs">{ref.run}</span> : <RunLink {...ref} />}</TD>
                      {r && status ? (
                        <>
                          <TD className={status.label === "Ended" ? "text-muted" : undefined}>{status.label}</TD>
                          <TD className="text-right tabular">{count(r.summary.steps)}</TD>
                          <TD className="text-right tabular">
                            <span className={r.summary.denials > 0 ? "font-medium text-critical-ink" : ""}>{count(r.summary.denials)}</span>
                          </TD>
                          <TD className="text-right tabular">{count(r.summary.inputTokens + r.summary.outputTokens)}</TD>
                          <TD className="text-right tabular">{dollars(r.summary.costMicros)}</TD>
                          <TD className="text-right tabular">{shortDuration(Date.parse(status.end) - Date.parse(r.startedAt))}</TD>
                        </>
                      ) : (
                        <TD colSpan={6} className="text-muted">
                          Not readable with your permissions, or no longer recorded
                        </TD>
                      )}
                    </TR>
                  );
                })}
              </TBody>
            </Table>
            {(partial || truncated) && (
              <p className="border-t border-line px-4 py-2 text-xs text-muted">
                {partial && `Runs outside the ${partial} namespace may be missing: you cannot list the runs of all namespaces. `}
                {truncated && "Only the most recent runs are shown."}
              </p>
            )}
          </>
        )}
      </QueryState>
    </Card>
  );
}
