import type { Run } from "@/api/types";
import { age, count, dollars, shortDuration } from "@/lib/format";
import { AgentCell, RunLink } from "./links";
import { Empty } from "./ui/state";
import { TBody, TD, TH, THead, TR, Table } from "./ui/table";
import { UserName } from "./UserName";

export function runStatus(run: Run): { label: "Running" | "Ended"; end: string } {
  return run.endedAt ? { label: "Ended", end: run.endedAt } : { label: "Running", end: run.lastStepAt };
}

export function RunsTable({ runs, showAgent = true, showNamespace = false }: { runs: Run[]; showAgent?: boolean; showNamespace?: boolean }) {
  if (runs.length === 0) return <Empty art="records">No runs recorded.</Empty>;
  return (
    <Table>
      <THead>
        <tr>
          <TH>Run</TH>
          {showAgent && <TH>Agent</TH>}
          <TH className="text-right">Steps</TH>
          <TH className="text-right">Denials</TH>
          <TH className="text-right">Tokens</TH>
          <TH className="text-right">Cost</TH>
          <TH className="text-right">Duration</TH>
          <TH className="text-right">Started</TH>
        </tr>
      </THead>
      <TBody>
        {runs.map((r) => {
          const ns = r.metadata.namespace ?? "";
          const status = runStatus(r);
          const s = r.summary;
          return (
            <TR key={`${ns}/${r.metadata.name}`} className="hover:bg-raised/60">
              <TD>
                <RunLink namespace={ns} agent={r.agent} run={r.metadata.name} />
                <div className="max-w-72 truncate text-xs text-muted">
                  {status.label === "Running" ? (
                    <span className="inline-flex items-center gap-1.5 text-ink">
                      <span className="size-2 animate-pulse rounded-full bg-accent" aria-hidden />
                      Running
                    </span>
                  ) : (
                    "Ended"
                  )}
                  {r.user && (
                    <>
                      {" for "}
                      <UserName user={r.user} />
                    </>
                  )}
                </div>
              </TD>
              {showAgent && (
                <TD>
                  <AgentCell namespace={ns} name={r.agent} showNamespace={showNamespace} />
                </TD>
              )}
              <TD className="text-right tabular">{count(s.steps)}</TD>
              <TD className="text-right tabular">
                <span className={s.denials > 0 ? "font-medium text-critical-ink" : ""}>{count(s.denials)}</span>
              </TD>
              <TD className="text-right tabular">{count(s.inputTokens + s.outputTokens)}</TD>
              <TD className="text-right tabular">{dollars(s.costMicros)}</TD>
              <TD className="text-right tabular">{shortDuration(Date.parse(status.end) - Date.parse(r.startedAt))}</TD>
              <TD className="text-right text-muted tabular" title={r.startedAt}>
                {age(r.startedAt)}
              </TD>
            </TR>
          );
        })}
      </TBody>
    </Table>
  );
}
