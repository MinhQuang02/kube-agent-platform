-- Runtime events observed in agent containers are counted apart from the
-- governed requests of a run.
ALTER TABLE kap_runs ADD COLUMN runtime_events bigint NOT NULL DEFAULT 0;
