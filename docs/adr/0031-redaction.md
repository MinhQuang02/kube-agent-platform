# 0031. Redact recorded content in the server

- Status: Accepted
- Date: 2027-01-02

## Context

Agents with `payloadCapture: Full` have their prompts, completions and arguments recorded.
These contain credentials, for example when a tool returns a configuration file, and
personal data. Everyone who may list the steps of a namespace can read them, and they are
kept as long as the steps. The API and the architecture described the recorded content as
redacted, but nothing removed anything from it.

## Decision

**The server redacts steps before it records them.** This covers the payloads, the
command lines of runtime events, and error messages, for the database, the audit chain and
all later recorders alike. Steps of running pods are redacted as soon as the server is
upgraded or the patterns change, without a restart of the pods.

**Credentials are always removed**: values whose field, setting, header or flag has the name
of a credential, and text in the formats of private keys, JSON Web Tokens, bearer tokens,
passwords in URLs and the keys of common providers.

**Operators add patterns** as RE2 regular expressions, for all agents in the Helm values and
for one agent in `spec.observability.redactPatterns`. RE2 takes linear time, so neither a
pattern nor a payload can occupy the server. The API server rejects invalid patterns.

**Content is not recorded if the patterns are not known**, because the agent does not exist
or its patterns cannot be compiled.

**A marker replaces what is removed.** The structure of payloads is kept, so readers see that
there was a value, and simulations of policies treat it as unknown.

## Consequences

- Secrets are still sent from the sidecar to the server, over TLS.
- The audit chain covers the redacted content. What was removed cannot be recovered.
- Steps that were recorded before are not changed, since the audit chain covers them. They
  expire with the retention period.
- Redaction takes about 1 ms for a payload of 64 KiB, the largest that is recorded.
- Harmless values with the name of a credential are removed as well.

## Alternatives considered

- **Redaction in the sidecar.** Secrets would not leave the pod, but running pods would keep
  the redaction of their sidecar's version until they restart.
- **Redaction when steps are read.** It could be undone for privileged users, but the
  database, its backups and the audit export would hold the secrets.
- **Detection of high entropy.** It finds unknown formats, and removes identifiers, hashes
  and encoded data that records are searched for.
