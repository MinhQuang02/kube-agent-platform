-- One ledger per budget, subject and period. The subject is empty for budgets
-- shared by their agents and the agent's name for per-agent budgets.
CREATE TABLE kap_budget_ledgers (
    budget_uid      text        NOT NULL,
    subject         text        NOT NULL,
    period_start    timestamptz NOT NULL,
    namespace       text        NOT NULL,
    budget          text        NOT NULL,
    alerted_percent integer     NOT NULL DEFAULT 0,
    PRIMARY KEY (budget_uid, subject, period_start)
);

-- The consumption and allocation of each pod that holds a lease of a ledger.
-- Consumption only grows; allocations of expired leases no longer count.
CREATE TABLE kap_budget_holders (
    budget_uid       text        NOT NULL,
    subject          text        NOT NULL,
    period_start     timestamptz NOT NULL,
    holder           text        NOT NULL,
    agent            text        NOT NULL,
    consumed_cost    bigint      NOT NULL DEFAULT 0,
    consumed_tokens  bigint      NOT NULL DEFAULT 0,
    allocated_cost   bigint      NOT NULL DEFAULT 0,
    allocated_tokens bigint      NOT NULL DEFAULT 0,
    expires_at       timestamptz NOT NULL,
    PRIMARY KEY (budget_uid, subject, period_start, holder),
    FOREIGN KEY (budget_uid, subject, period_start) REFERENCES kap_budget_ledgers ON DELETE CASCADE
);
