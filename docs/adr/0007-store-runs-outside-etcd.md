# 0007. Store runs and steps outside etcd

- Status: Accepted
- Date: 2026-12-18

## Context

A service agent can execute thousands of runs per minute, each with many steps.
Kubernetes custom resources are stored in etcd, which is designed for a
relatively small amount of configuration state and is shared by the whole
cluster.

## Decision

Runs and steps are not custom resources. Sidecars send step events to the
server, which stores runs, steps and audit records in PostgreSQL behind a
storage interface. They are queried through the server's API, the CLI and the
console.

`AgentTask` remains a custom resource because tasks are low in volume and
benefit from declarative submission, RBAC and GitOps. A task's status references
its run ID.

## Consequences

- etcd load does not grow with agent activity.
- The platform depends on a database for recording, which operators must run or
  provide.
- The storage interface allows an analytical store to be added for large
  installations.
