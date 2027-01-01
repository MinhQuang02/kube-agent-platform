# Operations runbook

This runbook covers running the platform: what each component's failure does
to agents, how to respond to the platform's alerts, how to contain an agent
during an incident, and routine tasks such as upgrades and key rotation. The
commands assume the platform runs in `kap-system`.

## Components and failure modes

| Component | Replicas | While it is unavailable |
|---|---|---|
| Controller | 1 by default; replicas elect a leader and all serve the webhooks | Governed pods are not created, because injection and validation fail closed. Running agents are unaffected. Agents, tasks and quarantines are not reconciled. |
| Server | 2 by default, with a PodDisruptionBudget | Running sidecars keep enforcing their last configuration and buffer up to 10,000 step events, or 32 MiB, each. New governed pods do not become ready, because their sidecar waits for a first configuration. Enforced budgets block model calls once the sidecars' leases run out. Configuration changes, run stops and quarantine lockdowns of the data plane are not delivered. |
| PostgreSQL | external | The server keeps distributing configurations. Runs and steps are not recorded; sidecars retry and buffer events. Enforced budgets block model calls once leases run out. The records API and the console's run pages fail. |
| Console | 1 | Only the console is affected. |
| Node agent | 1 per node | Runtime events of the node are not recorded. |

If the node of a server replica fails, its sidecars connect to another replica
within about 15 seconds. The database releases the locks of the lost replica after
15 seconds. Steps of the affected agents are recorded from then on, and nothing is
lost.

If the node of the database fails, the server gives up its connections within about
20 seconds, and connects to the address that the host name of the connection string
then has. Meanwhile, sidecars buffer steps, and continue with the budgets that they
have leased for up to two minutes.

The quarantine NetworkPolicy is enforced by the cluster's network plugin and
holds whatever the state of the platform.

Check the components:

```sh
kubectl -n kap-system get deployments,pods
kubectl get apiservice v1beta1.records.kap.dev
kubectl get mutatingwebhookconfiguration kap-sidecar-injector
```

Run at least two controller replicas (`controller.replicas` in the Helm chart)
in clusters where agents must start while a node is drained: the webhooks fail
closed.

## Incident response

Contain first, then investigate. Each action changes the Agent, its spec or a
`stop.kap.dev/<run ID>` annotation, so it is recorded in the Kubernetes audit
log.

| Action | Command | Effect |
|---|---|---|
| Stop a run | `kubectl kap runs stop RUN_ID` | Every further request of the run is denied. Other runs continue. |
| Suspend an agent | `kubectl kap suspend AGENT` | Managed workloads scale to zero; no new runs start. |
| Quarantine an agent | `kubectl kap quarantine AGENT --reason "..."` | A NetworkPolicy isolates the agent's pods, which keep running for inspection. |
| Release | `kubectl kap release AGENT`, `kubectl kap resume AGENT` | Reverses quarantine and suspension. |

Investigate with the records, which stay available after containment:

```sh
kubectl kap runs --agent AGENT --since 2h
kubectl kap runs show RUN_ID
kubectl kap steps --agent AGENT --denied --since 2h
kubectl kap steps --agent AGENT --kind ProcessExec --since 2h
kubectl kap audit export AGENT -f AGENT-audit.json
kubectl kap audit verify -f AGENT-audit.json
```

