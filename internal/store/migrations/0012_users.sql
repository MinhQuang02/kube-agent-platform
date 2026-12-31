-- Users on whose behalf runs were made: the issuer, subject and name in the
-- verified token of the request that started the run.
ALTER TABLE kap_runs ADD COLUMN run_user jsonb;
ALTER TABLE kap_approvals ADD COLUMN run_user jsonb;

CREATE INDEX kap_runs_by_user_subject ON kap_runs ((run_user->>'subject'), started_at DESC) WHERE run_user IS NOT NULL;
CREATE INDEX kap_runs_by_user_name ON kap_runs ((run_user->>'name'), started_at DESC) WHERE run_user IS NOT NULL;
