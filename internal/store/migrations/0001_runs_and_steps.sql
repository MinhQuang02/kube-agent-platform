CREATE TABLE kap_runs (
    namespace     text        NOT NULL,
    agent         text        NOT NULL,
    run_id        text        NOT NULL,
    mode          text        NOT NULL DEFAULT '',
    started_at    timestamptz NOT NULL,
    last_step_at  timestamptz NOT NULL,
    ended_at      timestamptz,
    steps         bigint      NOT NULL DEFAULT 0,
    model_calls   bigint      NOT NULL DEFAULT 0,
    tool_calls    bigint      NOT NULL DEFAULT 0,
    egress        bigint      NOT NULL DEFAULT 0,
    denials       bigint      NOT NULL DEFAULT 0,
    input_tokens  bigint      NOT NULL DEFAULT 0,
    output_tokens bigint      NOT NULL DEFAULT 0,
    cost_micros   bigint      NOT NULL DEFAULT 0,
    PRIMARY KEY (namespace, agent, run_id)
);

CREATE INDEX kap_runs_by_namespace ON kap_runs (namespace, started_at DESC, agent DESC, run_id DESC);
CREATE INDEX kap_runs_by_agent ON kap_runs (namespace, agent, started_at DESC, run_id DESC);
CREATE INDEX kap_runs_by_last_step ON kap_runs (last_step_at);

-- Steps are partitioned by day so that retention drops whole partitions.
CREATE TABLE kap_steps (
    time      timestamptz NOT NULL,
    id        text        NOT NULL,
    namespace text        NOT NULL,
    agent     text        NOT NULL,
    run_id    text        NOT NULL,
    kind      text        NOT NULL,
    allowed   boolean     NOT NULL,
    data      jsonb       NOT NULL,
    PRIMARY KEY (time, id)
) PARTITION BY RANGE (time);

CREATE INDEX kap_steps_by_run ON kap_steps (namespace, agent, run_id, time);
CREATE INDEX kap_steps_by_agent ON kap_steps (namespace, agent, time);
