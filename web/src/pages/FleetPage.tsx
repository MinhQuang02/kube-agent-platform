import { Activity, ArrowDown, ArrowRight, Ban, Bot, CircleAlert, Coins, PlayCircle, Rocket, ShieldAlert, Sparkles, UserCheck } from "lucide-react";
import { useMemo, type ComponentType, type ReactNode } from "react";
import { Link } from "react-router";
import { useActivity, useAgentSummaries, useAnomalies, useApprovals, useCan } from "@/api/queries";
import type { AgentSummary } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { HealthBadge, RolloutBadge } from "@/components/badges";
import { AgentLink } from "@/components/links";
import { PageHeader } from "@/components/PageHeader";
import { StatTile } from "@/components/StatTile";
import { SearchInput, SegmentedFilter, Toolbar } from "@/components/Toolbar";
import { Card } from "@/components/ui/card";
import { Empty, QueryState } from "@/components/ui/state";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { age, count, dollars, listCount, roundDollars } from "@/lib/format";
import { agentHealth, type AgentHealth } from "@/lib/health";
import { useFilters } from "@/lib/useFilters";

const period = "last 24 hours";

const HEALTH: AgentHealth[] = ["Active", "NotReady", "Suspended", "Quarantined"];

type SortKey = "name" | "runs" | "denials" | "cost" | "activity";

const sorters: Record<SortKey, (a: AgentSummary, b: AgentSummary) => number> = {
  name: (a, b) =>
    (a.metadata.namespace ?? "").localeCompare(b.metadata.namespace ?? "") || a.metadata.name.localeCompare(b.metadata.name),
  runs: (a, b) => (b.last24Hours?.runsEnded ?? 0) - (a.last24Hours?.runsEnded ?? 0),
  denials: (a, b) => (b.last24Hours?.denials ?? 0) - (a.last24Hours?.denials ?? 0),
  cost: (a, b) => (b.last24Hours?.costMicros ?? 0) - (a.last24Hours?.costMicros ?? 0),
  activity: (a, b) => Date.parse(b.lastActivityTime ?? "0") - Date.parse(a.lastActivityTime ?? "0"),
};

export function FleetPage() {
  const { namespace } = useNamespace();
  const summaries = useAgentSummaries(namespace);
  return (
    <>
      <PageHeader
        title="Fleet"
        description={namespace ? `Agents in ${namespace}` : "Agents in all namespaces"}
      />
      <QueryState query={summaries}>{(list) => <Fleet agents={list.items} showNamespace={!namespace} />}</QueryState>
    </>
  );
}

