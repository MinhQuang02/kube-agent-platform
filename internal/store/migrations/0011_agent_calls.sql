-- Calls between agents. origin identifies the run whose call started a run,
-- and the run at the start of the chain of calls.
ALTER TABLE kap_runs
    ADD COLUMN agent_calls bigint NOT NULL DEFAULT 0,
    ADD COLUMN origin jsonb;
ALTER TABLE kap_agent_hourly
    ADD COLUMN agent_calls bigint NOT NULL DEFAULT 0;

CREATE INDEX kap_runs_by_root ON kap_runs ((origin->'root'->>'run')) WHERE origin IS NOT NULL;
CREATE INDEX kap_runs_by_parent ON kap_runs ((origin->'parent'->>'run')) WHERE origin IS NOT NULL;
