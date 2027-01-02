import { useState, type KeyboardEvent, type ReactNode } from "react";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { axisTicks } from "@/lib/activity";
import { cn } from "@/lib/utils";

export interface Series {
  name: string;
  /** A CSS color. */
  color: string;
}

export interface Column {
  key: number;
  /** Names the column in the tooltip and the table. */
  label: string;
  /** Names the column on the axis; most columns have none. */
  tick?: string;
  /** The value of each series. */
  values: number[];
  /** The interval has not ended, so its values still grow. */
  partial?: boolean;
}

interface ChartProps {
  /** What is charted, such as "Cost per hour". */
  label: string;
  series: Series[];
  columns: Column[];
  format: (value: number) => string;
  formatAxis?: (value: number) => string;
  className?: string;
}

const sum = (values: number[]) => values.reduce((a, b) => a + b, 0);

/**
 * Columns of one or more stacked series over time. The values of a column are shown on
 * hover and, with the arrow keys, on focus; DataTable shows all of them.
 */
export function ColumnChart({ label, series, columns, format, formatAxis = format, className }: ChartProps) {
  const [active, setActive] = useState<number>();
  const [focused, setFocused] = useState(false);
  const ticks = axisTicks(Math.max(...columns.map((c) => sum(c.values)), 0));
  const top = ticks[ticks.length - 1]!;
  const column = active === undefined ? undefined : columns[active];

  const onKeyDown = (e: KeyboardEvent) => {
    const last = columns.length - 1;
    const next = {
      ArrowLeft: Math.max((active ?? last + 1) - 1, 0),
      ArrowRight: Math.min((active ?? last - 1) + 1, last),
      Home: 0,
      End: last,
    }[e.key];
    if (next !== undefined) {
      e.preventDefault();
      setActive(next);
    } else if (e.key === "Escape") {
      setActive(undefined);
    }
  };

  return (
    <div className={cn("flex flex-col gap-3", className)}>
      {series.length > 1 && <Legend series={series} />}
      <div
        role="group"
        aria-label={`${label}. Use the arrow keys to read the values.`}
        tabIndex={0}
        onKeyDown={onKeyDown}
        onFocus={() => setFocused(true)}
        onBlur={() => {
          setFocused(false);
          setActive(undefined);
        }}
        className="flex rounded-md"
      >
        <div className="relative mr-2 h-40 shrink-0 text-right text-xs tabular text-muted" aria-hidden>
          {/* The widest label sets the width of the axis. */}
          <span className="invisible block h-0">{ticks.map(formatAxis).reduce((a, b) => (b.length > a.length ? b : a))}</span>
          {ticks.map((t) => (
            <span key={t} className="absolute right-0 translate-y-1/2 leading-none" style={{ bottom: `${(t / top) * 100}%` }}>
              {formatAxis(t)}
            </span>
          ))}
        </div>
        <div className="min-w-0 flex-1" aria-hidden>
          <div className="relative h-40">
            {ticks.map((t) => (
              <span
                key={t}
                className={cn("absolute inset-x-0 h-px", t === 0 ? "bg-line-strong/60" : "bg-line")}
                style={{ bottom: `${(t / top) * 100}%` }}
              />
            ))}
            <div className="absolute inset-0 flex" onPointerLeave={() => setActive(undefined)}>
              {columns.map((c, i) => (
                <div
                  key={c.key}
                  data-testid="column"
                  onPointerEnter={() => setActive(i)}
                  onPointerDown={() => setActive(i)}
                  className={cn("flex h-full min-w-0 flex-1 items-end justify-center px-px", i === active && "bg-ink/5")}
                >
                  <Stack column={c} series={series} top={top} />
                </div>
              ))}
            </div>
            {column && active !== undefined && (
              <div
                className={cn(
                  "pointer-events-none absolute top-0 z-10 w-max max-w-64 rounded-lg border border-line bg-surface px-3 py-2 text-xs shadow-pop",
                  active < columns.length / 2 ? "ml-4" : "-ml-4 -translate-x-full",
                )}
                style={{ left: `${((active + 0.5) / columns.length) * 100}%` }}
              >
                <Values column={column} series={series} format={format} />
              </div>
            )}
          </div>
          <div className="relative mt-1.5 h-4 text-xs text-muted">
            {columns.map(
              (c, i) =>
                c.tick && (
                  <span
                    key={c.key}
                    className="absolute -translate-x-1/2 leading-4 whitespace-nowrap"
                    style={{ left: `${((i + 0.5) / columns.length) * 100}%` }}
                  >
                    {c.tick}
                  </span>
                ),
            )}
          </div>
        </div>
      </div>
      <p className="sr-only" aria-live="polite">
        {focused && column && describe(column, series, format)}
      </p>
    </div>
  );
}

