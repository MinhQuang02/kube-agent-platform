# 0024. Decide rollouts by the runs of the candidate

- Status: Accepted
- Date: 2026-12-31

## Context

A [rollout in steps](0023-agent-revisions.md) limits how much work a new revision of an
agent performs. Whether the revision is any good still has to be judged by somebody,
and pods that start and pass their probes say little about it: an agent whose
new prompt makes it call the wrong tool is perfectly healthy.

The platform records what is needed to judge. Each run carries its revision, its failed
and denied calls, its tokens, cost and duration, and the scores that evaluators gave
it.

## Decision

**Gates are conditions on the runs of the candidate** that ended since its rollout
started: the rate of failed calls, failed tools or denials, the mean cost, tokens, steps
or duration of a run, or the mean of a named evaluation score. A gate has an absolute
threshold, a maximum regression from the stable revision, or both. A step ends only
when all gates pass and a minimum number of runs has ended, and the candidate is rejected
as soon as a gate fails, also in a later step or while it waits for promotion.

**Gates measure the runs of actual work.** Both revisions serve the same mix of
requests at the same time, which no test set reproduces. Evaluations that need a test
set run elsewhere, for example against the candidate in a staging namespace, or score the
recorded runs.

**A gate without enough runs is undecided, and the rollout waits.** This applies to the
candidate, and for regressions also to the stable revision, whose runs count from one day
before the rollout. An agent without traffic therefore does not promote revisions that
nobody has tried. An operator can promote the candidate without the gates.

**Gates compare means, not distributions.** The number of runs is chosen by the user, and
no significance is computed. A statistical test would suggest a certainty that a handful
of runs of a non-deterministic agent does not have, and would be hard to explain when it
rejects a revision. The result shows the measured values and the limit.

**The server measures, the controller decides.** The server has the database, and writes the
analysis into the status of the candidate's AgentRevision every ten seconds if it
changes, and at least every minute. The controller owns the state of the rollout, and
trusts only an analysis of the current step that is at most five minutes old. If the
server or its database is down, the rollout stands still, and the candidate keeps its
share.

**Evaluation scores come from outside.** The platform records them but does not grade runs
itself, because this requires a model, a prompt and access to the content of runs, which
belong to the user. An agent cannot score its own runs.

## Consequences

- A regression in cost, failures or quality stops at the share of the current step,
  without anybody watching.
- The number of runs trades speed for confidence: with few runs, a single failure can
  reject a good revision.
- An agent that crashes before its first request records no runs. The rollout then waits
  for runs, or fails because the pods do not become available.
- Score gates need an evaluator that scores the runs of both revisions while the rollout
  is in progress.
- Rollouts with gates or a minimum number of runs require the server's database.
- A gate only sees the most recent 5,000 runs of a revision, so that analyzing a busy
  agent stays cheap.

## Alternatives considered

- **Gates as Prometheus queries** are flexible and common in tools for progressive
  delivery. They would make Prometheus a requirement, need the revision as a label of all
  metrics, and could not refer to scores of individual runs that arrive later.
- **Evaluation jobs started by the platform** before the first step would catch failures
  without exposing any user. They need a test set, an interface to feed it to the
  agent, and a grader. The rollout can be extended with such a step later.
- **Reusing anomaly detection** as a gate would need no configuration, but a new
  revision is expected to behave differently, and first uses of tools are not
  failures.
