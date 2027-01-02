import { SegmentedFilter } from "@/components/Toolbar";
import { periods, type Period } from "@/lib/activity";

const options = (Object.keys(periods) as Period[]).map((value) => ({ value, label: periods[value].label }));

export function PeriodFilter({ value, onChange }: { value: Period; onChange: (period: Period) => void }) {
  return (
    <div>
      <SegmentedFilter label="Period" value={value} onChange={onChange} options={options} />
    </div>
  );
}
