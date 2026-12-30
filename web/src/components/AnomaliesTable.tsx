import { Sparkle, TrendingUp } from "lucide-react";
import type { Anomaly } from "@/api/types";
import { age } from "@/lib/format";
import { AgentLink, RunLink } from "./links";
import { Empty } from "./ui/state";
import { TBody, TD, TH, THead, TR, Table } from "./ui/table";

const typeStyle = {
  NewAccess: { icon: Sparkle, label: "New access" },
  RunOutlier: { icon: TrendingUp, label: "Run outlier" },
} as const;

export function AnomalyType({ type }: { type: Anomaly["type"] }) {
  const { icon: Icon, label } = typeStyle[type];
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <Icon className="size-3.5 text-warning" aria-hidden />
      {label}
    </span>
  );
}

export function AnomaliesTable({
  anomalies,
  showAgent = true,
  showNamespace = false,
}: {
  anomalies: Anomaly[];
  showAgent?: boolean;
  showNamespace?: boolean;
}) {
  if (anomalies.length === 0) return <Empty art="anomalies">No anomalies match.</Empty>;
  return (
    <Table>
      <THead>
        <tr>
          <TH>Age</TH>
          {showNamespace && <TH>Namespace</TH>}
          {showAgent && <TH>Agent</TH>}
          <TH>Type</TH>
          <TH>Description</TH>
          <TH>Run</TH>
        </tr>
      </THead>
      <TBody>
        {anomalies.map((a) => (
          <TR key={`${a.metadata.namespace}/${a.metadata.name}`} className="align-top">
            <TD className="text-muted tabular" title={a.metadata.creationTimestamp}>
              {age(a.metadata.creationTimestamp)}
            </TD>
            {showNamespace && <TD className="text-muted">{a.metadata.namespace}</TD>}
            {showAgent && (
              <TD>
                <AgentLink namespace={a.metadata.namespace ?? ""} name={a.agent} />
              </TD>
            )}
            <TD>
              <AnomalyType type={a.type} />
            </TD>
            <TD className="max-w-2xl">{a.message}</TD>
            <TD>
              {a.run ? (
                <RunLink namespace={a.metadata.namespace ?? ""} agent={a.agent} run={a.run} />
              ) : (
                <span className="text-muted">-</span>
              )}
            </TD>
          </TR>
        ))}
      </TBody>
    </Table>
  );
}
