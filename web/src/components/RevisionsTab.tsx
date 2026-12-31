import { useState } from "react";
import { Link } from "react-router";
import { useAgentRevisions } from "@/api/queries";
import type { Agent, AgentRevision } from "@/api/types";
import { Changes, RolloutCard } from "@/components/RolloutCard";
import { Button } from "@/components/ui/button";
import { Card, CardHeader } from "@/components/ui/card";
import { Empty, QueryState } from "@/components/ui/state";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { age, sentence } from "@/lib/format";
import { revisionImages } from "@/lib/revisions";

/** The rollout of an agent and the history of its revisions. */
export function RevisionsTab({ agent }: { agent: Agent }) {
  const revisions = useAgentRevisions(agent.metadata.namespace ?? "", agent.metadata.name);
  return (
    <div className="flex flex-col gap-4">
      <RolloutCard agent={agent} revisions={revisions.data} />
      <QueryState query={revisions} empty={(l) => l.length === 0 && <Empty art="records">No revisions yet.</Empty>}>
        {(list) => <History agent={agent} revisions={list} />}
      </QueryState>
    </div>
  );
}

function History({ agent, revisions }: { agent: Agent; revisions: AgentRevision[] }) {
  const [compared, setCompared] = useState<string>();
  const stable = revisions.find((r) => r.metadata.name === agent.status?.stableRevision);
  const selected = revisions.find((r) => r.metadata.name === compared);
  return (
    <>
      <Card>
        <CardHeader title="Revisions" description="Every change of the pod template, runtime, grants or limits creates a revision." />
        <Table aria-label="Revisions">
          <THead>
            <tr>
              <TH>Revision</TH>
              <TH>State</TH>
              <TH>Images</TH>
              <TH className="text-right">Created</TH>
              <TH className="text-right">Promoted</TH>
              <TH>
                <span className="sr-only">Actions</span>
              </TH>
            </tr>
          </THead>
          <TBody>
            {revisions.map((r) => {
              const name = r.metadata.name;
              return (
                <TR key={name}>
                  <TD>
                    <Link
                      to={`?tab=runs&revision=${encodeURIComponent(name)}`}
                      title="Show the runs of this revision"
                      className="font-medium whitespace-nowrap text-link hover:underline"
                    >
                      {name}
                    </Link>
                  </TD>
                  <TD>
                    {r.status?.phase ?? "-"}
                    {r.status?.message && <div className="max-w-80 text-xs text-muted">{sentence(r.status.message)}</div>}
                  </TD>
                  <TD className="min-w-56 font-mono text-xs break-all">{revisionImages(r).join(", ") || "-"}</TD>
                  <TD className="text-right text-muted tabular">{age(r.metadata.creationTimestamp)}</TD>
                  <TD className="text-right text-muted tabular">{age(r.status?.promotedAt)}</TD>
                  <TD className="text-right">
                    {stable && r !== stable && (
                      <Button
                        size="sm"
                        aria-pressed={compared === name}
                        aria-label={`Compare ${name} with the stable revision`}
                        onClick={() => setCompared(compared === name ? undefined : name)}
                      >
                        Compare
                      </Button>
                    )}
                  </TD>
                </TR>
              );
            })}
          </TBody>
        </Table>
      </Card>
      {stable && selected && (
        <Card>
          <Changes from={stable} to={selected} />
        </Card>
      )}
    </>
  );
}
