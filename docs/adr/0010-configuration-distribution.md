# 0010. Configuration distribution by authenticated long polling

- Status: Accepted
- Date: 2026-12-19

## Context

Every sidecar enforces a configuration derived from several resources: its
Agent, the AgentPolicies that select it, the ModelProviders and ToolServers it
uses and the credentials in the Secrets they reference. Changes such as a
quarantine or a tightened guardrail must reach all affected sidecars within
seconds. Credentials must reach only the sidecars of agents that are granted the
corresponding provider or server, and must not be readable by agent containers
or copied into the namespaces of every agent.

## Decision

The server distributes a configuration bundle per agent over HTTPS:

- A sidecar requests `GET /v1/sidecar/config` with the version of the bundle it
  enforces and a maximum waiting time. The server responds as soon as the
  agent's bundle has a different version, or with `304 Not Modified` when the
  waiting time elapses. The version is a hash of the bundle's content, so
  unrelated changes do not wake sidecars that are not affected.
- The sidecar authenticates with a projected service account token issued for
  the `kap-server` audience and bound to its pod. The server validates it with
  the TokenReview API, checks that the bound pod still exists with the same UID
  and service account, and serves the bundle of the agent named by the pod's
  `kap.dev/agent` label. Pods of managed workloads must run as the agent's
  service account.
- The server watches platform resources through informers and re-evaluates the
  waiting requests that a change may affect: those of the changed agent, of the
  agents that may call it, or of all agents in the namespace of a changed policy,
  budget, provider, tool server or identity provider. Updates that change nothing
  that sidecars enforce, such as those of most status fields, are ignored, because
  the status of a fleet changes far more often than its configuration.
- Secrets are not watched or cached by informers; their values are read on
  demand, kept in memory for a minute, and all waiting requests are re-evaluated
  at that interval to deliver rotated credentials.
- The controller issues a certificate authority and the server's serving
  certificate into Secrets in the platform namespace and renews them before they
  expire. Sidecars verify the server with the certificate authority.
- A sidecar keeps enforcing its last bundle while the server is unreachable and
  reconnects with jittered exponential backoff. Until it receives its first
  bundle it is not ready and denies all requests.

## Consequences

- Configuration changes reach sidecars within the time of an informer update
  and a round trip, without a dedicated streaming protocol.
- Credentials leave the server only towards pods whose identity the API server
  attested, and they live only in the sidecar's memory.
- Every sidecar holds one HTTP/2 connection to the server, which all of its
  requests share; the server scales horizontally because it keeps no per-sidecar
  state. A sidecar checks a connection on which the server is silent, so that it
  reaches another replica within seconds after the node of the server was lost.
- Anyone who can create pods with an agent's identity in its namespace can
  obtain the agent's configuration. The admission webhooks restrict which
  containers can read the projected token, and namespace RBAC remains the trust
  boundary for pod creation.
- Server outages do not interrupt agents, but changes, including quarantines,
  are delayed until the server is reachable again. NetworkPolicy-based
  quarantine does not depend on the server.

## Alternatives considered

- **gRPC streaming.** Streams deliver changes with slightly lower overhead, but
  add a protocol stack, code generation and load-balancing concerns that HTTP
  long polling avoids at the expected scale.
- **A per-agent Secret with the rendered bundle, mounted into the sidecar.** It
  requires no server, but copies provider credentials into every agent namespace
  and propagates changes only at the kubelet's Secret sync interval, which is
  too slow for quarantines and stopped runs.
- **Reading resources from the API server in each sidecar.** It would require
  read access to Secrets for every agent's service account and multiply the
  load on the API server by the number of pods.
