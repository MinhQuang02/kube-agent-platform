# Getting started

This guide installs Kube Agent Platform (KAP) on a local [kind](https://kind.sigs.k8s.io)
cluster and runs a first agent.

## Prerequisites

- Docker
- [kind](https://kind.sigs.k8s.io/docs/user/quick-start/#installation) 0.30 or later
- `kubectl` 1.33 or later

## Create a cluster

```sh
kind create cluster --name kap
```

## Install the platform

Install the custom resource definitions, the controller and the server:

```sh
kubectl apply --server-side -k "https://github.com/MinhQuang02/kube-agent-platform/config/default?ref=main"
kubectl -n kap-system rollout status deployment/kap-controller
kubectl -n kap-system rollout status deployment/kap-server
```

Server-side apply is required because the CRDs are larger than the annotation
size limit of client-side apply.

To build and run the platform from a local checkout instead:

```sh
make kind-create KIND_CLUSTER=kap
make kind-load deploy KIND_CLUSTER=kap TAG=dev
```

## Run a task agent

The quickstart sample declares a Task agent that prints its input, and an
AgentTask for it:

```sh
kubectl apply -f https://raw.githubusercontent.com/MinhQuang02/kube-agent-platform/main/config/samples/quickstart.yaml
kubectl get agenttask hello-world --watch
```

The task moves from `Pending` to `Running` to `Succeeded`:

```text
NAME          AGENT   PHASE       COST   AGE
hello-world   hello   Succeeded          12s
```

Inspect the Job and the output of the run:

```sh
kubectl get job hello-world
kubectl logs job/hello-world
```

## Run a service agent

Service agents are long-running. KAP manages a Deployment for them and reports
the number of governed pods:

```yaml
apiVersion: kap.dev/v1alpha1
kind: Agent
metadata:
  name: assistant
spec:
  mode: Service
  replicas: 2
  workload:
    template:
      spec:
        containers:
          - name: agent
            image: registry.k8s.io/pause:3.10
```

```sh
kubectl get agent assistant
```

```text
NAME        MODE      PODS   READY   AGE
assistant   Service   2      True    30s
```

## Suspend and quarantine

Suspend an agent to scale it to zero:

```sh
kubectl patch agent assistant --type merge -p '{"spec":{"suspend":true}}'
```

Quarantine an agent to cut off all of its network traffic while its pods keep
running for investigation:

```sh
kubectl patch agent assistant --type merge -p '{"spec":{"quarantine":{"reason":"unexpected egress"}}}'
kubectl get networkpolicy kap-quarantine-assistant
```

Quarantine relies on NetworkPolicy, so the cluster's network plugin must enforce
NetworkPolicies.

## Declare guardrails

Apply the sample policy and check that it was accepted:

```sh
kubectl apply -f https://raw.githubusercontent.com/MinhQuang02/kube-agent-platform/main/config/samples/agentpolicy.yaml
kubectl get agentpolicy ticket-guardrails
```

A policy whose CEL conditions do not compile reports `READY=False`, and its
`Ready` condition names the failing rule. See the [policy reference](reference/policy.md).

## Clean up

```sh
kind delete cluster --name kap
```

## Next steps

- Read about [concepts](concepts.md) such as runs, capabilities and guardrails.
- Explore the other [samples](../config/samples).
- Learn how the platform works in the [architecture overview](architecture.md).
