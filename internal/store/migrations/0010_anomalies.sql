-- Behavior of agents that deviates from their own recent history. subject is
-- the accessed target of a NewAccess and the metric of a RunOutlier.
CREATE TABLE kap_anomalies (
    namespace text        NOT NULL,
    id        text        NOT NULL,
    agent     text        NOT NULL,
    run_id    text        NOT NULL DEFAULT '',
    time      timestamptz NOT NULL,
    type      text        NOT NULL,
    subject   text        NOT NULL,
    data      jsonb       NOT NULL,
    PRIMARY KEY (namespace, id)
);

CREATE INDEX kap_anomalies_by_time ON kap_anomalies (time DESC, namespace, id);
CREATE INDEX kap_anomalies_by_namespace ON kap_anomalies (namespace, time DESC, id);
CREATE UNIQUE INDEX kap_anomalies_by_run ON kap_anomalies (namespace, agent, run_id, subject) WHERE type = 'RunOutlier';

-- Executed programs and accessed files are counted like models, tools and
-- hosts, so that new ones can be told from known ones.
INSERT INTO kap_access_daily (namespace, agent, kind, target, day, allowed, last_allowed)
SELECT namespace, agent, access_kind, target, (time AT TIME ZONE 'UTC')::date, count(*), max(time)
FROM (
    SELECT namespace, agent, time,
        CASE kind WHEN 'ProcessExec' THEN 'Program' ELSE 'File' END AS access_kind,
        CASE kind WHEN 'ProcessExec' THEN data->'process'->>'binary' ELSE data->>'path' END AS target
    FROM kap_steps
    WHERE kind IN ('ProcessExec', 'FileAccess') AND allowed
) events
WHERE coalesce(target, '') <> ''
GROUP BY namespace, agent, access_kind, target, (time AT TIME ZONE 'UTC')::date
ON CONFLICT DO NOTHING;
