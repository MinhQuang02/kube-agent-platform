# Server API reference

The server serves the recorded runs and the audit chains of agents over HTTPS
at `https://kap-server.kap-system.svc`. Runs are recorded only if the server is
connected to a database; see [Recording runs](#recording-runs).

## Authentication and authorization

Requests carry a bearer token that the Kubernetes API server accepts, such as
a service account token or the token of a kubectl user:

```sh
TOKEN=$(kubectl create token my-service-account -n team-a)
```

The server authenticates the token with the TokenReview API and authorizes the
request against subresources of agents with the SubjectAccessReview API:

| Request | Required permission | Granted by |
|---|---|---|
| List the runs of a namespace | `list` on `agents/runs` in the namespace | `view`, `edit`, `admin` |
| Read a run | `get` on `agents/runs` for the run's agent | `view`, `edit`, `admin` |
| Export an audit chain | `get` on `agents/audit` for the agent | `edit`, `admin` |

To grant access to the runs of one agent only:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: triage-runs-reader
  namespace: team-a
rules:
  - apiGroups: ["kap.dev"]
    resources: ["agents/runs"]
    resourceNames: ["triage"]
    verbs: ["get"]
```

Authorization decisions are cached for ten seconds.

## Endpoints

### `GET /v1/namespaces/{namespace}/runs`

Lists runs, most recently started first.

| Query parameter | Description |
|---|---|
| `agent` | Only runs of this agent. |
| `since` | Only runs started after this time: an RFC 3339 timestamp, or a duration such as `24h` relative to now. |
| `limit` | Maximum number of runs, 1 to 1000. Defaults to 100. |
| `cursor` | The `next` value of the previous page. |

```json
{
  "runs": [
    {
      "namespace": "team-a",
      "agent": "triage",
      "id": "run-7f3a9c2e1b4d6a80",
      "mode": "Service",
      "startedAt": "2026-12-19T10:00:00Z",
      "lastStepAt": "2026-12-19T10:00:04Z",
      "endedAt": "2026-12-19T10:00:04Z",
      "steps": 3,
      "modelCalls": 2,
      "toolCalls": 1,
      "egressConnections": 0,
      "denials": 1,
      "inputTokens": 1840,
      "outputTokens": 212,
      "costMicros": 6310
    }
  ],
  "next": "eyJzIjoiMjAyNi0xMi0x..."
}
```

`costMicros` is the cost of the run's model calls in millionths of a US
dollar. `endedAt` is set once a sidecar reports the end of the run.

### `GET /v1/namespaces/{namespace}/agents/{agent}/runs/{run}`

Returns a run and its steps in the order they happened.

| Query parameter | Description |
|---|---|
| `limit` | Maximum number of steps, 1 to 1000. Defaults to 1000. |

```json
{
  "run": { "id": "run-7f3a9c2e1b4d6a80", "agent": "triage", "...": "..." },
  "steps": [
    {
      "id": "4b1e0c9a7d2f6e8a1c3b5d70",
      "time": "2026-12-19T10:00:00.120Z",
      "kind": "ModelCall",
      "runID": "run-7f3a9c2e1b4d6a80",
      "provider": "openai",
      "model": "gpt-4.1-mini",
      "usage": { "inputTokens": 920, "outputTokens": 106, "costMicros": 3155 },
      "decision": { "allowed": true },
      "statusCode": 200,
      "durationMs": 1830
    },
    {
      "kind": "ToolCall",
      "server": "tickets",
      "tool": "close_ticket",
      "decision": {
        "allowed": false,
        "source": "Policy",
        "policy": "ticket-safety",
        "rule": "no-bulk-close",
        "reason": "closing more than 10 tickets requires review"
      },
      "...": "..."
    }
  ]
}
```

Steps have the fields of the sidecar's step events; see the
[sidecar reference](sidecar.md).

### `GET /v1/namespaces/{namespace}/agents/{agent}/audit`

<a id="audit-export"></a>Exports a page of the agent's audit chain: the chain
records in sequence order, each with the recorded step it attests, and, on the
first page, the signed checkpoints of the chain.

| Query parameter | Description |
|---|---|
| `from` | First sequence number to return. Defaults to the start of the chain. |
| `limit` | Maximum number of records, 1 to 1000. Defaults to 1000. |

```json
{
  "namespace": "team-a",
  "agent": "triage",
  "records": [
    {
      "seq": 1,
      "prevHash": "0000000000000000000000000000000000000000000000000000000000000000",
      "hash": "ea904f7d149395e60960b8ca92574908b7e243ccb0ed51461437e0f07dab5f30",
      "stepTime": "2026-12-19T10:00:00.120Z",
      "data": { "id": "4b1e0c9a7d2f6e8a1c3b5d70", "kind": "ModelCall", "...": "..." }
    }
  ],
  "checkpoints": [
    {
      "namespace": "team-a",
      "agent": "triage",
      "seq": 1,
      "hash": "ea904f7d149395e60960b8ca92574908b7e243ccb0ed51461437e0f07dab5f30",
      "time": "2026-12-19T10:05:00Z",
      "keyID": "3f9a1c0b7e2d4a65",
      "signature": "base64..."
    }
  ],
  "retainedSince": "2026-11-19T00:00:00Z",
  "next": 1001
}
```

`next` is the `from` value of the next page and is omitted on the last page.
A record has no `data` when its step was removed by the retention policy;
`retainedSince` is the time before which that is expected.

To verify an export:

1. For every record, compute `SHA-256("kap-audit-record/v1" || prevHash ||
   seq as a big-endian 64-bit integer || canonical(data))`, where canonical is
   the JSON encoding of `data` with object keys sorted, no insignificant
   whitespace and no HTML escaping, and compare it to `hash`.
2. Check that sequence numbers are contiguous and that each `prevHash` equals
   the `hash` of the previous record. The first record of a chain has
   sequence number 1 and a `prevHash` of zeros.
3. For every checkpoint, look up the public key `<keyID>.pem` in the
   `kap-audit-public-keys` ConfigMap of the platform namespace and verify the
   Ed25519 signature over the newline-separated fields
   `kap-audit-checkpoint/v1`, namespace, agent, seq, hash, time
   (RFC 3339 with nanoseconds) and keyID; then check that `hash` equals the
   hash of the record with the same sequence number.
4. Check that the latest checkpoint attests the last record, or that the
   records after it are recent enough to be covered by the next checkpoint.

### Errors

Errors are returned as JSON with an `error` message:

| Status | Meaning |
|---|---|
| `400` | Invalid namespace, agent name or query parameter. |
| `401` | Missing or invalid token. |
| `403` | The user lacks the required permission. |
| `404` | The run is not recorded. |
| `503` | Recording is not configured, or the database or the Kubernetes API is unavailable. |

## Recording runs

The server records runs and steps in PostgreSQL 14 or later when the
`kap-database` Secret in the platform namespace holds a connection string in
its `url` key:

```sh
kubectl -n kap-system create secret generic kap-database \
  --from-literal=url='postgres://kap:PASSWORD@postgres.example.com:5432/kap?sslmode=verify-full'
kubectl -n kap-system rollout restart deployment/kap-server
```

The server creates its tables on startup and migrates them on upgrades. Steps
are stored in daily partitions; partitions, runs and audit records older than
the retention period, 30 days by default (`--retention`), are deleted hourly.
Audit checkpoints are signed every five minutes (`--audit-checkpoint-interval`).

For development and evaluation, `config/postgres` deploys a single PostgreSQL
instance without persistent storage and creates the Secret:

```sh
kubectl apply -k config/postgres
kubectl -n kap-system rollout restart deployment/kap-server
```

Recording is idempotent: a step that a sidecar delivers more than once is
recorded once. While the database is unavailable, the server rejects event
batches and sidecars keep them buffered and retry.
