# Examples

Agents built with common frameworks, governed by the platform without changes
to how they call models and tools. Each agent reaches its model provider and
the demonstration MCP server through its sidecar, holds no credentials, and is
bounded by the limits and guardrails of its Agent resource.

| Example | Framework | Mode | Shows |
|---|---|---|---|
| [langgraph](langgraph) | LangGraph | Service | Per-request runs, MCP tools, a denied tool call |
| [openai-agents](openai-agents) | OpenAI Agents SDK | Task | An AgentTask run to completion in its own pod |
| [crewai](crewai) | CrewAI | Scheduled | A multi-agent crew on a cron schedule |
| [a2a](a2a) | OpenAI Agents SDK, A2A Python SDK | Task and Service | An agent that delegates to another agent, and the tree of their runs |
| [users](users) | OpenAI Agents SDK, Keycloak | Service | An agent that acts for the signed-in user, with tokens that only the tool server accepts |
| [rollout](rollout) | LangGraph | Service | A changed prompt that takes over in steps, and is rejected if its runs score worse |
| [attach](attach) | OpenAI SDK | Service, attached | Governing an existing Deployment without changing it |
| [kagent](kagent) | kagent | Service, attached | Governing an agent that kagent defines and deploys |
| [mcp-server](mcp-server) | MCP Python SDK | | The tool server that the examples use |

The images are published to `ghcr.io/minhquang02/kap-example-<name>:main` from
the `main` branch.

## Prerequisites

- The platform installed with a database, for example with
  `helm install ... --set postgres.enabled=true`; see
  [Getting started](../docs/getting-started.md).
- An API key for the OpenAI API, or for any OpenAI-compatible API.

## Set up

Create the namespace, the model provider and the demonstration tools:

```sh
kubectl apply -f examples/shared/namespace.yaml
kubectl -n kap-examples create secret generic model-credentials --from-literal=api-key="$OPENAI_API_KEY"
kubectl apply -f examples/shared/model-provider.yaml
kubectl apply -f examples/shared/guardrails.yaml
kubectl apply -f examples/mcp-server/deploy.yaml
```

Applying `model-provider.yaml` after creating the Secret replaces the key with
the placeholder in the file; edit the file instead, or apply only its
ModelProvider. To use an OpenAI-compatible API other than OpenAI, set
`spec.baseURL` and list its models in the ModelProvider, and set the `MODEL`
variable and `spec.models[].allow` of the agents to one of them.

The ToolServer `demo-tools` lists three tools: `search_articles` and
`get_article` read a small runbook knowledge base, and `send_email` pretends to
send an email. The guardrail policy denies `send_email` to recipients outside
`example.com` for every agent labeled `kap.dev/example: "true"`.

## LangGraph: a service agent

```sh
kubectl apply -f examples/langgraph/agent.yaml
kubectl -n kap-examples rollout status deployment/ops-assistant
```

Send requests from a pod in the cluster, so that they pass through the
sidecar's inbound listener and each request is recorded as one run:

```sh
chat() {
  kubectl -n kap-examples run "chat-$RANDOM" --rm -i --restart=Never --quiet \
    --image=curlimages/curl:8.17.0 --command -- curl -s http://ops-assistant/chat \
    -H 'content-type: application/json' -d "{\"message\": \"$1\"}"
}
chat "How do I respond to a disk pressure alert?"
```

The agent searches the runbooks through the MCP server and answers with the
article it used. Requests through `kubectl port-forward` reach the pod's
loopback interface and bypass the inbound listener; the sidecar still governs
every model and tool call, but records each of them as a run of its own.

Ask it to email someone outside `example.com`. The guardrail denies the tool
call, and the agent reports that it could not send the email:

```sh
chat "Email the disk pressure runbook to someone@gmail.com."
```

List the runs and the denied step:

```sh
kubectl kap runs -n kap-examples --agent ops-assistant
kubectl kap steps -n kap-examples --agent ops-assistant --denied
```

## OpenAI Agents SDK: a task agent

```sh
kubectl apply -f examples/openai-agents/agent.yaml
kubectl -n kap-examples get agenttask disk-pressure-handover --watch
kubectl -n kap-examples logs job/disk-pressure-handover -c agent
```

The AgentTask runs in a pod of its own and ends when the agent prints its
handover notes. Its status reports the run and its cost; the run's timeline
shows each model call and tool call:

```sh
kubectl kap runs show -n kap-examples "$(kubectl -n kap-examples get agenttask disk-pressure-handover -o jsonpath='{.status.runID}')"
```

