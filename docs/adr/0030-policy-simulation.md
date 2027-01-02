# 0030. Simulate policies with recorded requests

- Status: Accepted
- Date: 2027-01-02

## Context

A policy that is too strict stops agents in production, and one that is too loose does not
protect anything. So far, its effect could be observed only by applying it in `DryRun` mode
and waiting until the agents have made the requests it is about. That takes days for rare
requests, and has to be repeated for each correction.

The server already has a record of every governed request: its target, the matches of all
policies, the decision, and the payload if the agent's payload capture is `Full`. This is
most of what a decision is based on. What is missing differs between agents and requests, so
an answer that ignores it would be wrong without notice.

## Decision

**The server evaluates a policy against recorded requests.** `PolicySimulation` is a resource
of the records API that is answered when it is created, like an access review, and not
stored. `kubectl kap` and the console use the same resource. The policy is evaluated by the
code that the sidecar uses, compiled from the same CEL environment.

**Missing values are unknown, not empty.** Conditions are evaluated partially: the arguments
of a call that were not captured, the groups of a user and the totals of a run whose
beginning is not in the period are marked as unknown. A condition whose result does not
depend on them still has one. Otherwise, the request is counted as undetermined.

**Outcomes are compared with what policies decided then.** The simulated policy takes the
place of the one with its name, whose recorded matches are disregarded. The matches of the
other policies are taken from the records. Requests that were denied for another reason,
such as a limit, are counted as unchanged.

**A simulation requires permission to list the steps of the namespace**, in addition to
creating simulations. Conditions can test any part of a request, so its result discloses as
much as the steps do.

**The work is bounded.** A simulation evaluates the latest 100,000 requests at most, reads
them in a stream, and has 45 seconds. A server runs one at a time.

## Consequences

- A change of a policy can be checked within seconds, before it is applied.
- Policies with conditions on arguments are testable only for agents with payload capture.
  The result says for how many requests this matters.
- A simulation cannot tell what an agent would have done after a denial.
- The version of the server determines how the policy is evaluated, not the version of the
  plugin.

## Alternatives considered

- **Evaluation in the plugin.** It needs no new resource, but transfers all steps to the
  client, and the console would need a second implementation.
- **Treating missing values as empty.** Conditions would fail or not match, which reports
  requests as denied or allowed that may not be.
- **Recording the input of each decision.** It would make simulations exact, but stores the
  payloads that operators chose not to record.
