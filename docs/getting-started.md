# Getting started

This guide installs Kube Agent Platform (KAP) on a local [kind](https://kind.sigs.k8s.io)
cluster and runs a first agent.

## Prerequisites

- Docker
- [kind](https://kind.sigs.k8s.io/docs/user/quick-start/#installation) 0.30 or later
- `kubectl` 1.33 or later
- [Helm](https://helm.sh/docs/intro/install/) 3.8 or later

## Create a cluster

```sh
kind create cluster --name kap
```

## Install the platform

Install the custom resource definitions, the controller, the server and the
web console with the Helm chart, together with a PostgreSQL instance that
records runs:

```sh
helm install kap oci://ghcr.io/minhquang02/charts/kap --version 0.12.0 \
  --namespace kap-system --create-namespace --set postgres.enabled=true --wait
```

The [Helm chart reference](reference/helm.md) describes production settings,
such as an external database, monitoring and exposing the console.

Without Helm, apply the install manifest of the release, which includes no
database; add one as described in the
[records API reference](reference/api.md#recording-runs):

```sh
kubectl apply --server-side -f https://github.com/MinhQuang02/kube-agent-platform/releases/download/v0.12.0/install.yaml
kubectl -n kap-system rollout status deployment/kap-controller
kubectl -n kap-system rollout status deployment/kap-server
kubectl -n kap-system rollout status deployment/kap-console
```

Server-side apply is required because the CRDs are larger than the annotation
size limit of client-side apply. The kustomize manifests of the `main` branch,
`config/default`, install the images of the latest commit in the same way.

To build and run the platform from a local checkout instead:

```sh
make kind-create KIND_CLUSTER=kap
make kind-load helm-deploy KIND_CLUSTER=kap TAG=dev HELM_ARGS="--set postgres.enabled=true"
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

## Control egress

Agents run with a sidecar that intercepts their outbound connections. The
egress sample declares an agent that may connect to `kubernetes.io` only, and
a task that tries to reach `kubernetes.io` and `example.com`:

```sh
kubectl apply -f https://raw.githubusercontent.com/MinhQuang02/kube-agent-platform/main/config/samples/egress.yaml
kubectl wait agenttask/fetch --for=jsonpath='{.status.phase}'=Succeeded --timeout=2m
kubectl logs job/fetch -c agent
```

```text
kubernetes.io: 200
example.com: refused
```

The sidecar reports both connections as steps, including the reason for the
denial:

```sh
kubectl logs job/fetch -c kap-sidecar | grep '"msg":"step"'
```

## Run a service agent

Service agents are long-running. KAP manages a Deployment for them and reports
the number of governed pods:

```yaml
apiVersion: kap.dev/v1beta1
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

## Inspect recorded runs

The server records every run and its steps when it is connected to
PostgreSQL. Deploy the development database and restart the server:

```sh
kubectl apply -k "https://github.com/MinhQuang02/kube-agent-platform/config/postgres?ref=main"
kubectl -n kap-system rollout restart deployment/kap-server
kubectl -n kap-system rollout status deployment/kap-server
```

Run the egress task again, then list the runs of the namespace. The server
serves them through the Kubernetes API server, so kubectl reads them with your
usual credentials:

```sh
kubectl delete agenttask fetch
kubectl apply -f https://raw.githubusercontent.com/MinhQuang02/kube-agent-platform/main/config/samples/egress.yaml
kubectl get runs.records.kap.dev
```

Each run lists its steps, denials, tokens and cost. With the
[`kubectl kap` plugin](reference/kubectl-plugin.md) installed, show the
timeline of a run and verify the audit chain of its agent:

```sh
go install github.com/MinhQuang02/kube-agent-platform/cmd/kubectl-kap@latest
kubectl kap runs
kubectl kap runs show <run ID>
kubectl kap steps --denied
kubectl kap audit verify fetcher
```

The egress connection to `example.com` appears as a denied step, and the audit
chain verifies once the server signed its next checkpoint, within five
minutes.

The agent summaries show every agent of the namespace with its state and its
activity over the last 24 hours:

```sh
kubectl get agentsummaries
```

See the [records API reference](reference/api.md).

## Open the web console

The console shows the same records in the browser. Forward a local port to it:

```sh
kubectl -n kap-system port-forward service/kap-console 8080:80
```

Open `http://localhost:8080` and sign in with a token. On the kind cluster, a
service account bound to the built-in `admin` role of the namespace sees every
page and may take every action:

```sh
kubectl create serviceaccount console-user
kubectl create rolebinding console-user --clusterrole=admin --serviceaccount=default:console-user
kubectl create token console-user --duration 8h
```

The service account may not list namespaces, so type `default` in the
namespace field. The fleet shows the `fetcher` agent; its run shows the denied
egress step in the timeline, and the agent's Access tab draws its grants and
the denied host.
See the [web console reference](reference/console.md).

## Record runtime events

With [Tetragon](https://tetragon.io) installed, the platform also records the
programs that agents execute, the connections they open and the credential
files they read. Install Tetragon and the node agent:

```sh
helm repo add cilium https://helm.cilium.io
helm install tetragon cilium/tetragon --namespace kube-system --wait
kubectl apply --server-side -k "https://github.com/MinhQuang02/kube-agent-platform/config/tetragon?ref=main"
kubectl -n kap-node rollout status daemonset/kap-node-agent
```

Run the egress task again and show its run: the timeline now holds a
`ProcessExec` and a `NetworkConnect` step for each `curl` command, next to the
allowed and the denied egress steps:

```sh
kubectl delete agenttask fetch
kubectl apply -f https://raw.githubusercontent.com/MinhQuang02/kube-agent-platform/main/config/samples/egress.yaml
kubectl kap runs show <run ID>
```

See the [runtime events reference](reference/runtime-events.md).

## Clean up

```sh
kind delete cluster --name kap
```

## Next steps

- Read about [concepts](concepts.md) such as runs, capabilities and guardrails.
- Explore the other [samples](../config/samples).
- Learn how the platform works in the [architecture overview](architecture.md).
