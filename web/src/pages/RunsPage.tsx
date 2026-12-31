import { useState } from "react";
import { useSearchParams } from "react-router";
import { useRuns } from "@/api/queries";
import { useNamespace } from "@/app/namespace";
import { PageHeader } from "@/components/PageHeader";
import { RunsTable } from "@/components/RunsTable";
import { sinceOptions } from "@/components/StepFilters";
import { SearchInput, Toolbar } from "@/components/Toolbar";
import { Card } from "@/components/ui/card";
import { Select } from "@/components/ui/input";
import { QueryState } from "@/components/ui/state";
import { useDebounced } from "@/lib/useDebounced";

export function RunsPage() {
  const { namespace } = useNamespace();
  const [agent, setAgent] = useState("");
  const [params, setParams] = useSearchParams();
  const user = params.get("user") ?? "";
  const [since, setSince] = useState("24h");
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
          <SearchInput value={agent} onChange={(e) => setAgent(e.target.value)} placeholder="Agent" aria-label="Agent" className="w-56" />
          <SearchInput
            value={user}
            onChange={(e) => setParams(e.target.value ? { user: e.target.value } : {}, { replace: true })}
            placeholder="User name or ID"
            aria-label="User"
            title="Matches the whole name or subject of the user"
            className="w-56"
          />
          <Select value={since} onChange={(e) => setSince(e.target.value)} aria-label="Time range">
            {sinceOptions.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </Select>
          {runs.data?.metadata.continue && (
            <span className="ml-auto text-xs text-muted">Showing the {runs.data.items.length} most recent runs</span>
          )}
        </Toolbar>
        <QueryState query={runs}>{(list) => <RunsTable runs={list.items} showNamespace={!namespace} />}</QueryState>
      </Card>
    </>
  );
}
