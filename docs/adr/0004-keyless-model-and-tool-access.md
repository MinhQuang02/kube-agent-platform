# 0004. Keyless model and tool access

- Status: Accepted
- Date: 2026-12-18

## Context

Model APIs use TLS. A proxy cannot inspect or account for TLS traffic without
terminating it, and terminating TLS transparently requires injecting a
certificate authority into every agent runtime, which is fragile across
languages and breaks certificate pinning. Separately, agents that hold provider
API keys can use them outside of any control, and leaked keys are a common
incident.

## Decision

Agents do not hold model or tool credentials. Credentials are stored in Secrets
referenced by `ModelProvider` and `ToolServer` resources. The server's
credential broker delivers them to sidecars, which keep them only in memory and
add them to forwarded requests.

The platform injects SDK environment variables (`OPENAI_BASE_URL`,
`ANTHROPIC_BASE_URL` and placeholder API keys) that point agents at plaintext
endpoints of the local sidecar of the form `/llm/<provider>/...`. The sidecar
forwards requests to the provider over TLS. MCP tool servers are reached the
same way through `/mcp/<server>`.

Direct TLS connections from agents to model provider hosts are denied by egress
authorization.

## Consequences

- Model and tool traffic is fully visible to the sidecar without TLS
  interception.
- An agent that ignores the injected endpoints has no credentials to use
  elsewhere, and its direct connections are refused.
- A compromised agent cannot exfiltrate provider keys.
- Agents with hard-coded endpoints must be configured to use the injected
  variables.

## Alternatives considered

- **Transparent TLS interception with an injected certificate authority.** It
  requires no configuration, but every runtime handles trust stores differently
  and pinned clients fail.
