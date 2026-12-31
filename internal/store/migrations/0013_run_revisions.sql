-- The revision of the agent that executed a run, and the run's calls that
-- failed: errors counts the allowed model, tool and agent calls that the
-- upstream did not serve, and tool_errors the tool calls whose result reports
-- an error.
ALTER TABLE kap_runs
    ADD COLUMN revision text NOT NULL DEFAULT '',
    ADD COLUMN errors bigint NOT NULL DEFAULT 0,
    ADD COLUMN tool_errors bigint NOT NULL DEFAULT 0;

CREATE INDEX kap_runs_by_revision ON kap_runs (namespace, agent, revision, started_at DESC) WHERE revision <> '';
