-- Evaluation scores of runs, by name: the value, comment and scorer of each,
-- and when it was recorded.
ALTER TABLE kap_runs ADD COLUMN scores jsonb;
