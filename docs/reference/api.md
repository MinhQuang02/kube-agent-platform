# Server API reference

The server serves the recorded runs of agents over HTTPS at
`https://kap-server.kap-system.svc`. Runs are recorded only if the server is
connected to a database; see [Recording runs](#recording-runs).

## Authentication and authorization

Requests carry a bearer token that the Kubernetes API server accepts, such as
a service account token or the token of a kubectl user:

```sh
TOKEN=$(kubectl create token my-service-account -n team-a)
```

The server authenticates the token with the TokenReview API and authorizes the
request against the `runs` subresource of agents with the SubjectAccessReview
API:

| Request | Required permission |
|---|---|
| List the runs of a namespace | `list` on `agents/runs` in the namespace |
| Read a run | `get` on `agents/runs` for the run's agent |

The built-in `view`, `edit` and `admin` ClusterRoles include these permissions.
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
are stored in daily partitions; partitions and runs older than the retention
period, 30 days by default (`--retention`), are deleted hourly.

For development and evaluation, `config/postgres` deploys a single PostgreSQL
instance without persistent storage and creates the Secret:

```sh
kubectl apply -k config/postgres
kubectl -n kap-system rollout restart deployment/kap-server
```

Recording is idempotent: a step that a sidecar delivers more than once is
recorded once. While the database is unavailable, the server rejects event
batches and sidecars keep them buffered and retry.