function Stack({ column, series, top }: { column: Column; series: Series[]; top: number }) {
  const total = sum(column.values);
  if (total <= 0) return null;
  return (
    <div
      className={cn("flex min-h-0.5 w-full max-w-6 flex-col-reverse gap-0.5 overflow-hidden rounded-t-[4px]", column.partial && "opacity-60")}
      style={{ height: `${(total / top) * 100}%` }}
    >
      {column.values.map((v, i) => v > 0 && <span key={series[i]!.name} style={{ flex: `${v} 1 0`, background: series[i]!.color }} />)}
    </div>
  );
}

function Values({ column, series, format }: { column: Column; series: Series[]; format: (v: number) => string }) {
  const rows = series.map((s, i) => ({ ...s, value: column.values[i]! })).filter((r) => r.value > 0);
  return (
    <>
      <div className="text-muted">
        {column.label}
        {column.partial && ", so far"}
      </div>
      <div className="mt-1 text-sm font-semibold">{format(sum(column.values))}</div>
      {series.length > 1 && rows.length > 0 && (
        <ul className="mt-1.5 flex flex-col gap-1">
          {rows.reverse().map((r) => (
            <li key={r.name} className="flex items-center gap-2">
              <span className="h-0.5 w-3 shrink-0 rounded-full" style={{ background: r.color }} />
              <span className="font-medium tabular">{format(r.value)}</span>
              <span className="min-w-0 truncate text-muted">{r.name}</span>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

function describe(column: Column, series: Series[], format: (v: number) => string): string {
  const parts = series.length > 1 ? series.flatMap((s, i) => (column.values[i]! > 0 ? [`${s.name} ${format(column.values[i]!)}`] : [])) : [];
  return [`${column.label}: ${format(sum(column.values))}`, ...parts].join(", ");
}

function Legend({ series }: { series: Series[] }) {
  return (
    <ul className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted">
      {series.map((s) => (
        <li key={s.name} className="flex min-w-0 items-center gap-1.5">
          <span className="size-2.5 shrink-0 rounded-[3px]" style={{ background: s.color }} aria-hidden />
          <span className="truncate">{s.name}</span>
        </li>
      ))}
    </ul>
  );
}

/** The values of a chart as a table, the latest first. */
export function DataTable({ label, series, columns, format, columnHeader }: ChartProps & { columnHeader: ReactNode }) {
  return (
    <div className="max-h-72 overflow-y-auto" role="region" aria-label={`Values of ${label}`} tabIndex={0}>
      <Table aria-label={label}>
        <THead>
          <tr>
            <TH>{columnHeader}</TH>
            {series.map((s) => (
              <TH key={s.name} className="text-right">
                {s.name}
              </TH>
            ))}
            {series.length > 1 && <TH className="text-right">Total</TH>}
          </tr>
        </THead>
        <TBody>
          {columns.toReversed().map((c) => (
            <TR key={c.key}>
              <TD className="py-1.5 whitespace-nowrap">
                {c.label}
                {c.partial && <span className="text-muted">, so far</span>}
              </TD>
              {c.values.map((v, i) => (
                <TD key={series[i]!.name} className="py-1.5 text-right tabular">
                  {format(v)}
                </TD>
              ))}
              {series.length > 1 && <TD className="py-1.5 text-right font-medium tabular">{format(sum(c.values))}</TD>}
            </TR>
          ))}
        </TBody>
      </Table>
    </div>
  );
}

/** A small trend without axes, next to a number that states the total. */
export function Sparkline({ values, tone }: { values: number[]; tone?: "critical" }) {
  const max = Math.max(...values, 0);
  return (
    <span className="flex h-6 items-end gap-px" aria-hidden data-testid="sparkline">
      {values.map((v, i) => (
        <span
          key={i}
          className={cn("min-w-0 flex-1 rounded-t-[1px]", v <= 0 ? "bg-line" : tone === "critical" ? "bg-critical/70" : "bg-accent/60")}
          style={{ height: v > 0 ? `max(2px, ${(v / max) * 100}%)` : "1px" }}
        />
      ))}
    </span>
  );
}
