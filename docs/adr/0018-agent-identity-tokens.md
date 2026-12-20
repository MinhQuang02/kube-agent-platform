# 0018. Identity tokens for tool servers

- Status: Accepted
- Date: 2026-12-20

## Context

A tool server called through the platform sees requests that carry the
ToolServer's credential, which is shared by every agent granted the server.
Tool servers that hold data of several teams, or that act on behalf of an
agent, need to know which agent calls them, so that they can authorize and
audit requests per agent and correlate them with the platform's records of
the run. The identity must come from the platform: agents are untrusted
([ADR 0002](0002-govern-agents-as-opaque-workloads.md)) and cannot be allowed
to claim another agent's identity. Agents hold no credentials, so the platform
also cannot rely on each agent authenticating itself.

## Decision

**Short-lived signed tokens per run.** A ToolServer opts in with
`spec.identityToken`. The sidecar then adds to every request to the server a
JWT that names the agent, its namespace, service account and pod, and the run
of the request. Tokens are signed with ES256, expire after five minutes and
name the server as their audience: `spec.identityToken.audience`, or the
server's URL by default.

**Issued by the server.** The sidecar requests tokens from the platform server,
authenticating with its pod's projected service account token as for its
configuration ([ADR 0010](0010-configuration-distribution.md)). The server
issues a token only for a tool server that the caller's agent is granted and
that receives identity tokens, and sets the identity claims from the verified
caller, so a sidecar can only obtain tokens of its own agent and pod. The
sidecar caches tokens per tool server and run and renews them a minute before
they expire. If it cannot obtain a token, the request fails and does not reach
the tool server.

**Keys.** The controller generates the P-256 signing key in the
`kap-identity-key` Secret and publishes its public key in the JSON Web Key Set
of the `kap-identity-jwks` ConfigMap. Deleting the Secret rotates the key; the
earlier public keys stay in the set until they are removed from it. The server
signs with the key only once it is published, and serves the key set and an
OpenID Connect discovery document without authentication at
`/.well-known/jwks.json` and `/.well-known/openid-configuration`. The issuer
is the server's Service URL, `https://kap-server.<namespace>.svc`, or
`--identity-issuer`.

**Header.** Tokens are sent in the `Authorization` header with the Bearer
scheme, which standard JWT middleware accepts. A ToolServer that also has a
credential names another header in `spec.identityToken.header`, which carries
the bare token; the API rejects a credential and identity tokens in the same
header.

## Consequences

- Tool servers authorize and audit requests per agent and run with standard
  JWT verification, and the `run` claim links their records to the run's
  timeline.
- The first request of a run to a tool server waits for the server to issue a
  token; later requests of the run use the cached token.
- Requests to such tool servers fail while the platform server is unavailable
  and the cached token has expired.
- Tool servers outside the cluster cannot fetch the key set from the server;
  operators publish the content of the `kap-identity-jwks` ConfigMap where
  they can.
- Whoever holds the signing key can issue tokens of any agent. The key never
  leaves the platform namespace, and only the controller and the server read
  it.

## Alternatives considered

- Forwarding the pod's projected service account token for the tool server's
  audience would identify the service account, not the agent or the run, and
  would require exposing the token to the sidecar for arbitrary audiences.
- Signing tokens in the sidecar avoids a request to the server per run, but
  needs a signing key in every governed pod, whose compromise would allow
  impersonating every agent.
- SPIFFE identities issued by SPIRE provide workload identity with automatic
  rotation, but add an infrastructure dependency and carry no run. The token
  format can carry a SPIFFE ID later.
- Mutual TLS between sidecars and tool servers authenticates connections, not
  the run of each request, and requires tool servers to trust a platform CA.
