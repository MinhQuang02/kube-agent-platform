-- Serves listing the runs of all namespaces, most recently started first.
CREATE INDEX kap_runs_by_start ON kap_runs (started_at DESC, namespace DESC, agent DESC, run_id DESC);

-- Serves reading a run by its ID without its agent.
CREATE INDEX kap_runs_by_id ON kap_runs (namespace, run_id);
