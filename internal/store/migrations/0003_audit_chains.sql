-- The head of each agent's audit chain.
CREATE TABLE kap_audit_chains (
    namespace  text        NOT NULL,
    agent      text        NOT NULL,
    seq        bigint      NOT NULL,
    hash       bytea       NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (namespace, agent)
);

-- One record per recorded step, in the order the steps were recorded. The
-- step itself stays in kap_steps; step_time and step_id locate it.
CREATE TABLE kap_audit_records (
    namespace text        NOT NULL,
    agent     text        NOT NULL,
    seq       bigint      NOT NULL,
    prev_hash bytea       NOT NULL,
    hash      bytea       NOT NULL,
    step_time timestamptz NOT NULL,
    step_id   text        NOT NULL,
    PRIMARY KEY (namespace, agent, seq)
);

CREATE TABLE kap_audit_checkpoints (
    namespace text        NOT NULL,
    agent     text        NOT NULL,
    seq       bigint      NOT NULL,
    hash      bytea       NOT NULL,
    time      timestamptz NOT NULL,
    key_id    text        NOT NULL,
    signature bytea       NOT NULL,
    PRIMARY KEY (namespace, agent, seq)
);
