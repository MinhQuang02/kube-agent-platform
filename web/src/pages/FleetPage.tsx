import { ArrowDown } from "lucide-react";
import { useMemo, useState } from "react";
import { useAgentSummaries } from "@/api/queries";
import type { AgentState, AgentSummary } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { StateBadge } from "@/components/badges";
import { AgentLink } from "@/components/links";
import { PageHeader } from "@/components/PageHeader";
import { StatTile } from "@/components/StatTile";
import { Card } from "@/components/ui/card";
import { Input, Select } from "@/components/ui/input";
import { Empty, QueryState } from "@/components/ui/state";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { age, count, dollars } from "@/lib/format";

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
  const [search, setSearch] = useState("");
  const [state, setState] = useState<AgentState | "">("");
  const [sort, setSort] = useState<SortKey>("name");

  const totals = useMemo(() => {
    const t = { runs: 0, denials: 0, cost: 0, tokens: 0, active: 0, suspended: 0, quarantined: 0 };
    for (const a of agents) {
      const d = a.last24Hours;
      t.runs += d?.runsEnded ?? 0;
      t.denials += d?.denials ?? 0;
      t.cost += d?.costMicros ?? 0;
      t.tokens += (d?.inputTokens ?? 0) + (d?.outputTokens ?? 0);
      if (a.state === "Suspended") t.suspended++;
      else if (a.state === "Quarantined") t.quarantined++;
      else t.active++;
    }
    return t;
  }, [agents]);

  const shown = useMemo(() => {
    const q = search.trim().toLowerCase();
    return agents
      .filter((a) => !state || a.state === state)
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

  return (
    <>
      <div className="mb-5 grid grid-cols-2 gap-3 lg:grid-cols-5">
        <StatTile
          label="Agents"
          value={count(agents.length)}
          detail={`${totals.active} active · ${totals.suspended} suspended · ${totals.quarantined} quarantined`}
        />
        <StatTile label="Runs, last 24 hours" value={recorded ? count(totals.runs) : "-"} />
        <StatTile label="Denied requests, last 24 hours" value={recorded ? count(totals.denials) : "-"} />
        <StatTile label="Tokens, last 24 hours" value={recorded ? count(totals.tokens) : "-"} />
        <StatTile label="Cost, last 24 hours" value={recorded ? dollars(totals.cost) : "-"} />
      </div>
      <Card>
        <div className="flex flex-wrap items-center gap-2 border-b border-line px-4 py-3">
          <Input
            type="search"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Filter by name, owner or namespace"
            aria-label="Filter agents"
            className="w-72"
          />
          <Select value={state} onChange={(e) => setState(e.target.value as AgentState | "")} aria-label="State">
            <option value="">All states</option>
            <option value="Active">Active</option>
            <option value="Suspended">Suspended</option>
            <option value="Quarantined">Quarantined</option>
          </Select>
          <span className="ml-auto text-xs text-muted">
            {shown.length} of {agents.length} agents
          </span>
        </div>
        {shown.length === 0 ? (
          <Empty>{agents.length === 0 ? "No agents found." : "No agents match the filter."}</Empty>
        ) : (
          <Table>
            <THead>
              <tr>
                <SortHeader label="Agent" k="name" sort={sort} onSort={setSort} />
                {showNamespace && <TH>Namespace</TH>}
                <TH>Owner</TH>
                <TH>Mode</TH>
                <TH>State</TH>
                <TH className="text-right">Pods</TH>
                <SortHeader label="Runs/24h" k="runs" sort={sort} onSort={setSort} right />
                <SortHeader label="Denials/24h" k="denials" sort={sort} onSort={setSort} right />
                <SortHeader label="Cost/24h" k="cost" sort={sort} onSort={setSort} right />
                <SortHeader label="Last activity" k="activity" sort={sort} onSort={setSort} right />
              </tr>
            </THead>
            <TBody>
              {shown.map((a) => (
                <TR key={`${a.metadata.namespace}/${a.metadata.name}`} className="hover:bg-raised/60">
                  <TD>
                    <AgentLink namespace={a.metadata.namespace ?? ""} name={a.metadata.name} />
                    {a.description && <div className="max-w-80 truncate text-xs text-muted">{a.description}</div>}
                  </TD>
                  {showNamespace && <TD className="text-muted">{a.metadata.namespace}</TD>}
                  <TD>{a.owner || <span className="text-muted">-</span>}</TD>
                  <TD>
                    {a.mode}
                    {a.workload === "Attached" && <span className="ml-1 text-xs text-muted">(attached)</span>}
                  </TD>
                  <TD>
                    <StateBadge state={a.state} />
                  </TD>
                  <TD className="text-right tabular">{a.pods}</TD>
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
