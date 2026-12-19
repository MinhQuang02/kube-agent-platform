-- Hourly activity of every agent, maintained when steps are recorded, so that
-- fleet summaries do not aggregate individual runs or steps.
CREATE TABLE kap_agent_hourly (
    namespace     text        NOT NULL,
    agent         text        NOT NULL,
    hour          timestamptz NOT NULL,
    runs_ended    bigint      NOT NULL DEFAULT 0,
    steps         bigint      NOT NULL DEFAULT 0,
    model_calls   bigint      NOT NULL DEFAULT 0,
    tool_calls    bigint      NOT NULL DEFAULT 0,
    egress        bigint      NOT NULL DEFAULT 0,
    denials       bigint      NOT NULL DEFAULT 0,
    input_tokens  bigint      NOT NULL DEFAULT 0,
    output_tokens bigint      NOT NULL DEFAULT 0,
    cost_micros   bigint      NOT NULL DEFAULT 0,
    last_step_at  timestamptz NOT NULL,
    PRIMARY KEY (namespace, agent, hour)
);

CREATE INDEX kap_agent_hourly_by_hour ON kap_agent_hourly (hour);

INSERT INTO kap_agent_hourly (namespace, agent, hour, runs_ended, steps, model_calls, tool_calls, egress, denials,
    input_tokens, output_tokens, cost_micros, last_step_at)
SELECT namespace, agent, date_trunc('hour', time, 'UTC'),
    count(*) FILTER (WHERE kind = 'RunEnded'),
    count(*) FILTER (WHERE kind <> 'RunEnded'),
    count(*) FILTER (WHERE kind = 'ModelCall'),
    count(*) FILTER (WHERE kind = 'ToolCall'),
    count(*) FILTER (WHERE kind = 'Egress'),
    count(*) FILTER (WHERE kind <> 'RunEnded' AND NOT allowed),
    coalesce(sum((data->'usage'->>'inputTokens')::bigint), 0),
    coalesce(sum((data->'usage'->>'outputTokens')::bigint), 0),
    coalesce(sum((data->'usage'->>'costMicros')::bigint), 0),
    max(time)
FROM kap_steps
GROUP BY namespace, agent, date_trunc('hour', time, 'UTC');
