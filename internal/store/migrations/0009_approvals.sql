-- Tool calls held for the decision of a reviewer. request_key identifies the
-- held call (agent, run, tool and arguments), so that a retry of the same
-- call joins its pending request instead of creating another.
CREATE TABLE kap_approvals (
    namespace         text        NOT NULL,
    id                text        NOT NULL,
    agent             text        NOT NULL,
    run_id            text        NOT NULL DEFAULT '',
    pod               text        NOT NULL DEFAULT '',
    service_account   text        NOT NULL DEFAULT '',
    tool_server       text        NOT NULL,
    tool              text        NOT NULL,
    arguments         jsonb,
    arguments_omitted boolean     NOT NULL DEFAULT false,
    rules             jsonb       NOT NULL,
    request_key       bytea       NOT NULL,
    timeout_ms        bigint      NOT NULL,
    state             text        NOT NULL,
    created_at        timestamptz NOT NULL,
    expires_at        timestamptz NOT NULL,
    decided_at        timestamptz,
    reviewer          text        NOT NULL DEFAULT '',
    reason            text        NOT NULL DEFAULT '',
    used_at           timestamptz,
    PRIMARY KEY (namespace, id)
);

CREATE INDEX kap_approvals_by_key ON kap_approvals (request_key, created_at DESC);
CREATE INDEX kap_approvals_by_time ON kap_approvals (created_at DESC, namespace, id);
CREATE INDEX kap_approvals_by_namespace ON kap_approvals (namespace, created_at DESC, id);
CREATE INDEX kap_approvals_pending ON kap_approvals (expires_at) WHERE state = 'Pending';
