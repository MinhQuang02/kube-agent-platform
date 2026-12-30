import type { ComponentType, ReactNode } from "react";
import { cn } from "@/lib/utils";

/** A headline number with its label and an optional secondary line. */
export function StatTile({
  label,
  value,
  detail,
  icon: Icon,
  tone,
  className,
}: {
  label: string;
  value: ReactNode;
  detail?: ReactNode;
  icon?: ComponentType<{ className?: string }>;
  tone?: "critical";
  className?: string;
}) {
  return (
    <div className={cn("rounded-xl border border-line bg-surface p-4 shadow-card", className)}>
      <div className="flex items-start justify-between gap-2">
        <div className="text-xs font-medium text-muted">{label}</div>
        {Icon && <Icon className="size-4 shrink-0 text-muted" aria-hidden />}
      </div>
      <div className={cn("mt-2 text-2xl leading-none font-semibold tracking-tight", tone === "critical" && "text-critical-ink")}>{value}</div>
      {detail && <div className="mt-2 text-xs text-muted">{detail}</div>}
    </div>
  );
}
