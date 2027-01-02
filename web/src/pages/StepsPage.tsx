import { useSteps } from "@/api/queries";
import { useNamespace } from "@/app/namespace";
import { LoadMore } from "@/components/LoadMore";
import { PageHeader } from "@/components/PageHeader";
import { StepFilters, useStepFilter } from "@/components/StepFilters";
import { StepsTable } from "@/components/StepsTable";
import { Card } from "@/components/ui/card";
import { QueryState } from "@/components/ui/state";
import { useDebounced } from "@/lib/useDebounced";

export function StepsPage() {
  const { namespace } = useNamespace();
  const [filter, setFilter] = useStepFilter();
  const debounced = useDebounced(filter);
  const steps = useSteps({ ...debounced, namespace });
  return (
    <>
      <PageHeader
        title="Steps"
        description="Model calls, tool calls, egress connections and runtime events across runs, most recent first."
      />
      <Card>
        <div className="border-b border-line px-4 py-3">
          <StepFilters filter={filter} onChange={setFilter} />
        </div>
        <QueryState query={steps}>{(list) => <StepsTable steps={list.items} showNamespace={!namespace} />}</QueryState>
        <LoadMore list={steps} noun="steps" />
      </Card>
    </>
  );
}
