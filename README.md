<h1>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-dark.svg">
    <img src="docs/assets/logo-light.svg" alt="Kube Agent Platform" height="56">
  </picture>
</h1>

[![CI](https://github.com/MinhQuang02/kube-agent-platform/actions/workflows/ci.yaml/badge.svg)](https://github.com/MinhQuang02/kube-agent-platform/actions/workflows/ci.yaml)
[![CodeQL](https://github.com/MinhQuang02/kube-agent-platform/actions/workflows/codeql.yaml/badge.svg)](https://github.com/MinhQuang02/kube-agent-platform/actions/workflows/codeql.yaml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/MinhQuang02/kube-agent-platform/badge)](https://scorecard.dev/viewer/?uri=github.com/MinhQuang02/kube-agent-platform)
[![Go Reference](https://pkg.go.dev/badge/github.com/MinhQuang02/kube-agent-platform.svg)](https://pkg.go.dev/github.com/MinhQuang02/kube-agent-platform)
[![License](https://img.shields.io/github/license/MinhQuang02/kube-agent-platform)](LICENSE)

**Kubernetes-native governance and operations for AI agents.** Kube Agent Platform
(KAP) controls what agents are allowed to do, limits what they spend, and records
what they actually did, for agents built with any framework and run as any kind
of workload.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/console-dark.png">
  <img src="docs/assets/console-light.png" alt="The fleet page of the web console: agents with their state, runs, denied requests and cost">
</picture>

> [!NOTE]
> The `kap.dev/v1beta1` API only changes in compatible ways; see
> [API versions](docs/reference/versions.md). The platform itself has not reached
> version 1.0: read the release notes before an upgrade. The
> [roadmap](docs/roadmap.md) shows what is done and what is planned.

## Why

Running many AI agents in production raises operational questions that a
container platform alone does not answer:

- Which models, tools and external hosts may each agent reach, and who decided?
- What stops a looping agent from making hundreds of model calls and running up costs?
- How do you stop one misbehaving run, or isolate an agent, within seconds?
- During an incident, what exactly did the agent do, and can the record be trusted?
- Which agents could reach a given tool or secret if they were compromised?

KAP answers these questions at the platform level, without changes to agent code.

## How it works

```mermaid
flowchart LR
    user([Platform team]) -- "Agent, AgentPolicy,\nAgentBudget, ..." --> api[(Kubernetes API)]
    api --> controller[KAP controller]
    controller -- "workloads, identity,\nquarantine" --> pod
    subgraph pod [Agent pod]
        agent[Agent container\nany framework] -- "all traffic" --> sidecar[KAP sidecar]
    end
    server[KAP server] -- "policies, limits,\ncredentials" --> sidecar
    sidecar -- "runs, steps,\ndecisions" --> server
    sidecar --> models[Model providers]
    sidecar --> tools[MCP tool servers]
    sidecar --> internet[Allowed hosts]
```

- **Declarative.** Agents, model providers, tool servers, guardrail policies and
  budgets are Kubernetes resources that fit GitOps workflows.
- **Framework-agnostic.** KAP governs any containerized agent. It can run the
  agent's workload itself or attach to pods deployed by other tooling.
- **Enforced outside the agent.** A sidecar intercepts model, tool and egress
  traffic, so controls apply even to agents that do not cooperate. Agents never
  hold model or tool credentials.
- **Run-centric.** Every execution of an agent is a *run* with its own limits,
  a kill switch, and a flight-recorder timeline of everything it did.

## Capabilities

| Capability | Status |
|---|---|
| Managed `Service`, `Task` and `Scheduled` agent workloads, and attach mode for existing pods | Available |
| `AgentTask` execution with maximum run duration and termination on request | Available |
| Warm pools: tasks start at once in sandboxes that wait for them, each used for a single task, optionally isolated by gVisor or Kata Containers | Available |
| Suspend and network quarantine of an agent | Available |
| Capability grants for models, tools and egress hosts, and CEL guardrail policies, enforced by an injected sidecar | Available |
| Keyless model access with token and cost accounting (OpenAI and Anthropic APIs) | Available |
| Per-run limits on steps, tool calls, tokens, cost and duration, and loop detection | Available |
| Limit on the runs that a pod works on at a time, which attributes every action of an agent to one run without changes to the agent | Available |
| Run kill switch for individual runs | Available |
| Progressive delivery: each change of an agent is a revision that takes over in steps, next to the stable one and with its own grants; gates on failures, denials, cost, duration and evaluation scores of its runs reject it if it is worse | Available |
| Human approval of sensitive tool calls: `RequireApproval` rules hold calls until a reviewer decides them from `kubectl`, the console or a webhook notification | Available |
| Simulation of policies: the recorded requests that a new or changed policy would have denied, held or allowed, through the API, `kubectl kap` and the console | Available |
| MCP tool call authorization with argument-level rules | Available |
| Agent identity tokens for tool servers: short-lived JWTs naming the agent, pod and run, verifiable with a published key set | Available |
| Agents that act for their users: users' tokens verified by the sidecar, runs that belong to one user, tool servers and other agents called with exchanged tokens of the user (RFC 8693) that the agent never sees, guardrails on the user's groups, and records of who an agent acted for | Available |
| Governed calls between agents over the Agent2Agent (A2A) protocol: grants and admission by both sides, verified caller identity, guardrails on messages, bounded delegation depth, and run trees across agents and namespaces | Available |
| Egress authorization by host name, without TLS interception | Available |
| Daily, weekly and monthly budgets per team or agent, enforced with leases, with a fallback to cheaper models when a budget runs low | Available |
| Prometheus metrics, alerting rules and Grafana dashboards for the fleet, each agent and the platform | Available |
| Service level objectives per agent, with generated burn rate alerts | Available |
| Flight recorder: every run and step recorded in PostgreSQL, readable with `kubectl get runs.records.kap.dev` and `kubectl get steps.records.kap.dev` through an aggregated API | Available |
| Evaluation scores: people and evaluation tools rate recorded runs through the API, `kubectl kap` or a scheduled job | Available |
| Tamper-evident audit log: per-agent hash chains with signed checkpoints, exportable for verification | Available |
| Capture of prompts, answers and arguments per agent, with redaction of credentials and configured patterns such as personal data | Available |
| OpenTelemetry traces of every run, following the generative AI semantic conventions and joining callers' traces | Available |
| Fleet inventory: every agent's declaration, state and activity over the last 24 hours, 7 days and 30 days, with `kubectl get agentsummaries` | Available |
| Activity over time: runs, requests, denials, tokens and cost per hour or day, for the fleet, a namespace or an agent, through the API, `kubectl kap activity` and the console | Available |
| Access graphs and blast radius: grants, credentials, readable secrets and RBAC permissions of every agent compared with its observed use, with findings and reverse queries | Available |
| Anomaly detection: first uses of models, tools, hosts and programs, and runs far above an agent's usual totals, compared with the agent's own history | Available |
| Runtime events: process executions, network connections and credential file accesses observed by Tetragon in agent containers, recorded in run timelines | Available |
| `kubectl kap` plugin: run timelines, activity, run stop, rollouts, approvals, anomalies, suspend, quarantine, audit export and verification | Available |
| Web console: fleet, charts of activity and cost, agent details, rollouts, run timelines, steps, access graphs and reverse queries, policies, budgets, approvals, anomalies, audit verification and incident actions, with each user's own Kubernetes permissions | Available |

## Quick start

Prerequisites: a Kubernetes 1.33+ cluster, `kubectl` and Helm.

Install the platform with the Helm chart, here with a PostgreSQL instance for
evaluation:

```sh
helm install kap oci://ghcr.io/minhquang02/charts/kap --version 0.12.0 \
  --namespace kap-system --create-namespace --set postgres.enabled=true --wait
```

Each [release](https://github.com/MinhQuang02/kube-agent-platform/releases)
also attaches `install.yaml`, which installs the same platform without Helm.

Run a minimal task agent and watch its task complete:

```sh
kubectl apply -f https://raw.githubusercontent.com/MinhQuang02/kube-agent-platform/v0.12.0/config/samples/quickstart.yaml
kubectl get agenttask hello-world --watch
```

See [Getting started](docs/getting-started.md) for a complete walkthrough on a
local kind cluster.

## Example

```yaml
apiVersion: kap.dev/v1beta1
kind: Agent
metadata:
  name: ticket-triage
spec:
  mode: Task
  workload:
    template:
      spec:
        containers:
          - name: agent
            image: ghcr.io/example/ticket-triage:0.9.2
  runtime:
    runtimeClassName: gvisor
  models:
    - provider: openai
      allow: ["gpt-5-mini"]
  tools:
    - server: tickets
      allow: ["search_*", "create_ticket"]
  egress:
    allowedHosts: ["status.example.com"]
  limits:
    maxSteps: 50
    maxCost: "2.00"
    maxDuration: 10m
    loopDetection:
      maxIdenticalToolCalls: 3
---
apiVersion: kap.dev/v1beta1
kind: AgentPolicy
metadata:
  name: ticket-guardrails
spec:
  rules:
    - name: no-destructive-tools
      action: Deny
      match:
        tools: ["*/delete_*", "tickets/close_ticket"]
      message: Destructive ticket operations require a human operator.
```

## Documentation

- [Getting started](docs/getting-started.md)
- [Examples](examples/README.md): LangGraph, OpenAI Agents SDK, CrewAI, agents that call each other, users, a rollout and an attached workload
- [Helm chart reference](docs/reference/helm.md)
- [Concepts](docs/concepts.md)
- [Architecture](docs/architecture.md)
- [Threat model](docs/security/threat-model.md)
- [Operations runbook](docs/operations/runbook.md)
- [Performance](docs/performance.md)
- [API versions](docs/reference/versions.md)
- [Policy reference](docs/reference/policy.md)
- [Web console reference](docs/reference/console.md)
- [Architecture decision records](docs/adr/README.md)
- [Roadmap](docs/roadmap.md)

## Contributing

Contributions are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) for the
development setup and workflow, and follow the [Code of Conduct](CODE_OF_CONDUCT.md).
Report security issues as described in [SECURITY.md](SECURITY.md).

## License

Kube Agent Platform is licensed under the [Apache License 2.0](LICENSE).