function Fleet({ agents, showNamespace }: { agents: AgentSummary[]; showNamespace: boolean }) {
  const [filters, change] = useFilters({ search: "", state: "", sort: "name" });
  const { search } = filters;
  const state = HEALTH.find((h) => h === filters.state) ?? "";
  const sort = filters.sort in sorters ? (filters.sort as SortKey) : "name";
  const setState = (s: AgentHealth | "") => change({ state: s });
  const setSort = (k: SortKey) => change({ sort: k });

  const totals = useMemo(() => {
    const t = { runs: 0, denials: 0, cost: 0, tokens: 0, health: { Active: 0, NotReady: 0, Suspended: 0, Quarantined: 0 } };
    for (const a of agents) {
      const d = a.last24Hours;
      t.runs += d?.runsEnded ?? 0;
      t.denials += d?.denials ?? 0;
      t.cost += d?.costMicros ?? 0;
      t.tokens += (d?.inputTokens ?? 0) + (d?.outputTokens ?? 0);
      t.health[agentHealth(a)]++;
    }
    return t;
  }, [agents]);

  const shown = useMemo(() => {
    const q = search.trim().toLowerCase();
    return agents
      .filter((a) => !state || agentHealth(a) === state)
      .filter(
        (a) =>
          !q ||
          a.metadata.name.toLowerCase().includes(q) ||
          (a.owner ?? "").toLowerCase().includes(q) ||
          (a.metadata.namespace ?? "").toLowerCase().includes(q),
      )
      .sort(sorters[sort]);
  }, [agents, search, state, sort]);

  const recorded = agents.some((a) => a.last24Hours);
  const { namespace } = useNamespace();
  const hours = useActivity({ namespace, period: "24h" }).data?.buckets.map((b) => b.total);
  const { Active: active, NotReady: notReady, Suspended: suspended, Quarantined: quarantined } = totals.health;
  const states = [`${active} active`, `${suspended} suspended`, `${quarantined} quarantined`];
  if (notReady) states.splice(1, 0, `${notReady} not ready`);

  return (
    <>
      <Attention agents={agents} quarantined={quarantined} notReady={notReady} onShow={setState} />
      <div className="mb-6 grid grid-cols-2 gap-3 md:grid-cols-3 xl:grid-cols-5">
        <StatTile
          label="Agents"
          icon={Bot}
          className="col-span-2 md:col-span-1"
          value={count(agents.length)}
          detail={states.map((s) => s.replaceAll(" ", "\u00a0")).join(" · ")}
        />
        <StatTile label="Runs" detail={period} icon={PlayCircle} value={recorded ? count(totals.runs) : "-"} trend={hours?.map((h) => h.runsEnded)} />
        <StatTile label="Denied requests" detail={period} icon={Ban} tone={totals.denials > 0 ? "critical" : undefined} value={recorded ? count(totals.denials) : "-"} trend={hours?.map((h) => h.denials)} />
        <StatTile label="Tokens" detail={period} icon={Sparkles} value={recorded ? count(totals.tokens) : "-"} trend={hours?.map((h) => h.inputTokens + h.outputTokens)} />
        <StatTile label="Cost" detail={period} icon={Coins} value={recorded ? roundDollars(totals.cost) : "-"} trend={hours?.map((h) => h.costMicros)} />
      </div>
      <Card>
        <Toolbar summary={`${shown.length} of ${agents.length} agents, activity of the last 24 hours`}>
          <SearchInput
            type="search"
            value={search}
            onChange={(e) => change({ search: e.target.value })}
            placeholder="Filter by name, owner or namespace"
            aria-label="Filter agents"
            className="w-full sm:w-80"
          />
          <SegmentedFilter
            label="State"
            value={state}
            onChange={setState}
            options={[
              { value: "", label: "All", count: agents.length },
              { value: "Active", label: "Active", count: active },
              ...(notReady || state === "NotReady" ? [{ value: "NotReady" as const, label: "Not ready", count: notReady }] : []),
              { value: "Suspended", label: "Suspended", count: suspended },
              { value: "Quarantined", label: "Quarantined", count: quarantined },
            ]}
          />
        </Toolbar>
        {shown.length === 0 ? (
          agents.length === 0 ? (
            <Empty art="agents" hint="Agents appear here once an Agent resource is created, for a new workload or an existing one.">
              No agents found.
            </Empty>
          ) : (
            <Empty art="search">No agents match the filter.</Empty>
          )
        ) : (
          <Table>
            <THead>
              <tr>
                <SortHeader label="Agent" k="name" sort={sort} onSort={setSort} />
                {showNamespace && <TH>Namespace</TH>}
                <TH>Owner</TH>
                <TH>Mode</TH>
                <TH>State</TH>
                <SortHeader label="Runs" k="runs" sort={sort} onSort={setSort} right />
                <SortHeader label="Denials" k="denials" sort={sort} onSort={setSort} right />
                <SortHeader label="Cost" k="cost" sort={sort} onSort={setSort} right />
                <SortHeader label="Last activity" k="activity" sort={sort} onSort={setSort} right />
              </tr>
            </THead>
            <TBody>
              {shown.map((a) => (
                <TR key={`${a.metadata.namespace}/${a.metadata.name}`} className="relative hover:bg-raised/60">
                  <TD>
                    <AgentLink namespace={a.metadata.namespace ?? ""} name={a.metadata.name} stretched />
                    {a.description && <div className="max-w-[clamp(12rem,100vw-68rem,24rem)] truncate text-xs text-muted" title={a.description}>{a.description}</div>}
                  </TD>
                  {showNamespace && <TD className="whitespace-nowrap text-muted">{a.metadata.namespace}</TD>}
                  <TD>{a.owner || <span className="text-muted">-</span>}</TD>
                  <TD>
                    {a.mode}
                    <div className="text-xs whitespace-nowrap text-muted">
                      {a.pods === 1 ? "1 pod" : `${a.pods} pods`}
                      {a.workload === "Attached" && ", attached"}
                    </div>
                  </TD>
                  <TD>
                    <div className="flex flex-col items-start gap-1">
                      <HealthBadge agent={a} />
                      {a.rollout && a.rollout !== "Complete" && <RolloutBadge phase={a.rollout} />}
                    </div>
                  </TD>
                  <TD className="text-right tabular">{a.last24Hours ? count(a.last24Hours.runsEnded) : "-"}</TD>
                  <TD className="text-right tabular">
                    {a.last24Hours ? (
                      <span className={a.last24Hours.denials > 0 ? "font-medium text-critical-ink" : ""}>
                        {count(a.last24Hours.denials)}
                      </span>
                    ) : (
                      "-"
                    )}
                  </TD>
                  <TD className="text-right tabular">{a.last24Hours ? dollars(a.last24Hours.costMicros) : "-"}</TD>
                  <TD className="text-right text-muted tabular">{age(a.lastActivityTime)}</TD>
                </TR>
              ))}
            </TBody>
          </Table>
        )}
      </Card>
    </>
  );
}

