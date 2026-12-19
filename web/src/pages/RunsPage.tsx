import { useState } from "react";
import { useRuns } from "@/api/queries";
import { useNamespace } from "@/app/namespace";
import { PageHeader } from "@/components/PageHeader";
import { RunsTable } from "@/components/RunsTable";
import { sinceOptions } from "@/components/StepFilters";
import { Card } from "@/components/ui/card";
import { Input, Select } from "@/components/ui/input";
import { QueryState } from "@/components/ui/state";
import { useDebounced } from "@/lib/useDebounced";

export function RunsPage() {
  const { namespace } = useNamespace();
  const [agent, setAgent] = useState("");
  const [since, setSince] = useState("24h");
  const debouncedAgent = useDebounced(agent.trim());
  const runs = useRuns({ namespace, agent: debouncedAgent || undefined, since: since || undefined });
  return (
    <>
      <PageHeader
        title="Runs"
        description="Recorded executions of agents, most recently started first."
      />
      <Card>
        <div className="flex flex-wrap items-center gap-2 border-b border-line px-4 py-3">
          <Input value={agent} onChange={(e) => setAgent(e.target.value)} placeholder="Agent" aria-label="Agent" className="w-48" />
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
        </div>
        <QueryState query={runs}>{(list) => <RunsTable runs={list.items} showNamespace={!namespace} />}</QueryState>
      </Card>
    </>
  );
}
