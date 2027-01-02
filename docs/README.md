# Documentation

## Users

- [Getting started](getting-started.md): install the platform and run a first agent
- [Helm chart reference](reference/helm.md): installation, database, monitoring, values, upgrade and uninstall
- [Examples](../examples/README.md): LangGraph, OpenAI Agents SDK and CrewAI agents, and an attached workload
- [Concepts](concepts.md): agents, runs, capabilities, guardrails, budgets and tasks
- [API versions and compatibility](reference/versions.md): served versions, commitments and the move from `v1alpha1`
- [Policy reference](reference/policy.md): how requests are authorized
- [Sidecar injection reference](reference/injection.md): governed pods, injected containers and environment, pod requirements
- [Sidecar reference](reference/sidecar.md): listeners, endpoints, run attribution and denial responses of the data plane
- [Metrics reference](reference/metrics.md): agent metrics, recording rules, alerts and Grafana dashboards
- [Tracing reference](reference/tracing.md): OpenTelemetry export of runs, span model and trace context
- [SLO reference](reference/slos.md): service level objectives, generated rules and burn rate alerts
- [Recorded content](reference/recorded-content.md): capture of prompts, answers and arguments, and redaction of credentials and personal data
- [Runtime events reference](reference/runtime-events.md): process, network and file events of agent containers from Tetragon
- [Records API reference](reference/api.md): recorded runs and audit chains, authorization and database setup
- [kubectl plugin reference](reference/kubectl-plugin.md): installation and commands of `kubectl kap`
- [Web console reference](reference/console.md): pages, access, authentication, permissions and security of the console

## Operators

- [Operations runbook](operations/runbook.md): failure modes, incident response, alerts, upgrades, keys and certificates
- [Performance](performance.md): overhead of the sidecar, sizing of the control plane for large fleets, and behavior during failures

## Architecture

- [Architecture overview](architecture.md): components, data plane, runs and security model
- [Threat model](security/threat-model.md): assets, trust boundaries, mitigations and residual risks
- [Architecture decision records](adr/README.md)
- [Roadmap](roadmap.md)

## Contributors

- [Contributing guide](../CONTRIBUTING.md)