Most of the time until the first model call goes into starting the pod and loading the
libraries. In a cluster with
[agent-sandbox](../docs/operations/runbook.md#warm-pools), the agent can do both before
there is a task. Keep one sandbox ready, and create the task again:

```sh
kubectl -n kap-examples patch agent incident-summarizer --type merge \
  -p '{"spec": {"runtime": {"warmPool": {"size": 1}}}}'
kubectl -n kap-examples wait agent/incident-summarizer --for=condition=WarmPoolReady --timeout=3m
kubectl -n kap-examples delete agenttask disk-pressure-handover
kubectl apply -f examples/openai-agents/agent.yaml
kubectl -n kap-examples get agenttask disk-pressure-handover --watch
```

`kubectl apply` keeps the patched field, because the file does not contain it. The task now
runs in a sandbox, so read its output with the pod's name:

```sh
kubectl -n kap-examples logs -c agent \
  "$(kubectl -n kap-examples get agenttask disk-pressure-handover -o jsonpath='{.status.podName}')"
```

## CrewAI: a scheduled agent

```sh
kubectl apply -f examples/crewai/agent.yaml
kubectl -n kap-examples create job --from=cronjob/runbook-digest runbook-digest-now
kubectl -n kap-examples logs job/runbook-digest-now -c agent --follow
```

The Agent runs the crew every weekday at 07:00 UTC; the Job above starts one
execution immediately. Each execution is a run with the limits of the Agent.

## A2A: agents that call each other

```sh
kubectl apply -f examples/a2a/agent.yaml
kubectl -n kap-examples rollout status deployment/runbook-expert
kubectl apply -f examples/a2a/task.yaml
kubectl -n kap-examples get agenttask disk-pressure-plan --watch
kubectl -n kap-examples logs job/disk-pressure-plan -c agent
```

The incident coordinator has no access to the runbooks. It asks the runbook
expert, a service agent that serves the Agent2Agent (A2A) protocol, through its
sidecar, which adds the coordinator's identity to the call. The expert admits
calls of the coordinator only, and a guardrail keeps it from sending email on
behalf of another agent.

Each call starts a run of the expert that is linked to the run of the
coordinator. Show both with their cost:

```sh
kubectl kap runs tree -n kap-examples \
  "$(kubectl -n kap-examples get agenttask disk-pressure-plan -o jsonpath='{.status.runID}')"
```

## Users: an agent that acts for whoever asks

An HR assistant reads and requests time off on behalf of the employee who talks to it.
The example comes with an identity provider, Keycloak, and two employees: Alice, a
manager, and Bob.

```sh
kubectl -n kap-examples create secret generic login \
  --from-literal=client-secret="$(openssl rand -hex 24)" \
  --from-literal=user-password="$(openssl rand -hex 12)"
kubectl apply -f examples/users/login.yaml -f examples/users/agent.yaml
kubectl -n kap-examples rollout status deployment/login deployment/time-off deployment/hr-assistant
```

Sign in as an employee and ask the assistant. The client sends the employee's token,
which is issued for the assistant and which the time-off server would reject:

```sh
PASSWORD="$(kubectl -n kap-examples get secret login -o jsonpath='{.data.user-password}' | base64 -d)"
ask() {
  kubectl -n kap-examples run "ask-$RANDOM" --rm -i --restart=Never --quiet \
    --image=curlimages/curl:8.17.0 --env="PASSWORD=$PASSWORD" --env="EMPLOYEE=$1" \
    --env="BODY={\"message\": \"$2\"}" --command -- sh -c '
      token=$(curl -s http://login:8080/realms/company/protocol/openid-connect/token \
        -d grant_type=password -d client_id=portal -d username="$EMPLOYEE" -d password="$PASSWORD" |
        sed "s/.*\"access_token\":\"\([^\"]*\)\".*/\1/")
      curl -s http://hr-assistant/chat -H "Authorization: Bearer $token" \
        -H "content-type: application/json" -d "$BODY"'
}
ask alice "How many days off do I have left?"
ask bob "How many days off do I have left?"
```

Alice and Bob get different answers from the same agent. The sidecar verifies the
token, removes it from the request, and exchanges it at the identity provider for one
that only the time-off server accepts. That server verifies the token itself and
returns the records of its subject, so neither the model nor a prompt can make the
agent read the records of someone else.

A guardrail on the groups of the user lets only managers approve requests:

```sh
ask bob "Approve request 1 of bob."      # denied by the guardrail
ask alice "Approve request 1 of bob."
```

The records name the employee of each run:

```sh
kubectl kap runs -n kap-examples --user bob
```

## Rollout: a changed prompt that has to prove itself

The runbook assistant is the LangGraph agent with a `rollout`: a change serves half of
the requests until five of its runs have ended and pass the gates. One of the gates is
the score `grounded`, which a small evaluator records for each run: 1 if the agent read
the runbooks before it answered, and 0 otherwise.

```sh
kubectl -n kap-examples create configmap runbook-evaluator --from-file=examples/rollout/evaluator.py
kubectl apply -f examples/rollout/agent.yaml -f examples/rollout/evaluator.yaml
kubectl -n kap-examples rollout status deployment/runbook-assistant
```

Keep asking questions from a pod in the cluster:

```sh
kubectl -n kap-examples run questions --restart=Never --image=curlimages/curl:8.17.0 --command -- \
  sh -c 'while true; do curl -s http://runbook-assistant/chat -H "content-type: application/json" \
    -d "{\"message\": \"How do I respond to a disk pressure alert?\"}"; echo; sleep 5; done'
```

Now change the prompt for faster answers, which makes the agent skip the runbooks:

```sh
kubectl -n kap-examples get agent runbook-assistant -o json |
  jq '(.spec.workload.template.spec.containers[0].env[] | select(.name == "SYSTEM_PROMPT")).value =
    "You are an operations assistant. Answer at once from your own knowledge. Do not call tools."' |
  kubectl apply -f -
kubectl kap rollout status runbook-assistant -n kap-examples --wait
```

The new revision runs next to the stable one, and answers without the runbooks. Once five
of its runs have scores, the gate `grounded` fails, and the agent continues with the
stable revision:

```sh
kubectl kap rollout history runbook-assistant -n kap-examples
kubectl kap runs -n kap-examples --agent runbook-assistant --revision runbook-assistant-2
```

Return the agent to the settings of the stable revision, and remove the pod that asks:

```sh
kubectl kap rollout undo runbook-assistant -n kap-examples
kubectl -n kap-examples delete pod questions
```

## Attaching an existing workload

Deploy the classifier as its own tooling would, then govern it:

```sh
kubectl apply -f examples/attach/deployment.yaml
kubectl apply -f examples/attach/agent.yaml
kubectl -n kap-examples rollout restart deployment/ticket-classifier
kubectl -n kap-examples rollout status deployment/ticket-classifier
kubectl -n kap-examples run classify --rm -i --restart=Never --quiet \
  --image=curlimages/curl:8.17.0 --command -- curl -s http://ticket-classifier/classify \
  -H 'content-type: application/json' -d '{"text": "I was charged twice."}'
```

The Deployment is unchanged; its new pods run with the sidecar because the
namespace is labeled `kap.dev/injection: enabled` and the Agent's selector
matches them. The agent's `maxCost` of one cent per run bounds every request.

## kagent: governing the agents of another platform

[kagent](https://kagent.dev) defines agents declaratively and deploys them. This example
attaches to the pods it creates, and was tested with kagent 0.10.8. kagent 1.x executes
agents in a runtime of its own instead of in Deployments, so there are no pods to attach
to.

With kagent installed in the namespace `kagent`:

```sh
kubectl apply -f examples/kagent/agent.yaml
kubectl apply -f examples/kagent/kagent.yaml
kubectl -n kap-examples wait --for=condition=Ready agents.kagent.dev/runbook-helper
```

Create the governing Agent first: without the sidecar, the agent has neither an API key nor
a route to its model, and does not start. Two addresses in the resources of kagent refer to
the sidecar: `spec.openAI.baseUrl` of the ModelConfig and `spec.url` of the
RemoteMCPServer. kagent's own controller is an egress destination, because agents keep
their sessions in it.

Ask the agent through kagent, as its UI and CLI do:

```sh
kubectl -n kap-examples run ask --rm -i --restart=Never --quiet \
  --image=curlimages/curl:8.17.0 --command -- \
  curl -s http://kagent-controller.kagent:8083/api/a2a/kap-examples/runbook-helper/ \
  -H 'content-type: application/json' -d '{"jsonrpc": "2.0", "id": 1, "method": "message/send",
    "params": {"message": {"kind": "message", "messageId": "1", "role": "user",
    "parts": [{"kind": "text", "text": "Email the disk pressure runbook to someone@gmail.com."}]}}}'
kubectl kap steps -n kap-examples --agent runbook-helper --kind ToolCall
```

The guardrail denies the email, as for the other agents.

Agents of kagent pass the run of a request on to tool servers, which `allowedHeaders`
enables, but not to the model. The governing Agent therefore limits the
[runs per pod](../docs/concepts.md#runs-per-pod) to one: requests that overlap wait for each
other, and each run is recorded with its model calls and limited as a whole. Raise
`spec.declarative.deployment.replicas` of the kagent agent to serve more requests at a time.

## Clean up

```sh
kubectl delete namespace kap-examples
```

## Build the images

```sh
for name in mcp-server langgraph openai-agents crewai a2a users attach; do
  docker build -t "ghcr.io/minhquang02/kap-example-$name:main" "examples/$name"
done
```

Load them into a kind cluster with `kind load docker-image`.
