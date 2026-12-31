# 0023. Roll out agents as revisions

- Status: Accepted
- Date: 2026-12-31

## Context

A change to an agent takes effect at once: the Deployment replaces the pods, and
every sidecar receives the new grants and limits within seconds. This is
convenient for corrections, but risky for changes of behavior. A prompt, a model or
a tool that works in a test environment can fail, cost more or be denied in
production, and nothing limits how many users notice before somebody reverts it.

Deployments and tools for progressive delivery roll out pod templates. The behavior of
an agent depends as much on what it may do: a new image that needs a new tool is
broken without the grant, and the grant is a risk while the old image has it. The
two change together, are evaluated together, and must be reverted together.

## Decision

**A revision is a snapshot of everything that determines what an agent does**: its
pod template, runtime, models, tools, callable agents, egress and limits. An
AgentRevision is immutable, owned by its Agent and numbered; numbers are not used
again. Changing any of these settings creates a revision, and returning to the
settings of an earlier one refers to it again. Other settings, such as the number of
replicas, the owner or objectives, are not part of a revision.

**Revisions are optional.** An agent has them only if `spec.rollout` is set. For
other agents nothing changes, and upgrading the platform does not restart them.

**A new revision takes over in steps.** While a rollout is in progress, the agent has
a stable revision and a candidate. Each step gives the candidate a share of the
work: of the pods of a Service agent, which a second Deployment runs next to the
agent's own, and of the new AgentTasks of a Task agent. The candidate's pods carry the
same labels as the stable ones, so existing Services balance requests among both.
After the last step the candidate becomes the stable revision, by itself or when an
operator promotes it.

**Pods are governed by the revision they run.** The server derives the configuration of
a sidecar, and the identity tokens it may obtain, from the revision in the label of the
sidecar's pod. It accepts the label only for the candidate and for the
revision that is being replaced; all other pods receive the configuration of the
stable revision. A pod can therefore not regain the grants of an earlier revision by
naming it.

**Removing a grant is not rolled out.** If the only difference between the stable
revision and the new one is that grants are missing, the new revision becomes the
stable one at once, and its configuration applies to all pods. Withdrawing access is
usually urgent, and an evaluation has nothing to compare. AgentPolicies, budgets,
suspension, quarantine and stopped runs are not part of revisions and always apply at
once to all pods.

**A revision that fails is rejected and not tried again.** Its pods are removed, and the
agent keeps running the stable revision although its spec describes another. The
`RolledOut` condition reports the difference. The rejection is recorded in the
revision, so it survives restarts of the controller. A retry creates a new revision
with the same settings, which keeps the runs of both attempts apart.

**A revision that was stable before is not evaluated again.** Reverting a change is a
rollback, which must not wait for steps.

**Operators decide with annotations on the Agent** that name a revision. A decision
about a revision that is no longer the candidate has no effect, so that it cannot
hit a later one by accident.

## Consequences

- An operator sees which revision executed each run, and can compare them.
- The spec of an Agent describes the desired revision, not necessarily the one that
  runs. Tools that deploy Agents should wait for the `RolledOut` condition.
- Changing a grant or limit of an agent with a rollout replaces its pods, because pods
  are bound to a revision. Without a rollout, it does not.
- A rollout needs capacity for the candidate until the stable Deployment has given up
  pods. With few replicas the shares are coarse: with one replica, the candidate has as
  many pods as the stable revision, whatever its weight.
- Shares are shares of pods, not of requests. Clients that keep connections open, and
  Services with session affinity, distribute requests unevenly.
- An urgent withdrawal of a grant that is combined with other changes is rolled out like
  them. A `Deny` rule in an AgentPolicy withdraws access at once.
- Access graphs and agent summaries show the grants of all revisions that run.
- Revisions contain the pod template. Whoever may read AgentRevisions sees the same
  settings as in Agents.

## Alternatives considered

- **Routing requests by weight in a gateway** would make shares exact and independent of
  the number of pods. The platform has no component in front of agents, and adding one
  to the path of every request is a high price for finer shares.
- **Integrating with Argo Rollouts or Flagger** would reuse their controllers, but they
  replace only pod templates. The grants would change for all pods at the start.
- **Letting users create an Agent per revision** needs no new concept, but identity,
  budgets, history and policies belong to an agent, and would be split at every change.
- **Deriving revisions for every agent** would make them discoverable without
  configuration, at the cost of restarting all agents on upgrade, because pods must carry
  the label of their revision.
- **Applying the union of grants during a rollout** is simpler, but gives the stable
  revision access that nobody intended for it.
