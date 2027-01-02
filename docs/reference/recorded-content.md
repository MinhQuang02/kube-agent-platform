# Recorded content

Every step is recorded with its metadata: the model, tool, agent or host, the decision, token
counts, cost, status and duration. This page describes what is recorded of the content of
requests and responses.

## Payload capture

`spec.observability.payloadCapture` of an Agent selects what its steps contain:

| Value | Recorded |
|---|---|
| `Metadata` (default) | No content. |
| `Full` | The request and the response of model calls, tool calls and agent calls, and the command lines of [runtime events](runtime-events.md). |

Payloads that exceed 64 KiB or are not JSON are not recorded. Everyone who may list the steps
of a namespace can read them, see the [threat model](../security/threat-model.md).

[Approvals](policy.md#approvals) record the arguments of the calls they hold regardless of
this setting and without redaction, since reviewers decide on them.

## Redaction

The server removes the following from payloads, command lines and error messages before it
records a step, and writes `[REDACTED]` in its place:

- **Values with the name of a credential.** The names end with `password`, `passwd`,
  `passphrase`, `pwd`, `secret`, `token`, `authorization`, `credential`, `credentials`,
  `cookie`, `apiKey`, `accessKey`, `privateKey` or `secretKey`, in any case and with any
  separators, such as `DB_PASSWORD` and `x-api-key`. This applies to fields of JSON and to
  everything within them, to JSON in strings, and in text to settings (`name=value`,
  `name: value`) and flags (`--name value`). Names of positions in lists, such as
  `nextPageToken`, are not affected.
- **Credentials in known formats**: private keys in PEM format, JSON Web Tokens, bearer
  tokens, passwords in URLs, and keys of AWS, GitHub, GitLab, Google, npm, Slack, Stripe and
  model providers.
- **The matches of configured patterns.**

Patterns are [RE2 regular expressions](https://github.com/google/re2/wiki/Syntax). Each is
applied to every string and number on its own. Patterns for all agents are set in the Helm
values:

```yaml
server:
  redactPatterns:
    - '\b[\w.+-]+@[\w-]+\.[\w.]+\b' # email addresses
    - '\b\d{3}-\d{2}-\d{4}\b' # social security numbers
```

Patterns for one agent are set in its specification. An Agent can have up to 16:

```yaml
apiVersion: kap.dev/v1beta1
kind: Agent
metadata:
  name: claims
spec:
  observability:
    payloadCapture: Full
    redactPatterns:
      - '\bPOL-\d{8}\b' # policy numbers
```

Patterns apply to the steps that the server receives after they are set, including those of
running pods. Steps that are already recorded do not change; they are deleted after
`server.retention`.

Redaction recognizes names and formats. It cannot recognize a secret or personal data that
has neither, such as a password in a sentence. Use `Metadata` for agents whose content must
not be recorded.
