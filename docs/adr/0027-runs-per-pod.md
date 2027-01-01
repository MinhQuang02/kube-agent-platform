# 0027. Limit the runs that a pod works on

- Status: Accepted
- Date: 2027-01-01

## Context

A run is the unit of limits, of the kill switch, of the identity that an agent acts for
and of the record. In a task pod the run is the pod, so the sidecar attributes every
request without help. The pod of a service agent serves many requests at a time, and the
sidecar attributes a model or tool call to one of them in two ways: the agent names the
run, by propagating a header or `baggage`, or only one run is in progress.

Both fail for common agents. Many frameworks forward headers of the request to tool
servers but offer no way to attach them to model calls. While requests overlap, such calls
are runs of their own, and the limits of the request's run do not apply to them. An agent
that is compromised can go further: it may name any run, which grants each of its calls a
new allowance, or use the identity of any user whose request is in progress.

## Decision

**An agent may declare how many runs a pod works on at a time.** The inbound listener of
the sidecar holds requests that would start another run until one has ended, in the order
of arrival and for a limited time. It is opt-in, because it trades capacity for certainty.

**With a limit of one, the run that is served bounds all work of the pod.** A call that
names another run counts toward both, as calls in a task pod count toward the run of the
pod. What the agent names then only affects how the record is grouped, not what the agent
may do. This turns the limits of service agents from a convention between the sidecar and a
cooperative agent into a guarantee, for as long as the agent serves a request.

**Requests that do not make the agent work do not take a place.** Clients of the A2A
protocol poll, follow and cancel tasks; if these requests waited for the task they refer
to, clients could not learn that it is finished. Probes are exempt as before. The sidecar
cannot tell the purpose of other requests, so all of them take a place.

**Rejected requests should reach another pod.** A Service balances connections without
regard to the work of its pods. The sidecar answers with `503` and closes the connection,
so the next attempt of a client is balanced again.

**The limit belongs to the revision of an agent.** Whether an agent can be served several
runs depends on its code, so a rollout evaluates a change of the limit like one of the
image.

## Consequences

- Limits, the kill switch and delegated identity hold for agents of any framework, without
  a change to the agent.
- A pod that serves one run is idle while the model answers. Agents mostly wait, so the
  additional replicas cost memory rather than CPU.
- An agent that calls itself, directly or through others, waits for itself until the
  request times out.
- A client that disconnects frees its place, although the agent may still work on the
  request. That work counts toward the next run.
- Sidecars of earlier versions ignore the limit until their pods are replaced.

## Alternatives considered

- **One pod per request.** It isolates runs fully, including their memory, and is what
  task agents and warm pools provide. Service agents exist for clients that expect an HTTP
  server and an answer within the same connection.
- **Attributing calls by connection or process.** Frameworks share connection pools and
  event loops between requests, so neither identifies the request.
- **Reporting busy pods as not ready.** Services would route around them, but probes and
  endpoint updates take seconds, in which runs start and end, and an agent whose pods are
  all busy would refuse connections instead of queueing.
- **Rejecting calls without a run.** It would force agents to cooperate, and agents that
  cannot would not work at all.
