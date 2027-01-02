import { AlertTriangle, Ban, CheckCircle2, Clock, TimerOff, XCircle } from "lucide-react";
import { useState, type ComponentType } from "react";
import { Link } from "react-router";
import { useApprovals, useCan, useDecideApproval } from "@/api/queries";
import type { Approval, ApprovalState } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { AgentText } from "@/components/AgentText";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { LoadMore } from "@/components/LoadMore";
import { PageHeader } from "@/components/PageHeader";
import { AgentLink, RunLink } from "@/components/links";
import { ToolArguments } from "@/components/ToolArguments";
import { Toolbar } from "@/components/Toolbar";
import { UserName } from "@/components/UserName";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Select } from "@/components/ui/input";
import { Empty, QueryState } from "@/components/ui/state";
import { age, dateTime, timeUntil } from "@/lib/format";
import { useFilters } from "@/lib/useFilters";
import { cn } from "@/lib/utils";

const STATES: { value: ApprovalState | ""; label: string }[] = [
  { value: "Pending", label: "Pending" },
  { value: "", label: "All states" },
  { value: "Approved", label: "Approved" },
  { value: "Denied", label: "Denied" },
  { value: "Expired", label: "Expired" },
  { value: "Canceled", label: "Canceled" },
];

export function ApprovalsPage() {
  const { namespace } = useNamespace();
  const [filters, change] = useFilters({ state: "Pending" });
  const state = STATES.find((s) => s.value === filters.state)?.value ?? "Pending";
  const approvals = useApprovals(namespace, state);
  return (
    <>
      <PageHeader
        title="Approvals"
        description="Tool calls that RequireApproval rules hold until a reviewer approves or denies them."
      />
      <Card>
        <Toolbar>
          <Select value={state} onChange={(e) => change({ state: e.target.value })} aria-label="State">
            {STATES.map((s) => (
              <option key={s.label} value={s.value}>
                {s.label}
              </option>
            ))}
          </Select>
        </Toolbar>
        <QueryState
          query={approvals}
          empty={(l) =>
            !l.items.length && (
              <Empty art={state === "Pending" ? "approvals" : "search"}>{state === "Pending" ? "No tool calls are waiting for approval." : "No approvals match."}</Empty>
            )
          }
        >
          {(list) => (
            <ul aria-label="Approvals" className="divide-y divide-line">
              {list.items.map((a) => (
                <ApprovalItem key={`${a.metadata.namespace}/${a.metadata.name}`} approval={a} showNamespace={!namespace} />
              ))}
            </ul>
          )}
        </QueryState>
        <LoadMore list={approvals} noun="approvals" />
      </Card>
    </>
  );
}

function ApprovalItem({ approval: a, showNamespace }: { approval: Approval; showNamespace: boolean }) {
  const ns = a.metadata.namespace ?? "";
  const pending = a.status.state === "Pending";
  return (
    <li className="flex flex-col gap-3 p-4">
      <div className="flex flex-wrap items-start justify-between gap-x-6 gap-y-3">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <h2 className="font-mono text-sm font-semibold break-all">
              <AgentText>{`${a.spec.toolServer}/${a.spec.tool}`}</AgentText>
            </h2>
            <ApprovalStateBadge state={a.status.state} used={!!a.status.usedAt} />
          </div>
          <p className="mt-1 text-muted">
            <span title={dateTime(a.metadata.creationTimestamp)}>Requested {age(a.metadata.creationTimestamp)} ago</span> by{" "}
            <AgentLink namespace={ns} name={a.spec.agent} />
            {showNamespace && <> in {ns}</>}
            {a.spec.user && (
              <>
                {" "}
                on behalf of <UserName user={a.spec.user} />
              </>
            )}
            {a.spec.run && (
              <>
                , run <RunLink namespace={ns} agent={a.spec.agent} run={a.spec.run} />
              </>
            )}
          </p>
        </div>
        {pending && (
          <div className="flex flex-wrap items-center gap-3">
            <span className="text-xs text-muted tabular" title={dateTime(a.status.expiresAt)}>
              Expires in {timeUntil(a.status.expiresAt)}
            </span>
            <DecisionActions approval={a} />
          </div>
        )}
      </div>
      {a.spec.argumentsOmitted ? (
        <p className="flex items-center gap-2">
          <AlertTriangle className="size-4 shrink-0 text-warning" aria-hidden />
          The arguments are larger than 64 KiB and were not recorded, so they cannot be reviewed.
        </p>
      ) : (
        <ToolArguments value={a.spec.arguments ?? {}} />
      )}
      <ul className="flex flex-col gap-1 text-xs text-muted">
        {a.spec.rules.map((r) => (
          <li key={`${r.policy}/${r.rule}`}>
            {r.message && <span className="text-sm text-ink">{r.message} </span>}
            Held by{" "}
            <Link to={`/policies/${ns}/${r.policy}`} className="text-link hover:underline">
              {r.policy}/{r.rule}
            </Link>
            {r.reviewers?.length ? `, reviewed by ${r.reviewers.map((rv) => rv.name).join(", ")}` : ""}
          </li>
        ))}
      </ul>
      {!pending && <Decision approval={a} />}
    </li>
  );
}

