import type { StepFilter } from "@/api/queries";
import type { StepKind } from "@/api/types";
import { useFilters } from "@/lib/useFilters";
import { Checkbox, Input, Select } from "./ui/input";

const kinds: StepKind[] = ["ModelCall", "ToolCall", "AgentCall", "Egress", "RunEnded", "ProcessExec", "NetworkConnect", "FileAccess"];

export const sinceOptions = [
  { value: "", label: "Any time" },
  { value: "15m", label: "Last 15 minutes" },
  { value: "1h", label: "Last hour" },
  { value: "24h", label: "Last 24 hours" },
  { value: "168h", label: "Last 7 days" },
];

/** Keeps the filter of a list of steps in the URL. */
export function useStepFilter(): [StepFilter, (f: StepFilter) => void] {
  const [f, change] = useFilters({ agent: "", kind: "", run: "", pod: "", since: "24h", denied: "" });
  const filter: StepFilter = {
    agent: f.agent || undefined,
    kind: f.kind || undefined,
    run: f.run || undefined,
    pod: f.pod || undefined,
    since: f.since || undefined,
    denied: f.denied === "true" || undefined,
  };
  return [
    filter,
    (n) =>
      change({
        agent: n.agent ?? "",
        kind: n.kind ?? "",
        run: n.run ?? "",
        pod: n.pod ?? "",
        since: n.since ?? "",
        denied: n.denied ? "true" : "",
      }),
  ];
}

export function StepFilters({
  filter,
  onChange,
  agentField = true,
}: {
  filter: StepFilter;
  onChange: (f: StepFilter) => void;
  agentField?: boolean;
}) {
  const set = (patch: Partial<StepFilter>) => onChange({ ...filter, ...patch });
  return (
    <div className="flex flex-wrap items-center gap-2">
      {agentField && (
        <Input
          value={filter.agent ?? ""}
          onChange={(e) => set({ agent: e.target.value.trim() || undefined })}
          placeholder="Agent"
          aria-label="Agent"
          className="w-36"
        />
      )}
      <Select value={filter.kind ?? ""} onChange={(e) => set({ kind: e.target.value || undefined })} aria-label="Kind">
        <option value="">All kinds</option>
        {kinds.map((k) => (
          <option key={k} value={k}>
            {k}
          </option>
        ))}
      </Select>
      <Input
        value={filter.run ?? ""}
        onChange={(e) => set({ run: e.target.value.trim() || undefined })}
        placeholder="Run ID"
        aria-label="Run ID"
        className="w-36"
      />
      <Input
        value={filter.pod ?? ""}
        onChange={(e) => set({ pod: e.target.value.trim() || undefined })}
        placeholder="Pod"
        aria-label="Pod"
        className="w-36"
      />
      <Select value={filter.since ?? ""} onChange={(e) => set({ since: e.target.value || undefined })} aria-label="Time range">
        {sinceOptions.map((o) => (
          <option key={o.value} value={o.value}>
            {o.label}
          </option>
        ))}
      </Select>
      <Checkbox label="Denied only" checked={filter.denied ?? false} onChange={(e) => set({ denied: e.target.checked || undefined })} />
    </div>
  );
}
