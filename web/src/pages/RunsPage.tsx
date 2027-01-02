import { useRuns } from "@/api/queries";
import { useNamespace } from "@/app/namespace";
import { LoadMore } from "@/components/LoadMore";
import { PageHeader } from "@/components/PageHeader";
import { RunsTable } from "@/components/RunsTable";
import { sinceOptions } from "@/components/StepFilters";
import { SearchInput, Toolbar } from "@/components/Toolbar";
import { Card } from "@/components/ui/card";
import { Select } from "@/components/ui/input";
import { QueryState } from "@/components/ui/state";
import { useDebounced } from "@/lib/useDebounced";
import { useFilters } from "@/lib/useFilters";

export function RunsPage() {
  const { namespace } = useNamespace();
  const [{ agent, user, since }, change] = useFilters({ agent: "", user: "", since: "24h" });
  const debouncedAgent = useDebounced(agent.trim());
  const debouncedUser = useDebounced(user.trim());
  const runs = useRuns({ namespace, agent: debouncedAgent || undefined, user: debouncedUser || undefined, since: since || undefined });
  return (
    <>
      <PageHeader
        title="Runs"
        description="Recorded executions of agents, most recently started first."
      />
      <Card>
        <Toolbar>
          <SearchInput value={agent} onChange={(e) => change({ agent: e.target.value })} placeholder="Agent" aria-label="Agent" className="w-56" />
          <SearchInput
            value={user}
            onChange={(e) => change({ user: e.target.value })}
            placeholder="User name or ID"
            aria-label="User"
            title="Matches the whole name or subject of the user"
            className="w-56"
          />
          <Select value={since} onChange={(e) => change({ since: e.target.value })} aria-label="Time range">
            {sinceOptions.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </Select>
        </Toolbar>
        <QueryState query={runs}>{(list) => <RunsTable runs={list.items} showNamespace={!namespace} />}</QueryState>
        <LoadMore list={runs} noun="runs" />
      </Card>
    </>
  );
}
