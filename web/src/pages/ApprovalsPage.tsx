import { Ban, CheckCircle2, Clock, TimerOff, XCircle } from "lucide-react";
import { useState, type ComponentType } from "react";
import { useApprovals, useCan, useDecideApproval } from "@/api/queries";
import type { Approval, ApprovalState } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { PageHeader } from "@/components/PageHeader";
import { AgentLink, RunLink } from "@/components/links";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Label, Select } from "@/components/ui/input";
import { Empty, QueryState } from "@/components/ui/state";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { age, dateTime, timeUntil } from "@/lib/format";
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
  const [state, setState] = useState<ApprovalState | "">("Pending");
  const approvals = useApprovals(namespace, state);
  return (
    <>
      <PageHeader
        title="Approvals"
        description="Tool calls that RequireApproval rules hold until a reviewer approves or denies them."
      />
      <Card>
        <div className="flex items-end gap-3 border-b border-line px-4 py-3">
          <Label>
            State
            <Select value={state} onChange={(e) => setState(e.target.value as ApprovalState | "")} aria-label="State">
              {STATES.map((s) => (
                <option key={s.label} value={s.value}>
                  {s.label}
                </option>
              ))}
            </Select>
          </Label>
        </div>
        <QueryState
          query={approvals}
          empty={(l) =>
            !l.items.length && (
              <Empty>{state === "Pending" ? "No tool calls are waiting for approval." : "No approvals match."}</Empty>
            )
          }
        >
          {(list) => (
            <Table>
              <THead>
                <tr>
                  <TH>Requested</TH>
                  {!namespace && <TH>Namespace</TH>}
                  <TH>Agent</TH>
                  <TH>Tool call</TH>
                  <TH>Rules</TH>
                  <TH>State</TH>
                  <TH>Decision</TH>
                  <TH>
                    <span className="sr-only">Actions</span>
                  </TH>
                </tr>
              </THead>
              <TBody>
                {list.items.map((a) => (
                  <ApprovalRow key={`${a.metadata.namespace}/${a.metadata.name}`} approval={a} showNamespace={!namespace} />
                ))}
              </TBody>
            </Table>
          )}
        </QueryState>
      </Card>
    </>
  );
}

function ApprovalRow({ approval: a, showNamespace }: { approval: Approval; showNamespace: boolean }) {
  const ns = a.metadata.namespace ?? "";
  return (
    <TR className="align-top">
      <TD className="text-muted tabular" title={a.metadata.creationTimestamp}>
        {age(a.metadata.creationTimestamp)}
      </TD>
      {showNamespace && <TD className="text-muted">{ns}</TD>}
      <TD>
        <AgentLink namespace={ns} name={a.spec.agent} />
        {a.spec.run && (
          <div className="mt-0.5 text-xs text-muted">
            run <RunLink namespace={ns} agent={a.spec.agent} run={a.spec.run} />
          </div>
        )}
      </TD>
      <TD className="max-w-md">
        <div className="font-mono text-xs">
          {a.spec.toolServer}/{a.spec.tool}
        </div>
        <Arguments approval={a} />
      </TD>
      <TD className="max-w-xs text-xs">
        {a.spec.rules.map((r) => (
          <div key={`${r.policy}/${r.rule}`} className="mb-1">
            <div className="font-mono">
              {r.policy}/{r.rule}
            </div>
            {r.message && <div className="text-muted">{r.message}</div>}
            {r.reviewers?.length ? (
              <div className="text-muted">Reviewers: {r.reviewers.map((rv) => rv.name).join(", ")}</div>
            ) : null}
          </div>
        ))}
      </TD>
      <TD>
        <ApprovalStateBadge state={a.status.state} used={!!a.status.usedAt} />
      </TD>
      <TD className="max-w-xs text-xs">
        <DecisionText approval={a} />
      </TD>
      <TD className="text-right">{a.status.state === "Pending" && <DecisionActions approval={a} />}</TD>
    </TR>
  );
}

function Arguments({ approval: a }: { approval: Approval }) {
  if (a.spec.argumentsOmitted) {
    return <div className="mt-1 text-xs text-muted">Arguments larger than 64 KiB were not recorded.</div>;
  }
  if (a.spec.arguments === undefined || a.spec.arguments === null) {
    return <div className="mt-1 text-xs text-muted">No arguments.</div>;
  }
  const text = JSON.stringify(a.spec.arguments, null, 2);
  return (
    <pre className="mt-1 max-h-48 overflow-auto rounded border border-line bg-raised p-2 font-mono text-xs whitespace-pre-wrap break-all">
      {text}
    </pre>
  );
}

function DecisionText({ approval: a }: { approval: Approval }) {
  const s = a.status;
  if (s.state === "Pending") {
    return <span className="text-muted">Expires in {timeUntil(s.expiresAt)}</span>;
  }
  return (
    <div>
      {s.reviewer && <div>by {s.reviewer}</div>}
      {s.reason && <div className="text-muted">{s.reason}</div>}
      {s.decidedAt && <div className="text-muted">{dateTime(s.decidedAt)}</div>}
      {s.usedAt && <div className="text-muted">executed {dateTime(s.usedAt)}</div>}
    </div>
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
    <span className="inline-flex items-center gap-1.5 rounded-full border border-line px-2 py-0.5 text-xs font-medium whitespace-nowrap">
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
    <div className="flex justify-end gap-2">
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