/** Links to what awaits a person: held tool calls, new revisions, recent anomalies, and agents that are quarantined or not ready. */
function Attention({
  agents,
  quarantined,
  notReady,
  onShow,
}: {
  agents: AgentSummary[];
  quarantined: number;
  notReady: number;
  onShow: (health: AgentHealth) => void;
}) {
  const { namespace } = useNamespace();
  const can = useCan({ verb: "list", group: "records.kap.dev", resource: "approvals", namespace });
  const approvals = useApprovals(namespace, "Pending", undefined, can.data === true).data;
  const anomalies = useAnomalies({ namespace, since: "24h" }).data;
  const revisions = agents.filter((a) => a.rollout === "AwaitingPromotion");
  if (!approvals?.items.length && !anomalies?.items.length && !quarantined && !notReady && !revisions.length) return null;
  return (
    <section aria-label="Needs attention" className="mb-4 flex flex-wrap gap-3">
      {approvals && approvals.items.length > 0 && (
        <AttentionLink icon={UserCheck} to="/approvals">
          {approvals.items.length === 1 ? "1 tool call awaits approval" : `${listCount(approvals)} tool calls await approval`}
        </AttentionLink>
      )}
      {revisions.map((a) => (
        <AttentionLink
          key={`${a.metadata.namespace}/${a.metadata.name}`}
          icon={Rocket}
          to={`/agents/${a.metadata.namespace}/${a.metadata.name}?tab=revisions`}
        >
          The new revision of {a.metadata.name} awaits promotion
        </AttentionLink>
      ))}
      {anomalies && anomalies.items.length > 0 && (
        <AttentionLink icon={Activity} to="/anomalies?since=24h">
          {anomalies.items.length === 1 ? "1 anomaly" : `${listCount(anomalies)} anomalies`} in the last 24 hours
        </AttentionLink>
      )}
      {quarantined > 0 && (
        <button type="button" onClick={() => onShow("Quarantined")} className={attentionStyle}>
          <ShieldAlert className="size-4 shrink-0 text-critical" aria-hidden />
          {quarantined === 1 ? "1 agent is quarantined" : `${count(quarantined)} agents are quarantined`}
          <ArrowRight className="size-4 shrink-0 text-muted" aria-hidden />
        </button>
      )}
      {notReady > 0 && (
        <button type="button" onClick={() => onShow("NotReady")} className={attentionStyle}>
          <CircleAlert className="size-4 shrink-0 text-warning" aria-hidden />
          {notReady === 1 ? "1 agent is not ready" : `${count(notReady)} agents are not ready`}
          <ArrowRight className="size-4 shrink-0 text-muted" aria-hidden />
        </button>
      )}
    </section>
  );
}

const attentionStyle =
  "inline-flex items-center gap-2.5 rounded-xl border border-line bg-surface px-3.5 py-2.5 text-sm font-medium shadow-card hover:border-line-strong hover:bg-raised";

function AttentionLink({ icon: Icon, to, children }: { icon: ComponentType<{ className?: string }>; to: string; children: ReactNode }) {
  return (
    <Link to={to} className={attentionStyle}>
      <Icon className="size-4 shrink-0 text-warning" aria-hidden />
      {children}
      <ArrowRight className="size-4 shrink-0 text-muted" aria-hidden />
    </Link>
  );
}

function SortHeader({
  label,
  k,
  sort,
  onSort,
  right,
}: {
  label: string;
  k: SortKey;
  sort: SortKey;
  onSort: (k: SortKey) => void;
  right?: boolean;
}) {
  const active = sort === k;
  return (
    <TH className={right ? "text-right" : undefined} aria-sort={active ? (k === "name" ? "ascending" : "descending") : "none"}>
      <button
        type="button"
        onClick={() => onSort(k)}
        className={`inline-flex items-center gap-1 hover:text-ink ${active ? "text-ink" : ""}`}
      >
        {label}
        {active && <ArrowDown className="size-3" aria-hidden />}
      </button>
    </TH>
  );
}
