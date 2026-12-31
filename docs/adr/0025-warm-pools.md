# 0025. Execute tasks in sandboxes that wait for them

- Status: Accepted
- Date: 2026-12-31

## Context

Each AgentTask runs in a pod of its own, so that tasks do not share state, a run has the
identity and the limits of its pod, and a task that was manipulated by its input cannot
affect the next one. The price is the start of the pod: scheduling, pulling the image,
the init container and the sidecar, starting the sandbox of a runtime such as gVisor,
and loading the agent's framework. For tasks that a person waits for, this can take
longer than the task itself.

Reusing pods for several tasks would remove the delay together with the isolation.
Starting pods ahead of time keeps both, but a pod that exists before its task cannot
receive the input in an environment variable, and a Job cannot adopt it.

The [agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox) project of
Kubernetes SIG Apps provides pools of such pods: a SandboxWarmPool keeps sandboxes ready,
and a SandboxClaim takes one of them out of the pool.

## Decision

**Warm pools are built on agent-sandbox**, which is an optional dependency. With
`spec.runtime.warmPool` on a Task agent, the controller maintains a SandboxTemplate and
a SandboxWarmPool, and executes each AgentTask through a SandboxClaim instead of a Job.
In clusters without agent-sandbox, the agent reports the condition
`WarmPoolReady=False` and its tasks run as Jobs. The controller notices when
agent-sandbox is installed later.

**A sandbox executes one task.** A claimed sandbox leaves the pool and is deleted after
the task. If its pod disappears, the task fails; agent-sandbox would replace the pod, and
the task would be executed twice.

**The pod asks for its task.** The sidecar serves `GET /task`, whose address is in
`KAP_TASK_URL`. The request waits until the pod has a task and returns its input. The
sidecar obtains it from the server, which knows the task from the record of the
controller: when a sandbox is bound to the claim of a task, the controller verifies that
its pod belongs to the agent and stores the pod's UID as the run of the task. Nothing
that is written on a pod decides which input it receives. The endpoint also works in
the pods of Jobs, so agents need one way of reading their task.

**The template is the injected pod, and is named after its content.** The pool pods pass
through the admission webhook like all others. The template nevertheless contains the
injected containers and variables already, and its name is derived from a hash of the
whole. Any change of what a pod would be, including a new version of the sidecar or
another granted tool server, therefore creates a new pool and deletes the old one. Tasks
that are created after a change of the agent wait for the new pool and never run with
earlier settings. Tasks that hold a sandbox of the old pool finish in it.

**The pool runs the stable revision.** During a rollout, tasks of the candidate start pods
of their own as Jobs. The size of the pool is not part of a revision.

**The duration of a task starts with the task.** The claim expires after the maximum run
duration. In the sidecar, the duration of the run restarts when the pod receives its
task, because an agent may already have connected to its tools while it waited.

## Consequences

- A task starts within seconds, independently of the size of the image and the runtime.
- Waiting sandboxes occupy the resources that they request. The size of the pool is a
  trade between cost and the number of tasks that can start at once. If no sandbox is
  ready, a task starts in a new one, as slowly as without a pool.
- Agents must read their task from `KAP_TASK_URL`. `KAP_TASK_INPUT` is not set in
  sandboxes.
- The server watches AgentTasks. Its cache drops the input of finished tasks.
- The platform depends on the API of agent-sandbox, which is versioned `v1beta1`.

## Alternatives considered

- **Pools of the platform's own.** Replacing agent-sandbox needs a controller for
  binding, refilling and expiring pods, whose races it has already solved. It would be a
  second implementation of an API that Kubernetes is standardizing.
- **Input in an environment variable of the claim.** agent-sandbox can add variables to a
  claimed sandbox only by creating a new pod, which defeats the pool.
- **Input in a pod annotation, read through the downward API.** The kubelet updates such
  files with a delay of up to a minute, annotations have a size limit, and everyone who
  may update pods could change the task.
- **A pool that also serves the candidate of a rollout.** It doubles the waiting sandboxes
  for the duration of every rollout, to speed up a share of the tasks.
