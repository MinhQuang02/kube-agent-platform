import { AlertTriangle, ArrowDownRight, XCircle } from "lucide-react";
import { useBudgets } from "@/api/queries";
import type { AgentBudget } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { Meter } from "@/components/Meter";
import { PageHeader } from "@/components/PageHeader";
import { Card } from "@/components/ui/card";
import { Empty, QueryState } from "@/components/ui/state";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";
import { count, dateTime, dollars, moneyToMicros } from "@/lib/format";
import { selectorText } from "./PoliciesPage";

export function BudgetsPage() {
  const { namespace } = useNamespace();
  const budgets = useBudgets(namespace);
  return (
    <>
      <PageHeader
        title="Budgets"
        description="Spending limits on the model calls of the agents they select, reset at the start of each UTC period."
      />
      <Card>
        <QueryState query={budgets} empty={(l) => !l.items.length && <Empty art="budgets" hint="An AgentBudget limits what the agents it selects spend in a period.">No budgets.</Empty>}>
          {(list) => (
            <Table>
              <THead>
                <tr>
                  <TH>Budget</TH>
                  <TH>Selects</TH>
                  <TH>Period</TH>
                  <TH>Cost</TH>
                  <TH>Tokens</TH>
                  <TH>At the limit</TH>
                  <TH>Status</TH>
                </tr>
              </THead>
              <TBody>
                {list.items.map((b) => (
                  <BudgetRow key={`${b.metadata.namespace}/${b.metadata.name}`} budget={b} showNamespace={!namespace} />
                ))}
              </TBody>
            </Table>
          )}
        </QueryState>
      </Card>
    </>
  );
}

function BudgetRow({ budget: b, showNamespace }: { budget: AgentBudget; showNamespace: boolean }) {
  const perAgent = b.spec.scope === "PerAgent";
  const warnAt = Math.min(...(b.spec.alertThresholds?.length ? b.spec.alertThresholds : [80])) / 100;
  const usedCost = moneyToMicros(b.status?.usage?.cost);
  const usedTokens = b.status?.usage?.tokens ?? 0;
  const exhausted = b.status?.conditions?.find((c) => c.type === "Exhausted" && c.status === "True");
  return (
    <TR className="align-top">
      <TD>
        <div className="font-medium whitespace-nowrap">{b.metadata.name}</div>
        {showNamespace && <div className="text-xs text-muted">{b.metadata.namespace}</div>}
      </TD>
      <TD>
        <div className="font-mono text-xs">{selectorText(b.spec.agentSelector)}</div>
        <div className="text-xs text-muted">
          {b.status?.matchedAgents ?? 0} agents, {perAgent ? "limit per agent" : "shared limit"}
        </div>
      </TD>
      <TD>
        <div>{b.spec.period}</div>
        {b.status?.periodStart && <div className="text-xs text-muted">since {dateTime(b.status.periodStart)}</div>}
      </TD>
      <TD>
        <Usage
          used={usedCost}
          limit={b.spec.limit.cost !== undefined ? moneyToMicros(b.spec.limit.cost) : undefined}
          format={dollars}
          perAgent={perAgent}
          warnAt={warnAt}
          label={`Cost of ${b.metadata.name}`}
        />
      </TD>
      <TD>
        <Usage
          used={usedTokens}
          limit={b.spec.limit.tokens}
          format={count}
          perAgent={perAgent}
          warnAt={warnAt}
          label={`Tokens of ${b.metadata.name}`}
        />
      </TD>
      <TD>
        <Fallback budget={b} />
        <div>
          {b.spec.modelFallback && <span className="text-muted tabular">100%: </span>}
          {b.spec.onExhausted === "Alert" ? "Alert only" : "Block model calls"}
        </div>
      </TD>
      <TD>
        {exhausted ? (
          <span className="inline-flex items-center gap-1.5 text-sm">
            <XCircle className="size-3.5 shrink-0 text-critical" aria-hidden />
            Exhausted
          </span>
        ) : (
          <BudgetReady budget={b} />
        )}
      </TD>
    </TR>
  );
}

/** Lists the models that the budget replaces, and from which usage on. */
function Fallback({ budget }: { budget: AgentBudget }) {
  const f = budget.spec.modelFallback;
  if (!f) return null;
  return (
    <div className="mb-1">
      <span className="text-muted tabular">{f.atPercent ?? 80}%: </span>
      Replace models
      <ul className="mt-0.5 text-xs text-muted">
        {f.models.map((m, i) => (
          <li key={i} className="wrap-anywhere">
            <span className="font-mono">{m.replace?.length ? m.replace.join(", ") : "all others"}</span> with{" "}
            <span className="font-mono">
              {m.provider}/{m.with}
            </span>
          </li>
        ))}
      </ul>
    </div>
  );
}

function BudgetReady({ budget }: { budget: AgentBudget }) {
  const c = budget.status?.conditions?.find((x) => x.type === "Ready");
  const falling = budget.status?.conditions?.find((x) => x.type === "FallbackActive" && x.status === "True");
  const problem = c && c.status !== "True" ? c : undefined;
  if (!problem && !falling) return <span className="text-muted">Within limit</span>;
  return (
    <div className="flex flex-col gap-1 text-sm">
      {falling && (
        <span className="inline-flex items-center gap-1.5" title={falling.message}>
          <ArrowDownRight className="size-3.5 shrink-0 text-warning" aria-hidden />
          Replacing models
        </span>
      )}
      {problem && (
        <div>
          <span className="inline-flex items-center gap-1.5">
            <AlertTriangle className="size-3.5 shrink-0 text-warning" aria-hidden />
            {problem.reason ?? "Not ready"}
          </span>
          {problem.message && <div className="max-w-64 text-xs wrap-anywhere text-muted">{problem.message}</div>}
        </div>
      )}
    </div>
  );
}

function Usage({
  used,
  limit,
  format,
  perAgent,
  warnAt,
  label,
}: {
  used: number;
  limit: number | undefined;
  format: (n: number) => string;
  perAgent: boolean;
  warnAt: number;
  label: string;
}) {
  if (limit === undefined) {
    return <span className="text-muted tabular">{format(used)}, no limit</span>;
  }
  if (perAgent) {
    // Usage is reported for all selected agents combined, so it cannot be set against a per-agent limit.
    return (
      <div className="text-sm tabular">
        {format(used)} <span className="text-muted">combined</span>
        <div className="text-xs text-muted">limit {format(limit)} per agent</div>
      </div>
    );
  }
  return (
    <div className="flex flex-col gap-1">
      <Meter used={used} limit={limit} warnAt={warnAt} label={label} />
      <div className="text-xs text-muted tabular">
        {format(used)} of {format(limit)}
      </div>
    </div>
  );
}
