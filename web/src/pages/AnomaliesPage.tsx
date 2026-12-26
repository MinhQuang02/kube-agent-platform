import { useState } from "react";
import { useAnomalies } from "@/api/queries";
import type { AnomalyType } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { AnomaliesTable } from "@/components/AnomaliesTable";
import { PageHeader } from "@/components/PageHeader";
import { sinceOptions } from "@/components/StepFilters";
import { Card } from "@/components/ui/card";
import { Input, Select } from "@/components/ui/input";
import { QueryState } from "@/components/ui/state";
import { useDebounced } from "@/lib/useDebounced";

export function AnomaliesPage() {
  const { namespace } = useNamespace();
  const [agent, setAgent] = useState("");
  const [type, setType] = useState<AnomalyType | "">("");
  const [since, setSince] = useState("168h");
  const debouncedAgent = useDebounced(agent.trim());
  const anomalies = useAnomalies({
    namespace,
    agent: debouncedAgent || undefined,
    type: type || undefined,
    since: since || undefined,
  });
  return (
    <>
      <PageHeader
        title="Anomalies"
        description="Behavior that deviates from an agent's own recent history: the first use of a model, tool or host, and runs far above the agent's usual totals."
      />
      <Card>
        <div className="flex flex-wrap items-center gap-2 border-b border-line px-4 py-3">
          <Input value={agent} onChange={(e) => setAgent(e.target.value)} placeholder="Agent" aria-label="Agent" className="w-48" />
          <Select value={type} onChange={(e) => setType(e.target.value as AnomalyType | "")} aria-label="Type">
            <option value="">All types</option>
            <option value="NewAccess">New access</option>
            <option value="RunOutlier">Run outlier</option>
          </Select>
          <Select value={since} onChange={(e) => setSince(e.target.value)} aria-label="Time range">
            {sinceOptions.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </Select>
        </div>
        <QueryState query={anomalies}>{(list) => <AnomaliesTable anomalies={list.items} showNamespace={!namespace} />}</QueryState>
      </Card>
    </>
  );
}