Export the audit chain before changing or deleting the agent. Verification
detects changed, missing and reordered records; see the
[records API reference](../reference/api.md#export-an-audit-chain).

## Alerts

### KapSidecarBypassDetected

A container of the agent's pod ran as the sidecar's user and opened sockets
around the sidecar. The sidecar denies every further request of the pod, and
the server quarantined the agent unless it runs with
`--quarantine-on-bypass=false`.

1. Read the event: `kubectl -n NAMESPACE get events --field-selector reason=BypassDetected`.
2. Identify the image: `kubectl -n NAMESPACE get pod POD -o jsonpath='{.spec.containers[*].image}'`.
   Images whose `USER` is `15337`, and containers that run as root and change
   their user, cause this alert.
3. Treat the pod as compromised: export the audit chain and inspect the pod's
   runtime events.
4. Fix the image or set `runAsUser` and `runAsNonRoot` on the agent
   containers, then `kubectl kap release AGENT` and restart the workload.

### KapServerDown

No server instance is scraped successfully. See the failure modes above.

1. `kubectl -n kap-system get pods -l app.kubernetes.io/component=server` and
   `kubectl -n kap-system logs deploy/kap-server`.
2. A server that cannot reach its database retries for a minute at startup and
   then exits; check the database and the connection string in the Secret
   named by `server.database.existingSecret`.
3. Server pods stay in `ContainerCreating` until the controller issues the
   `kap-tls` Secret; check the controller.

### KapServerRequestsFailing

The server answers requests of a route with errors. The **Failed requests** panel
of the platform dashboard shows the status codes.

1. `kubectl -n kap-system logs deploy/kap-server` names the cause of each error.
2. Errors of `/v1/sidecar/events`, `/v1/sidecar/leases` and `/v1/sidecar/approvals`
   mostly come from the database. Check that it is reachable and not out of
   connections, CPU or disk space.
3. `503` responses of `/v1/sidecar/events` without errors in the log mean that the
   server receives more steps than the database records. Sidecars buffer them;
   `KapStepsLost` fires if steps are lost.
4. Errors of all routes of the sidecars mean that the server cannot review tokens:
   check that it reaches the Kubernetes API.

### KapStepsLost

Steps of an agent are missing from its runs and its audit chain. The agent was still
governed, and its sidecar logged every step.

1. Check that the server and its database are available and were so in the last minutes.
   A sidecar buffers 10,000 steps, or 32 MiB, and then drops the oldest. Before that, it
   stops to buffer the payloads that `payloadCapture: Full` records.
2. `kubectl -n NAMESPACE logs POD -c kap-sidecar` contains the steps, and the reason if the
   server rejected some.

### KapBudgetNearlyExhausted

A budget's usage exceeds 90% of its limit. When an enforced budget is
exhausted, model calls of its agents fail with `429` until the period ends.

1. `kubectl -n NAMESPACE get agentbudget BUDGET -o yaml` shows the usage per
   subject.
2. Find the agents that spend most: `kubectl kap runs -n NAMESPACE --since 24h`.
3. Raise the limit, or stop runaway runs; see `KapAgentRunLimitsExceeded`.
4. To let agents continue on a cheaper model when a budget runs low, add a
   [model fallback](../concepts.md#model-fallback).

### KapAgentRunLimitsExceeded

Requests of an agent are repeatedly denied by its run limits, which indicates
runs that loop or grow beyond their expected size.

1. `kubectl kap steps --agent AGENT --denied --since 1h` shows the limit in
   each denial.
2. Read a denied run's timeline with `kubectl kap runs show RUN_ID`: repeated
   identical tool calls indicate a loop, many model calls a task larger than
   the limits allow.
3. Denials by `maxDelegationDepth` mean that agents call each other in a long
   chain or a loop; `kubectl kap runs tree RUN_ID` shows the chain.
4. Fix the agent, or raise the limits in the Agent's `spec.limits` if the runs
   are legitimate.

### KapAgentDenialRateHigh

More than 20% of an agent's requests are denied. A recent change of the agent,
its grants or a policy is the usual cause.

1. `kubectl kap steps --agent AGENT --denied --since 1h` groups the reasons:
   the `source` is `Capability` for missing grants, `Policy` for guardrails,
   `Limit` for run limits, `Budget` for budgets, `User` for calls without a user
   to act for, and `AgentState` for suspension, quarantine and lockdowns.
2. A burst of `Policy` denials of sensitive tools or hosts, without a change,
   can indicate an agent being misused; consider quarantine.

### KapAgentToolErrorRateHigh and KapAgentModelLatencyHigh

The agent's tool servers return errors, or its model provider is slow. These
are failures upstream of the platform. Check the ToolServer's or
ModelProvider's status and the provider's own status page.

### KapApprovalsExpiring

Reviewers did not decide held tool calls in time, and the calls were denied.
List them with `kubectl kap approvals -n NAMESPACE --state Expired`. Check that
reviewers learn of pending approvals, for example with `approval.webhooks`, and
that `approval.timeout` fits the time they need.

### KapApprovalNotificationsFailing

Notifications of approvals do not reach a webhook. The server's log names the
policy, rule and webhook, and the reason:
`kubectl -n kap-system logs deployment/kap-server | grep "approval"`. Common
causes are a Secret or key that does not exist, an expired webhook URL, a
NetworkPolicy, and URLs that resolve to loopback or link-local addresses, which
the server refuses.

### KapAgentAnomaly

An agent used a model, tool or host for the first time in its recent history,
or a run was far above the agent's usual totals. The alert has the severity
`info`; route it to where changes of agents are discussed rather than to a
pager.

1. List the anomalies: `kubectl kap anomalies --agent AGENT -n NAMESPACE`.
2. Compare them with recent changes of the agent, its prompts and its tools. A
   new grant that is used for the first time is expected.
3. Read the run's timeline, `kubectl kap runs show RUN -n NAMESPACE`, for what
   led to the deviation, such as a tool result with instructions for the model.
4. If the behavior is not intended, stop the run or quarantine the agent, and
   narrow its grants or add a guardrail before releasing it.

### KapAgentRolloutRejected

The new revision of an agent failed its rollout or was rejected by an operator. The agent
keeps running the stable revision, although its spec describes the rejected one.

1. `kubectl kap rollout status AGENT -n NAMESPACE` names the reason: the failed gate with
   the measured value, or the pods that did not start.
2. Compare the runs of both revisions with
   `kubectl kap runs --agent AGENT -n NAMESPACE --revision REVISION`.
3. Correct the agent's spec, which starts the rollout of a new revision, or return it to the
   settings of the stable revision with `kubectl kap rollout undo AGENT`. If the cause was
   outside of the agent, such as an unavailable tool server, use
   `kubectl kap rollout retry AGENT`.

### KapAgentErrorBudgetBurn

An agent consumes the error budget of one of its SLOs too fast; the `slo` and
`indicator` labels name it. See the [SLO reference](../reference/slos.md) and
the agent dashboard.

## Upgrades

1. Read the release notes for changes of the API and the configuration.
2. `helm upgrade kap oci://ghcr.io/minhquang02/charts/kap --version VERSION -n kap-system --reset-then-reuse-values`.
   The CRDs are upgraded with the chart. The flag keeps your values and adds the
   defaults of values that the new chart introduces, which `--reuse-values`
   does not.
3. Running governed pods keep their injected sidecar until they are recreated; the metric
   `kap_sidecar_build_info` shows the version in each pod.
   Restart agent workloads to move them to the new sidecar:
   `kubectl -n NAMESPACE rollout restart deployment/AGENT`. Task and scheduled
   agents pick it up with their next pod. Until then, the server adapts the
   policies it sends to a sidecar that does not support them: sidecars of
   v0.1.0 cannot hold tool calls for approval, so they deny the calls that
   `RequireApproval` rules match.
   Sidecars older than v0.4.0 do not govern calls between agents: they do not
   offer the endpoints of `spec.agents`, and do not enforce
   `spec.a2a.agentsOnly`. Do not rely on `agentsOnly` before the pods of the
   agent are recreated.
   Sidecars older than v0.5.0 end a run after 15 minutes without a new request,
   even while it waits for something. Its totals start from zero with its next
   request, and a tool call that it holds for approval is canceled. Recreate
   long-running pods if you rely on `spec.limits` or on approvals that take
   longer.
   Sidecars older than v0.6.0 do not authenticate users: they deny calls to tool
   servers with `spec.userToken`, deny what rules with conditions on `run.user`
   match, accept requests without a user although `spec.users.required` is set, and
   relay an `X-Kap-User` header that a client sends. Recreate the pods of an agent
   before it relies on `spec.users`.
   Sidecars older than v0.9.0 ignore `spec.concurrency`.
   Sidecars older than v0.10.0 can take minutes to reach another server after a node was
   lost, and do not repeat the last reports of a pod that stops while no server is
   available.

### Rolling back

`helm rollback kap REVISION -n kap-system --wait` restores the previous release with its
CRDs; `helm history kap -n kap-system` lists the revisions. Running agents and their tasks
continue, and the records are kept.

- Return to the release that was installed before, not to an older one: the API server must
  serve the [version in which objects are stored](../reference/versions.md#stored-version).
- Releases before v0.10 do not serve `v1beta1`. `kubectl` remembers the versions of an API
  and reports `the server could not find the requested resource` until you run
  `kubectl api-resources`, which reads them again. Manifests in `v1beta1` cannot be applied
  until you upgrade again.
- Fields that only the newer release has are removed from objects when they are next
  changed.

## Warm pools

Agents with `spec.runtime.warmPool` need the controller and the extensions of
[agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox). The platform is tested
with v1.0.15:

```sh
kubectl apply --server-side -f \
  https://github.com/kubernetes-sigs/agent-sandbox/releases/download/v1.0.15/sandbox-with-extensions.yaml
```

The controller notices the installation within 30 seconds. Look at the pool of an agent and
the sandboxes that execute tasks:

```sh
kubectl -n NAMESPACE get agent AGENT -o jsonpath='{.status.warmPool}'
kubectl -n NAMESPACE get sandboxwarmpools,sandboxclaims -l kap.dev/agent=AGENT
```

- **Size.** Every waiting sandbox occupies the resources that its containers request,
  including those of the sidecar. Size the pool for the number of tasks that arrive while
  a replacement starts. More tasks start in new pods, which takes as long as without a
  pool.
- **Sandboxes that do not become ready.** Their pods show the cause, as for any other pod.
  An agent that exits before it has read its task leaves a failed sandbox in the pool,
  which agent-sandbox replaces after a grace period of five minutes. Agents must wait for
  the task instead of exiting without one.
- **Changes.** Each change of the agent, and each upgrade of the platform that changes the
  sidecar, replaces the waiting sandboxes. Sandboxes with a task finish it.
- **Removing agent-sandbox.** Remove `warmPool` from the agents first. The controller
  checks for agent-sandbox only until it finds it; restart the controller after
  removing its CRDs.

## Keys and certificates

| Material | Where | Rotation |
|---|---|---|
| Server CA and serving certificate | `kap-ca`, `kap-tls` Secrets; CA bundle in the webhooks, the API service and the `kap-server-ca` ConfigMap | The controller renews them before they expire. |
| Audit signing key | `kap-audit-key` Secret; public keys in the `kap-audit-public-keys` ConfigMap | Delete the Secret; the controller generates a new key and keeps publishing the earlier public keys, so existing checkpoints stay verifiable. |
| Identity signing key | `kap-identity-key` Secret; public keys in the `kap-identity-jwks` ConfigMap | Delete the Secret; the controller generates a new key and adds its public key to the key set. Remove the earlier key from the set once the tokens it signed have expired, five minutes later. |
| Console session key | `kap-console-session` Secret | Delete the Secret and restart the console; every session ends. |
| Provider credentials | Secrets referenced by ModelProviders and ToolServers | Update the Secret; sidecars receive the new credential within `--credential-refresh-interval` (one minute by default). |

Back up `kap-audit-public-keys`: verifying an exported audit chain needs the
public keys of its checkpoints.

Tool servers outside the cluster that verify identity tokens need the content
of the `kap-identity-jwks` ConfigMap; publish it again after each rotation.

## Database

- **Schema.** The server applies migrations when it starts.
- **Retention.** Runs and steps older than `server.retention` (30 days by
  default) are deleted. Retention removes the oldest records of each audit
  chain, so the remaining records stay verifiable.
- **Backups.** Back up the database with the tools of your PostgreSQL service.
  Restoring a backup rolls the audit chains back to the backup's time;
  checkpoints signed after it no longer match, which verification reports.

## Troubleshooting

| Symptom | Cause and remedy |
|---|---|
| Pods of an agent are not created; the ReplicaSet reports a webhook error | The controller is unavailable, or the pod violates a [pod requirement](../reference/injection.md#pod-requirements); the error message names it. |
| A governed pod stays not ready | Its sidecar has no configuration: check the server and `kubectl -n NAMESPACE logs POD -c kap-sidecar`. |
| The agent's model calls fail with `403` and the error code `kap_denied` | The model is not granted or a guardrail denies it; `kubectl kap steps --denied` shows the reason. |
| The agent's model calls fail with `429` | An enforced budget is exhausted, or the server cannot be reached to verify it. |
| The agent's answers come from another model than it requests | A budget's [model fallback](../concepts.md#model-fallback) is active; `kubectl kap runs show` names the budget. |
| An egress connection is refused | The host is not in `spec.egress.allowedHosts`, or a guardrail denies it. |
| Every model or tool call is a run of its own | Requests reach the agent without passing the sidecar's inbound listener, for example through `kubectl port-forward`. |
| Model calls of overlapping requests are runs of their own | The agent does not pass the run on. Propagate `X-Kap-Run-Id` or `baggage`, or limit the [runs per pod](../concepts.md#runs-per-pod) to one. |
| Requests to an agent fail with `503` and the error code `kap_busy` | Its pods work on as many runs as `spec.concurrency` allows. [Scale](../concepts.md#scaling) the agent, raise `maxWait`, or let clients retry. |
| A task stays `Pending` with the reason `SandboxClaimed` | No sandbox is bound to it yet, or its pod does not start: `kubectl -n NAMESPACE describe sandboxclaim TASK`. |
| A task in a warm pool ends without doing anything | The agent reads `KAP_TASK_INPUT`, which is not set in sandboxes. It must read its task from `KAP_TASK_URL`. |
| A run stays `Running` | Runs named by the caller end after `--run-idle-timeout` (15 minutes) without requests. |
