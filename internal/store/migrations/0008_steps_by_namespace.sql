-- Lists the steps of a namespace, most recent first.
CREATE INDEX kap_steps_by_namespace ON kap_steps (namespace, time);