/** Says how an approval ended, by whom and why. */
function Decision({ approval: { status: s } }: { approval: Approval }) {
  const facts = [
    s.reviewer ? `${s.state} by ${s.reviewer}` : s.state,
    s.decidedAt && dateTime(s.decidedAt),
    s.usedAt && `executed ${dateTime(s.usedAt)}`,
    s.state === "Approved" && !s.usedAt && "not executed",
  ].filter(Boolean);
  return (
    <p className="border-l-2 border-line-strong pl-3">
      {s.reason && <span className="block">{s.reason}</span>}
      <span className="text-xs text-muted">{facts.join(", ")}</span>
    </p>
  );
}

const stateStyle: Record<ApprovalState, { icon: ComponentType<{ className?: string }>; tone: string }> = {
  Pending: { icon: Clock, tone: "text-warning" },
  Approved: { icon: CheckCircle2, tone: "text-good" },
  Denied: { icon: XCircle, tone: "text-critical" },
  Expired: { icon: TimerOff, tone: "text-muted" },
  Canceled: { icon: Ban, tone: "text-muted" },
};

export function ApprovalStateBadge({ state, used }: { state: ApprovalState; used?: boolean }) {
  const s = stateStyle[state] ?? stateStyle.Pending;
  const Icon = s.icon;
  return (
    <span className="inline-flex items-center gap-1.5 rounded-full bg-raised px-2 py-0.5 text-xs font-medium whitespace-nowrap">
      <Icon className={cn("size-3.5", s.tone)} aria-hidden />
      {state}
      {used && <span className="font-normal text-muted">· executed</span>}
    </span>
  );
}

function DecisionActions({ approval: a }: { approval: Approval }) {
  const can = useCan({
    verb: "update",
    group: "records.kap.dev",
    resource: "approvals",
    subresource: "approval",
    namespace: a.metadata.namespace,
    name: a.metadata.name,
  });
  const decide = useDecideApproval();
  const [open, setOpen] = useState<"Approved" | "Denied" | null>(null);
  if (!can.data) return null;
  const call = `${a.spec.toolServer}/${a.spec.tool}`;
  return (
    <div className="flex gap-2">
      <Button variant="primary" onClick={() => setOpen("Approved")} aria-label={`Approve ${call} of ${a.spec.agent}`}>
        Approve
      </Button>
      <Button onClick={() => setOpen("Denied")} aria-label={`Deny ${call} of ${a.spec.agent}`}>
        Deny
      </Button>
      {open && (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setOpen(null)}
          title={open === "Approved" ? "Approve tool call" : "Deny tool call"}
          description={
            open === "Approved" ? (
              <>
                The agent <strong>{a.spec.agent}</strong> may execute <code>{call}</code> once, with the arguments shown.
              </>
            ) : (
              <>
                The agent <strong>{a.spec.agent}</strong> receives the reason as the result of <code>{call}</code>.
              </>
            )
          }
          confirmLabel={open === "Approved" ? "Approve" : "Deny"}
          danger={open === "Denied"}
          reason="Reason"
          onConfirm={(reason) => decide.mutateAsync({ approval: a, state: open, reason })}
        />
      )}
    </div>
  );
}
