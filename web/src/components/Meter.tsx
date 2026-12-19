import { AlertTriangle, CheckCircle2, XCircle } from "lucide-react";
import { percent } from "@/lib/format";
import { cn } from "@/lib/utils";

/**
 * A single-value meter of consumption against a limit. The fill takes a status
 * color at the alert threshold and at exhaustion, always with an icon and the
 * percentage as text.
 */
export function Meter({
  used,
  limit,
  warnAt = 0.8,
  label,
}: {
  used: number;
  limit: number;
  warnAt?: number;
  label: string;
}) {
  const fraction = limit > 0 ? used / limit : 0;
  const status = fraction >= 1 ? "critical" : fraction >= warnAt ? "warning" : "good";
  const Icon = status === "critical" ? XCircle : status === "warning" ? AlertTriangle : CheckCircle2;
  return (
    <div className="flex min-w-40 items-center gap-2">
      <div
        role="meter"
        aria-label={label}
        aria-valuemin={0}
        aria-valuemax={limit}
        aria-valuenow={Math.min(used, limit)}
        className="h-2 flex-1 overflow-hidden rounded-full bg-raised"
      >
        <div
          className={cn(
            "h-full rounded-full",
            status === "critical" ? "bg-critical" : status === "warning" ? "bg-warning" : "bg-series-1",
          )}
          style={{ width: `${Math.min(fraction, 1) * 100}%` }}
        />
      </div>
      <span className="inline-flex w-16 items-center justify-end gap-1 text-xs tabular">
        {status !== "good" && <Icon className={cn("size-3.5", status === "critical" ? "text-critical" : "text-warning")} aria-hidden />}
        {percent(fraction)}
      </span>
    </div>
  );
}
