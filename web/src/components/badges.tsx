import {
  Bot,
  Ban,
  CheckCircle2,
  Eye,
  FileText,
  Flag,
  Globe,
  Network,
  PauseCircle,
  ShieldAlert,
  Sparkles,
  SquareTerminal,
  UserCheck,
  Wrench,
  XCircle,
} from "lucide-react";
import type { ComponentType, ReactNode } from "react";
import type { AgentState, Step, StepKind } from "@/api/types";
import { deniedBy, stepOutcome } from "@/lib/steps";
import { cn } from "@/lib/utils";

function Pill({ icon: Icon, tone, children }: { icon: ComponentType<{ className?: string }>; tone: string; children: ReactNode }) {
  return (
    <span className="inline-flex items-center gap-1.5 rounded-full border border-line px-2 py-0.5 text-xs font-medium whitespace-nowrap">
      <Icon className={cn("size-3.5", tone)} aria-hidden />
      {children}
    </span>
  );
}

const stateStyle: Record<AgentState, { icon: ComponentType<{ className?: string }>; tone: string }> = {
  Active: { icon: CheckCircle2, tone: "text-good" },
  Suspended: { icon: PauseCircle, tone: "text-warning" },
  Quarantined: { icon: ShieldAlert, tone: "text-critical" },
};

export function StateBadge({ state }: { state: AgentState }) {
  const s = stateStyle[state] ?? stateStyle.Active;
  return (
    <Pill icon={s.icon} tone={s.tone}>
      {state}
    </Pill>
  );
}

export function OutcomeBadge({ step }: { step: Step }) {
  const outcome = stepOutcome(step);
  switch (outcome) {
    case "allowed":
      return (
        <Pill icon={CheckCircle2} tone="text-good">
          allowed
        </Pill>
      );
    case "approved":
      return (
        <Pill icon={UserCheck} tone="text-good">
          approved
        </Pill>
      );
    case "denied":
      return (
        <span className="inline-flex flex-wrap items-center gap-1.5">
          <Pill icon={XCircle} tone="text-critical">
            denied
          </Pill>
          <span className="text-xs text-muted">{deniedBy(step)}</span>
        </span>
      );
    case "observed":
      return (
        <Pill icon={Eye} tone="text-muted">
          observed
        </Pill>
      );
    default:
      return <span className="text-xs text-muted">—</span>;
  }
}

export const kindIcons: Record<StepKind, ComponentType<{ className?: string }>> = {
  ModelCall: Sparkles,
  ToolCall: Wrench,
  AgentCall: Bot,
  Egress: Globe,
  RunEnded: Flag,
  ProcessExec: SquareTerminal,
  NetworkConnect: Network,
  FileAccess: FileText,
};

export function KindLabel({ kind }: { kind: StepKind }) {
  const Icon = kindIcons[kind] ?? Ban;
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <Icon className="size-3.5 text-muted" aria-hidden />
      {kind}
    </span>
  );
}
