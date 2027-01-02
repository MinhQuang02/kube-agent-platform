import { ChartColumn, Table2 } from "lucide-react";
import { useState, type ReactNode } from "react";
import { useActivity } from "@/api/queries";
import type { Activity } from "@/api/types";
import { ColumnChart, DataTable, type Column, type Series } from "@/components/ColumnChart";
import { Button } from "@/components/ui/button";
import { Card, CardBody, CardHeader } from "@/components/ui/card";
import { QueryState } from "@/components/ui/state";
import { assignSlots, periods, topNamespaces, totalActivity, type ActivityBucket, type Period } from "@/lib/activity";
import { axisDollars, costFormat, count, roundDollars } from "@/lib/format";

/** More namespaces than these share one color, because further hues are hard to tell apart. */
const SERIES_COLORS = ["var(--kap-series-1)", "var(--kap-series-2)", "var(--kap-series-3)", "var(--kap-series-4)"];
const OTHER_COLOR = "var(--kap-series-other)";

/** Charts of the cost, runs, tokens and denied requests of the fleet, a namespace or an agent. */
export function ActivityCharts({ namespace, agent, period }: { namespace?: string; agent?: string; period: Period }) {
  const activity = useActivity({ namespace, agent, period });
  return (
    <QueryState query={activity}>
      {(data) => (
        <div className={activity.isPlaceholderData ? "opacity-60 transition-opacity" : undefined}>
          {/* The data names its period, which lags behind the selection while it loads. */}
          <Charts buckets={data.buckets} period={data.period} byNamespace={!namespace} />
        </div>
      )}
    </QueryState>
  );
}

function Charts({ buckets, period, byNamespace }: { buckets: ActivityBucket[]; period: Period; byNamespace: boolean }) {
  const total = totalActivity(buckets);
  const columns = (values: (b: ActivityBucket) => number[]) => toColumns(buckets, period, values);
  const single = (name: string, value: (a: Activity) => number, color = SERIES_COLORS[0]!) => ({
    series: [{ name, color }],
    columns: columns((b) => [value(b.total)]),
  });
  const per = periods[period].interval === "Hour" ? "per hour" : "per day";
  return (
    <div className="grid gap-4 lg:grid-cols-3">
      <CostCard buckets={buckets} columns={columns} byNamespace={byNamespace} total={total.costMicros} per={per} />
      <ChartCard
        title="Runs"
        label={`Runs ${per}`}
        value={count(total.runsEnded)}
        detail={`${count(total.steps)} steps`}
        format={count}
        {...single("Runs", (a) => a.runsEnded)}
      />
      <ChartCard
        title="Tokens"
        label={`Tokens ${per}`}
        value={count(total.inputTokens + total.outputTokens)}
        detail={`${count(total.inputTokens)} in · ${count(total.outputTokens)} out`}
        format={count}
        {...single("Tokens", (a) => a.inputTokens + a.outputTokens)}
      />
      <ChartCard
        title="Denied requests"
        label={`Denied requests ${per}`}
        value={count(total.denials)}
        detail={`of ${count(total.modelCalls + total.toolCalls + (total.agentCalls ?? 0) + total.egressConnections)} requests`}
        format={count}
        {...single("Denied requests", (a) => a.denials, "var(--kap-critical)")}
      />
    </div>
  );
}

function CostCard({
  buckets,
  columns,
  byNamespace,
  total,
  per,
}: {
  buckets: ActivityBucket[];
  columns: (values: (b: ActivityBucket) => number[]) => Column[];
  byNamespace: boolean;
  total: number;
  per: string;
}) {
  const [previous, setPrevious] = useState<readonly string[]>([]);
  const top = byNamespace ? topNamespaces(buckets, SERIES_COLORS.length) : [];
  const slots = assignSlots(previous, top);
  if (slots !== previous) setPrevious(slots);

  const cost = (b: ActivityBucket, namespace: string) => b.namespaces[namespace]?.costMicros ?? 0;
  const shown = slots.map((name, slot) => ({ name, color: SERIES_COLORS[slot]! })).filter((s) => top.includes(s.name));
  const other = (b: ActivityBucket) => b.total.costMicros - shown.reduce((sum, s) => sum + cost(b, s.name), 0);
  const withOther = buckets.some((b) => other(b) > 0);
  const stacked = shown.length > 1;
  const series: Series[] = stacked
    ? [...shown, ...(withOther ? [{ name: "Other namespaces", color: OTHER_COLOR }] : [])]
    : [{ name: "Cost", color: SERIES_COLORS[0]! }];
  return (
    <ChartCard
      className="lg:col-span-3"
      title="Cost"
      label={stacked ? `Cost ${per} by namespace` : `Cost ${per}`}
      value={roundDollars(total)}
      detail="of model calls"
      format={costFormat(Math.max(...buckets.map((b) => b.total.costMicros)))}
      formatAxis={axisDollars}
      series={series}
      columns={columns((b) => (stacked ? [...shown.map((s) => cost(b, s.name)), ...(withOther ? [other(b)] : [])] : [b.total.costMicros]))}
    />
  );
}

function ChartCard({
  title,
  label,
  value,
  detail,
  className,
  ...chart
}: {
  title: string;
  label: string;
  value: ReactNode;
  detail: ReactNode;
  series: Series[];
  columns: Column[];
  format: (v: number) => string;
  formatAxis?: (v: number) => string;
  className?: string;
}) {
  const [table, setTable] = useState(false);
  const Icon = table ? ChartColumn : Table2;
  return (
    <Card className={className}>
      <CardHeader
        title={label}
        className="border-b-0 pb-0"
        actions={
          <Button
            variant="ghost"
            size="icon"
            className="-my-1.5 -mr-2"
            onClick={() => setTable(!table)}
            aria-label={table ? `Show ${title.toLowerCase()} as a chart` : `Show ${title.toLowerCase()} as a table`}
            title={table ? "Show as a chart" : "Show as a table"}
          >
            <Icon aria-hidden />
          </Button>
        }
      />
      <div className="flex flex-wrap items-baseline gap-x-2 px-4">
        <span className="text-2xl font-semibold tracking-tight">{value}</span>
        <span className="text-xs text-muted">{detail}</span>
      </div>
      {table ? (
        <div className="mt-3 border-t border-line">
          <DataTable label={label} columnHeader="Time" {...chart} />
        </div>
      ) : (
        <CardBody>
          <ColumnChart label={label} {...chart} />
        </CardBody>
      )}
    </Card>
  );
}

const hour = new Intl.DateTimeFormat(undefined, { hour: "numeric" });
const dayAndTime = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
const weekday = new Intl.DateTimeFormat(undefined, { weekday: "short", day: "numeric" });
const day = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" });
const fullDay = new Intl.DateTimeFormat(undefined, { weekday: "short", month: "short", day: "numeric" });

function toColumns(buckets: ActivityBucket[], period: Period, values: (b: ActivityBucket) => number[]): Column[] {
  const last = buckets.length - 1;
  return buckets.map((b, i) => {
    const start = new Date(b.start);
    const tick = {
      "24h": start.getHours() % 6 === 0 && hour.format(start),
      "7d": weekday.format(start),
      "30d": (last - i) % 7 === 0 && day.format(start),
    }[period];
    return {
      key: b.start,
      label: period === "24h" ? dayAndTime.format(start) : fullDay.format(start),
      tick: tick || undefined,
      values: values(b),
      partial: i === last,
    };
  });
}
