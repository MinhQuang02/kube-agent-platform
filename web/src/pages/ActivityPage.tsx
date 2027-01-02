import { useMemo } from "react";
import { useAgentSummaries } from "@/api/queries";
import type { Activity, AgentSummary } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { ActivityCharts } from "@/components/ActivityCharts";
import { AgentLink } from "@/components/links";
import { PageHeader } from "@/components/PageHeader";
import { PeriodFilter } from "@/components/PeriodFilter";
import { Card, CardHeader } from "@/components/ui/card";
import { Empty, QueryState } from "@/components/ui/state";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import type { Period } from "@/lib/activity";
import { count, percent, roundDollars } from "@/lib/format";
import { usePeriod } from "@/lib/usePeriod";

const TOP = 10;

export function ActivityPage() {
  const { namespace } = useNamespace();
  const [period, setPeriod] = usePeriod();
  const summaries = useAgentSummaries(namespace);
  return (
    <>
      <PageHeader
        title="Activity"
        description={`What the agents in ${namespace ?? "all namespaces"} did and what it cost`}
        actions={<PeriodFilter value={period} onChange={setPeriod} />}
      />
      <div className="flex flex-col gap-4">
        <ActivityCharts namespace={namespace} period={period} />
        <Card>
          <CardHeader title="Agents with the highest cost" description={`Rolling totals of the ${totals[period].description}`} />
          <QueryState query={summaries}>
            {(list) => <TopAgents agents={list.items} period={period} showNamespace={!namespace} />}
          </QueryState>
        </Card>
      </div>
    </>
  );
}

const totals: Record<Period, { description: string; of: (a: AgentSummary) => Activity | undefined }> = {
  "24h": { description: "last 24 hours, including the current hour", of: (a) => a.last24Hours },
  "7d": { description: "last 7 days, including the current hour", of: (a) => a.last7Days },
  "30d": { description: "last 30 days, including the current hour", of: (a) => a.last30Days },
};

function TopAgents({ agents, period, showNamespace }: { agents: AgentSummary[]; period: Period; showNamespace: boolean }) {
  const { shown, cost, more } = useMemo(() => {
    const active = agents
      .flatMap((agent) => {
        const activity = totals[period].of(agent);
        return activity?.steps ? [{ agent, activity }] : [];
      })
      .sort((a, b) => b.activity.costMicros - a.activity.costMicros || b.activity.steps - a.activity.steps);
    return {
      shown: active.slice(0, TOP),
      cost: active.reduce((sum, a) => sum + a.activity.costMicros, 0),
      more: Math.max(active.length - TOP, 0),
    };
  }, [agents, period]);
  if (!shown.length) return <Empty art="records">No activity recorded in this period.</Empty>;
  return (
    <>
      <Table>
        <THead>
          <tr>
            <TH>Agent</TH>
            {showNamespace && <TH>Namespace</TH>}
            <TH className="text-right">Runs</TH>
            <TH className="text-right">Denied</TH>
            <TH className="text-right">Tokens</TH>
            <TH className="text-right">Cost</TH>
            <TH className="w-1/4">Share of cost</TH>
          </tr>
        </THead>
        <TBody>
          {shown.map(({ agent, activity }) => {
            const share = cost > 0 ? activity.costMicros / cost : 0;
            return (
              <TR key={`${agent.metadata.namespace}/${agent.metadata.name}`}>
                <TD>
                  <AgentLink namespace={agent.metadata.namespace ?? ""} name={agent.metadata.name} />
                </TD>
                {showNamespace && <TD className="whitespace-nowrap text-muted">{agent.metadata.namespace}</TD>}
                <TD className="text-right tabular">{count(activity.runsEnded)}</TD>
                <TD className={`text-right tabular ${activity.denials > 0 ? "font-medium text-critical-ink" : ""}`}>{count(activity.denials)}</TD>
                <TD className="text-right tabular">{count(activity.inputTokens + activity.outputTokens)}</TD>
                <TD className="text-right tabular">{roundDollars(activity.costMicros)}</TD>
                <TD>
                  <span className="flex min-w-32 items-center gap-2">
                    <span className="h-2 min-w-0.5 rounded-r-[4px] bg-accent" style={{ width: `calc((100% - 3rem) * ${share})` }} aria-hidden />
                    <span className="text-xs tabular">{percent(share)}</span>
                  </span>
                </TD>
              </TR>
            );
          })}
        </TBody>
      </Table>
      {more > 0 && <p className="border-t border-line px-4 py-2.5 text-xs text-muted">{more === 1 ? "1 more agent was" : `${count(more)} more agents were`} active in this period.</p>}
    </>
  );
}
