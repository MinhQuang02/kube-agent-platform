-- Daily use of models, tools and hosts by every agent, maintained when steps
-- are recorded. Denials count only requests denied by capabilities or
-- policies, not by limits, budgets or the agent's state.
CREATE TABLE kap_access_daily (
    namespace    text        NOT NULL,
    agent        text        NOT NULL,
    kind         text        NOT NULL,
    target       text        NOT NULL,
    day          date        NOT NULL,
    allowed      bigint      NOT NULL DEFAULT 0,
    denied       bigint      NOT NULL DEFAULT 0,
    last_allowed timestamptz,
    last_denied  timestamptz,
    PRIMARY KEY (namespace, agent, kind, target, day)
);

CREATE INDEX kap_access_daily_by_day ON kap_access_daily (day);

INSERT INTO kap_access_daily (namespace, agent, kind, target, day, allowed, denied, last_allowed, last_denied)
SELECT namespace, agent, access_kind, target, (time AT TIME ZONE 'UTC')::date,
    count(*) FILTER (WHERE allowed),
    count(*) FILTER (WHERE NOT allowed),
    max(time) FILTER (WHERE allowed),
    max(time) FILTER (WHERE NOT allowed)
FROM (
    SELECT namespace, agent, time, allowed,
        CASE kind WHEN 'ModelCall' THEN 'Model' WHEN 'ToolCall' THEN 'Tool' ELSE 'Host' END AS access_kind,
        CASE kind
            WHEN 'ModelCall' THEN (data->>'provider') || '/' || coalesce(data->>'model', '')
            WHEN 'ToolCall' THEN (data->>'server') || '/' || (data->>'tool')
            ELSE data->>'host'
        END AS target
    FROM kap_steps
    WHERE kind IN ('ModelCall', 'ToolCall', 'Egress')
      AND (allowed OR data->'decision'->>'source' IN ('Capability', 'Policy'))
      AND CASE kind
            WHEN 'ModelCall' THEN coalesce(data->>'provider', '') <> ''
            WHEN 'ToolCall' THEN coalesce(data->>'server', '') <> '' AND coalesce(data->>'tool', '') <> ''
            ELSE coalesce(data->>'host', '') <> ''
          END
) steps
GROUP BY namespace, agent, access_kind, target, (time AT TIME ZONE 'UTC')::date;
