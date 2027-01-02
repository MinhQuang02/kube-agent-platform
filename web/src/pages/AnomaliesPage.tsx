import { useAnomalies } from "@/api/queries";
import type { AnomalyType } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { AnomaliesTable } from "@/components/AnomaliesTable";
import { LoadMore } from "@/components/LoadMore";
import { PageHeader } from "@/components/PageHeader";
import { sinceOptions } from "@/components/StepFilters";
import { SearchInput, Toolbar } from "@/components/Toolbar";
import { Card } from "@/components/ui/card";
import { Select } from "@/components/ui/input";
import { QueryState } from "@/components/ui/state";
import { useDebounced } from "@/lib/useDebounced";
import { useFilters } from "@/lib/useFilters";

const types: { value: AnomalyType; label: string }[] = [
  { value: "NewAccess", label: "New access" },
  { value: "RunOutlier", label: "Run outlier" },
];

export function AnomaliesPage() {
  const { namespace } = useNamespace();
  const [{ agent, type, since }, change] = useFilters({ agent: "", type: "", since: "168h" });
  const debouncedAgent = useDebounced(agent.trim());
  const anomalies = useAnomalies({
    namespace,
    agent: debouncedAgent || undefined,
    type: types.find((t) => t.value === type)?.value,
    since: since || undefined,
  });
  return (
    <>
      <PageHeader
        title="Anomalies"
        description="Behavior that deviates from an agent's own recent history: the first use of a model, tool or host, and runs far above the agent's usual totals."
      />
      <Card>
        <Toolbar>
          <SearchInput value={agent} onChange={(e) => change({ agent: e.target.value })} placeholder="Agent" aria-label="Agent" className="w-56" />
          <Select value={type} onChange={(e) => change({ type: e.target.value })} aria-label="Type">
            <option value="">All types</option>
            {types.map((t) => (
              <option key={t.value} value={t.value}>
                {t.label}
              </option>
            ))}
          </Select>
          <Select value={since} onChange={(e) => change({ since: e.target.value })} aria-label="Time range">
            {sinceOptions.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </Select>
        </Toolbar>
        <QueryState query={anomalies}>{(list) => <AnomaliesTable anomalies={list.items} showNamespace={!namespace} />}</QueryState>
        <LoadMore list={anomalies} noun="anomalies" />
      </Card>
    </>
  );
}
