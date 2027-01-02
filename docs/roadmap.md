# Roadmap

The roadmap is organized in milestones. Each milestone ends with a working,
tested increment. Items may move between milestones as the design evolves; the
[architecture decision records](adr/README.md) capture significant changes.

## Milestone 1: Control plane foundation

- [x] `kap.dev/v1alpha1` API: Agent, AgentTask, ModelProvider, ToolServer, AgentPolicy, AgentBudget
- [x] Managed Service, Task and Scheduled workloads and attach mode
- [x] AgentTask execution with maximum duration and termination on request
- [x] Suspend and network quarantine
- [x] Capability and guardrail authorization engine with CEL conditions
- [x] Status reporting for providers, tool servers, policies and budgets
- [x] CI with linting, envtest integration tests, vulnerability scanning and end-to-end tests on kind
- [x] Signed multi-architecture images and release automation
- [x] Helm chart published as a signed OCI artifact

## Milestone 2: Data plane

- [x] Sidecar injection webhook and pod admission checks against bypass
- [x] Traffic redirection init container
- [x] Model proxy for the OpenAI and Anthropic APIs with streaming and token and cost accounting
- [x] Keyless model access with credentials distributed by the server
- [x] Run identification for every workload mode
- [x] Run limits and loop detection
- [x] Egress authorization by host name
- [x] MCP tool call authorization with argument conditions
- [x] Agent identity tokens for tool servers

## Milestone 3: Server, budgets and recording

- [x] Configuration distribution to sidecars
- [x] Run kill switch for individual runs
- [x] Budget ledger with leases and alert thresholds
- [x] Run and step recording in PostgreSQL with retention, and RBAC-authorized runs and steps APIs
- [x] Tamper-evident audit log with signed checkpoints and verification
- [x] OpenTelemetry export following the generative AI semantic conventions
- [x] Prometheus metrics and alerting rules derived from step events
- [x] Grafana dashboards for the fleet, individual agents and the platform
- [x] SLOs declared per agent

## Milestone 4: Fleet visibility

- [x] Fleet inventory API
- [x] Declared and observed access graphs and blast-radius queries
- [x] Drift detection between granted and used capabilities
- [x] Tetragon integration and correlation of runtime events with runs

## Milestone 5: Console and CLI

- [x] `kubectl kap` plugin: runs, run timelines, step queries, run stop, suspend, quarantine, audit verification
- [x] Web console: fleet, agent details, run timelines, policies, budgets, blast radius, audit

## Milestone 6: Release readiness

- [x] Threat model
- [x] Measurement of the sidecar's latency and memory overhead
- [x] Operations runbook
- [x] Examples for common agent frameworks
- [x] End-to-end tests of every use case
- [x] First release, v0.1.0

## Milestone 7: Human approval

- [x] `RequireApproval` rule action with timeouts and reviewer restrictions
- [x] Approval records with single use, retries that join pending approvals, expiry and cancellation
- [x] Tool calls held in the sidecar with event stream keepalives and progress notifications
- [x] Decisions through the `approvals/approval` subresource, authorized by RBAC and the rules' reviewers
- [x] `kubectl kap approvals`, `approve` and `deny`, and the console's Approvals page
- [x] Events, metrics, an alert and trace attributes for approvals
- [x] Signed notifications of approvals to webhooks
- [x] Release v0.2.0

## Milestone 8: Behavioral baselines

- [x] Detection of first uses of models, tools and hosts, and of runs far above an agent's usual totals
- [x] Anomalies in the records API, `kubectl kap anomalies`, the console, events, metrics and an alert
- [x] Baselines of runtime events: executed programs and accessed files
- [x] Release v0.3.0

## Milestone 9: Calls between agents

- [x] Grants and admission of calls between agents over the Agent2Agent (A2A) protocol, across namespaces
- [x] Calls relayed by the caller's sidecar and authenticated by the called agent's
- [x] Guardrails on messages, on the calling agent and on the depth of delegation
- [x] Runs linked to the run that called them and to the root of the chain, with run trees in the API, `kubectl kap` and the console
- [x] Agent calls in access graphs, anomalies, metrics, traces and the audit log
- [x] Release v0.4.0

## Milestone 10: Console design

- [x] Logo, wordmark and illustrations
- [x] Navigation by task, a summary of what needs attention, and layouts for small screens
- [x] Light and dark themes that meet the WCAG AA contrast ratios
- [x] Release v0.5.0

## Milestone 11: Delegated user identity

- [x] Verification of users' tokens by the sidecar, and runs that belong to one user
- [x] Tool calls on behalf of users with tokens exchanged at the identity provider (RFC 8693)
- [x] Users carried along calls between agents
- [x] Guardrails on the user and the user's groups
- [x] Users in recorded runs, approvals, `kubectl kap`, the console and traces
- [x] End-to-end tests and an example
- [x] Release v0.6.0

## Milestone 12: Progressive delivery

- [x] Revisions of agents that combine the pod template with grants and limits
- [x] Rollouts in steps for service and task agents, with promotion, rejection and rollback
- [x] The revision, failed calls and evaluation scores of each run
- [x] Gates that compare a candidate with the stable revision and reject it if it is worse
- [x] Rollouts in `kubectl kap` and the console, metrics and an alert
- [x] End-to-end tests and an example
- [x] Release v0.7.0

## Milestone 13: Sandboxed agents

- [x] Agents in gVisor, covered by the end-to-end tests
- [x] Pre-warmed sandboxes for task agents
- [x] Switch to a cheaper model when a budget is nearly exhausted
- [x] Release v0.8.0

## Milestone 14: Capacity of service agents

- [x] Limit on the runs that a pod works on, which bounds all work of the pod by the run it serves
- [x] Metrics of runs in progress and waiting requests per pod
- [x] Scaling of agents through the `scale` subresource, by hand and with a HorizontalPodAutoscaler
- [x] Agents in Kata Containers, covered by the end-to-end tests
- [x] End-to-end tests
- [x] Release v0.9.0

## Milestone 15: Production readiness

- [x] Load test of the control plane with simulated sidecars, and sizing advice
- [x] Recording of the steps of many sidecars in shared transactions
- [x] Configuration changes evaluated only for the agents that they affect
- [x] Failure test: controller, servers, database and their nodes are lost under load
- [x] Recovery within seconds from lost nodes, without lost or duplicated records
- [x] Metrics and alerts of the server's own work
- [x] `v1beta1` of both API groups, with `v1alpha1` served for compatibility
- [x] Release v0.10.0

## Milestone 16: Activity over time

- [x] Resources stored in `v1beta1`, and those of earlier releases migrated by the controller
- [x] Clusters that enforce permissions on owner references (`OwnerReferencesPermissionEnforcement`)
- [x] Activity per hour and day in the records API and `kubectl kap activity`
- [x] Charts of cost, runs, tokens and denied requests in the console
- [x] Search for agents and pages, filters in the address, and longer lists in the console
- [x] End-to-end tests
- [x] Release v0.11.0

## Milestone 17: Safe policy changes

- [x] Simulation of a policy with recorded requests, in the records API and `kubectl kap`
- [x] Simulation in the console
- [x] Redaction of credentials and configured patterns in recorded content
- [x] Upgrade from the previous release and rollback tested in CI
- [x] End-to-end tests
- [x] Release v0.12.0
