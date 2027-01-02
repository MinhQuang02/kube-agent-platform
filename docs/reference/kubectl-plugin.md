# kubectl plugin reference

`kubectl kap` inspects and controls the agents that the platform governs. It
reads recorded runs and audit chains from the `records.kap.dev` API and changes
agents through the `kap.dev` API, with the credentials and context of your
kubeconfig.

## Installation

Download the archive for your platform from the
[releases](https://github.com/MinhQuang02/kube-agent-platform/releases), verify
it against `checksums.txt`, and put `kubectl-kap` on your `PATH`:

```sh
tar -xzf kubectl-kap_linux_amd64.tar.gz kubectl-kap
sudo install kubectl-kap /usr/local/bin/
kubectl kap version
```

Or build it from source:

```sh
go install github.com/MinhQuang02/kube-agent-platform/cmd/kubectl-kap@latest
```

## Global flags

| Flag | Description |
|---|---|
| `--kubeconfig` | Path to the kubeconfig file. Defaults to `$KUBECONFIG` or `~/.kube/config`. |
| `--context` | The kubeconfig context to use. |
| `-n`, `--namespace` | The namespace of the agents. Defaults to the context's namespace. |
| `--platform-namespace` | The namespace in which the platform is installed, `kap-system` by default. |

## Output

Records contain text that agents choose, such as command lines, model names and
tool arguments. Tables and descriptions show control characters, bidirectional
overrides and other characters that a terminal would not display as escape
sequences, such as `\u001b`, so that recorded text can neither control the
terminal nor imitate other output. `-o json` and `-o yaml` print the values as
recorded.

## Runs

### `kubectl kap runs`

Lists recorded runs, most recently started first.

| Flag | Description |
|---|---|
| `-A`, `--all-namespaces` | List the runs of all namespaces. |
| `--agent` | List only the runs of one agent. |
| `--user` | List only the runs that [acted for the user](../concepts.md#acting-for-users) with this subject or name. |
| `--revision` | List only the runs of this revision of an agent. |
| `--since` | List only runs started within a duration, such as `1h`, or since an RFC 3339 time. |
| `--limit` | Maximum number of runs, 50 by default; `0` lists all. |
| `-o`, `--output` | `json` or `yaml` instead of a table. |

```text
$ kubectl kap runs --since 1h
NAME                   AGENT    STATUS    STEPS   DENIALS   TOKENS   COST        DURATION   AGE
run-7f3a9c2e1b4d6a80   triage   Ended     4       1         2052     $0.00631    3.9s       5m
run-1c0d8e2f4a6b9375   triage   Running   12      0         8810     $0.0274     2m10s      3m
```

### `kubectl kap runs show RUN_ID`

Shows a run and the timeline of its steps. The agent is looked up by run ID
unless `--agent` names it.

```text
$ kubectl kap runs show run-7f3a9c2e1b4d6a80
Run:       run-7f3a9c2e1b4d6a80
Agent:     team-a/triage (Service)
Status:    Ended
Started:   2026-12-19T10:00:00Z (5m ago)
Duration:  3.900s
Steps:     4 (2 model calls, 1 tool call, 0 egress connections)
Denials:   1
Tokens:    1840 input, 212 output
Cost:      $0.00631

TIME     KIND       TARGET                DECISION                                     DETAILS
+0.000s  ModelCall  openai/gpt-4.1-mini   allowed                                      920/106 tokens, $0.003155, HTTP 200, 1.830s
+1.900s  ToolCall   tickets/close_ticket  denied (Policy ticket-safety/no-bulk-close)  closing more than 10 tickets requires review
+2.100s  ModelCall  openai/gpt-4.1-mini   allowed                                      920/106 tokens, $0.003155, HTTP 200, 1.790s
+3.900s  RunEnded   -                     -
```

On clusters that record [runtime events](runtime-events.md), the timeline of a
task or scheduled run also shows the `ProcessExec`, `NetworkConnect` and
`FileAccess` events of its pod with the decision `observed`, and the summary
counts them as runtime events.

The list has a `USER` column if one of its runs acted for a user, and `User` names the
user of a run, with the subject and the issuer that authenticated the user.

For a run that a call of another agent started, `Called by` names the run that
made the call and `Root` the run at the start of the chain.

### `kubectl kap runs tree RUN_ID`

Shows all runs that descend from the same root run through calls between agents,
with their totals. The run can be any run of the tree.

```text
$ kubectl kap runs tree run-1c0d8e2f4a6b9375
AGENT                      RUN                    STATUS   STEPS   DENIALS   TOKENS   COST       DURATION
team-a/front-desk          run-7f3a9c2e1b4d6a80   Ended    3       0         2052     $0.00631   21.4s
└─ team-a/planner          run-1c0d8e2f4a6b9375   Ended    6       0         8810     $0.0274    18.2s
   ├─ team-b/researcher    run-90be1f7c3d2a5e48   Ended    12      1         15230    $0.0512    9.7s
   └─ team-b/writer        run-5a2d7c9e0f1b3846   Ended    2       0         4100     $0.0193    5.1s

Total: 4 runs, 23 steps, 1 denial, 30192 tokens, $0.10421
```

Runs of other namespaces are found only with permission to list runs in all
namespaces. `-o json` and `-o yaml` print the runs as a `RunList`.

### `kubectl kap runs score RUN_ID NAME=VALUE...`

Records [evaluation scores](../concepts.md#evaluation-scores) of a run, between 0 and
1. `--comment` adds an explanation to them.

```text
$ kubectl kap runs score run-7f3a9c2e1b4d6a80 helpfulness=0.8 accuracy=1
run run-7f3a9c2e1b4d6a80 scored 0.8 for helpfulness
run run-7f3a9c2e1b4d6a80 scored 1 for accuracy
```

### `kubectl kap runs stop RUN_ID`

Stops a run by annotating its agent with `stop.kap.dev/<run ID>`. The sidecars
of the agent deny all further requests of the run; other runs continue. Use
`--reason` to set the reason reported to the agent.

## Steps

### `kubectl kap steps`

Lists recorded steps across runs, most recent first: governed requests, ends
of runs and runtime events.

| Flag | Description |
|---|---|
| `-A`, `--all-namespaces` | List the steps of all namespaces. |
| `--agent` | List only the steps of one agent. |
| `--run` | List only the steps of one run. |
| `--pod` | List only the steps of one pod. |
| `--kind` | List only steps of one kind, such as `ToolCall` or `ProcessExec`. |
| `--denied` | List only denied requests. |
| `--since` | List only steps within a duration, such as `1h`, or since an RFC 3339 time. |
| `--limit` | Maximum number of steps, 50 by default; `0` lists all. |
| `-o`, `--output` | `json` or `yaml` instead of a table. |

```text
$ kubectl kap steps --denied --since 1h
AGE   AGENT    KIND       TARGET                 DECISION                                      RUN
5m    triage   Egress     pypi.org:443           denied (Capability)                           run-7f3a9c2e1b4d6a80
9m    triage   ToolCall   tickets/close_ticket   denied (Policy ticket-safety/no-bulk-close)   run-1c0d8e2f4a6b9375
```

Runtime events of a service agent belong to no run; list them by agent and
pod:

```sh
kubectl kap steps --agent support-assistant --pod support-assistant-6f7c9-2xkqp --kind ProcessExec
```

## Activity

### `kubectl kap activity`

Shows the activity of the agents of a namespace in each hour or day: the runs that ended,
requests, denied requests, tokens and the cost of model calls. Intervals without activity
are left out.

| Flag | Description |
|---|---|
| `-A`, `--all-namespaces` | Show the activity of each namespace. |
| `--agent` | Show only the activity of one agent. |
| `--since` | The duration to show, `24h` by default. |
| `--interval` | `hour` or `day`. By default, periods of more than two days are divided into days. |
| `--time-zone` | Time zone in which days start, such as `Europe/Berlin`; `UTC` by default. |
| `-o`, `--output` | `json` or `yaml` instead of a table. |

```text
$ kubectl kap activity --agent triage --since 96h
START        RUNS   STEPS   DENIALS   TOKENS     COST
2026-12-16   1702   5836    9         5420180    $3.71
2026-12-17   1840   6124    12        5812710    $3.98
2026-12-18   1655   5570    7         5203944    $3.52
2026-12-19   412    1398    2         1288031    $0.87
TOTAL        5609   18928   30        17724865   $12.08
```

## Anomalies

### `kubectl kap anomalies`

Lists behavior that deviates from the agents' recent history, most recent
first; see [Anomalies](../concepts.md#anomalies).

| Flag | Description |
|---|---|
| `-A`, `--all-namespaces` | List the anomalies of all namespaces. |
| `--agent`, `--run` | List the anomalies of one agent or one run. |
| `--type` | `NewAccess` or `RunOutlier`. |
| `--since` | A duration such as `24h`, or an RFC 3339 time. |
| `--limit` | Maximum number of anomalies; `0` lists all. Defaults to 50. |
| `-o` | `json` or `yaml` instead of a table. |

```text
$ kubectl kap anomalies -n shop --since 24h
AGE   AGENT               TYPE         RUN      MESSAGE
12m   support-assistant   NewAccess    7d2e41   First use of tool payments/refund in the agent's recent history
3h    support-assistant   RunOutlier   51c09a   Tool calls: 60, 6.7 times the 95th percentile of the agent's last 214 runs (9)
```

## Approvals

### `kubectl kap approvals`

Lists the tool calls held for [approval](../concepts.md#approvals), most
recently held first. Only pending approvals are listed unless `--state` names
another state, or `all`.

| Flag | Description |
|---|---|
| `-A`, `--all-namespaces` | List the approvals of all namespaces. |
| `--agent` | List the approvals of one agent. |
| `--state` | `Pending` (default), `Approved`, `Denied`, `Expired`, `Canceled` or `all`. |
| `--limit` | Maximum number of approvals; `0` lists all. Defaults to 50. |
| `-o` | `json` or `yaml` instead of a table. |

```text
$ kubectl kap approvals -n shop
NAME               AGENT               TOOL              STATE     REVIEWER   EXPIRES   AGE
3f9c2a7b1e0d4c5a   support-assistant   payments/refund   Pending   -          27m       3m
```

### `kubectl kap approvals show APPROVAL`

Shows a held tool call with its run and the user the run acts for, its arguments, the rules that hold it with
their messages and reviewers, and the decision.

### `kubectl kap approve APPROVAL` and `kubectl kap deny APPROVAL`

Approve or deny a pending approval. `--reason` is recorded with the decision
and, for a denial, returned to the agent:

```sh
kubectl kap approve 3f9c2a7b1e0d4c5a -n shop --reason "verified with the customer"
kubectl kap deny 3f9c2a7b1e0d4c5a -n shop --reason "refunds of this order are disputed"
```

## Policies

### `kubectl kap policy simulate [POLICY]`

Evaluates an AgentPolicy against the recorded requests of the agents that it selects, and
shows those that it would have denied, held for approval or allowed in contrast to what
happened. The policy is read from a file, or from the cluster if no file is given. See
[Testing a policy](policy.md#testing-a-policy) for what is compared.

| Flag | Description |
|---|---|
| `-f`, `--filename` | File that contains the policy, or `-` for the standard input. Other objects in it are skipped. If it has several policies, name one. |
| `--agent` | Evaluate only the requests of one agent. |
| `--since` | The duration to go back, `24h` by default. |
| `-o`, `--output` | `json` or `yaml` instead of a summary. |

```text
$ kubectl kap policy simulate -f guardrails.yaml --since 168h -n shop
Evaluated 18930 requests of 2 agents, from 2026-12-26 09:00 UTC to 2027-01-02 09:00 UTC.

  14      would have been denied
  0       would have been held for approval
  0       were denied or held, and would have been allowed
  3       depend on values that were not recorded
  18913   would have had the same outcome

RULE            ACTION   MATCHED   FAILED   UNDETERMINED
large-refunds   Deny     14        2        3

AGENT     REQUESTS   DENIED   HELD   ALLOWED   UNDETERMINED
billing   6104       0        0      0         3
support   12826      14       0      0         0

Latest requests of each outcome:
OUTCOME        AGE   AGENT     RUN                    KIND       TARGET        RULE
Denied         3h    support   run-7f3a9c2e1b4d6a80   ToolCall   shop/refund   large-refunds
Undetermined   2d    billing   run-5b0e6d1f7c2a9438   ToolCall   shop/refund   large-refunds
```

## Agents

| Command | Effect |
|---|---|
| `kubectl kap suspend AGENT` | Sets `spec.suspend`: managed workloads scale to zero and no new runs start. |
| `kubectl kap resume AGENT` | Clears `spec.suspend`. |
| `kubectl kap quarantine AGENT [--reason R]` | Sets `spec.quarantine`: a NetworkPolicy blocks all traffic of the agent's pods. |
| `kubectl kap release AGENT` | Clears `spec.quarantine`. |

## Rollouts

These commands apply to agents with a
[rollout](../concepts.md#revisions-and-rollouts).

### `kubectl kap rollout status AGENT`

Shows the stable revision and the candidate, the current step, and the outcome of the
gates:

```
Agent:       team-support/support
Phase:       Progressing
Stable:      support-6
Candidate:   support-7
Step:        1 of 2 at 10%, since 25m
Runs:        34 ended, 34 of them during step 1
Message:     34 of 50 runs of the step have ended

GATE      RESULT    VALUE    STABLE   LIMIT    MESSAGE
errors    Passed    1.2      0.9      2.9      -
cost      Passed    0.0121   0.0114   0.0137   -
answers   Pending   0.86     -        -        the candidate has 12 of 20 runs with a score
```

| Flag | Description |
|---|---|
| `--wait` | Wait until the rollout of the agent's current spec ends. The command succeeds when the revision is stable or waits for promotion, and exits with code 1 when it was rejected. |
| `--timeout` | How long to wait, for example `2h`. Without it, the command waits without a limit. |

In a deployment pipeline, use `--wait` after applying the Agent.

### `kubectl kap rollout history AGENT`

Lists the revisions of an agent, the latest first, with their phase and images. To see
the runs of a revision, use `kubectl kap runs --agent AGENT --revision REVISION`.

### `kubectl kap rollout promote AGENT`, `reject AGENT` and `retry AGENT`

`promote` makes the revision of the agent's spec the stable one without waiting for the
remaining steps and gates, and `reject` ends the rollout in progress. `retry` rolls out the
settings of a rejected revision again, as a new revision.

### `kubectl kap rollout undo AGENT`

Replaces the pod template, runtime, grants and limits in the agent's spec with those of an
earlier revision: the stable one if another is being rolled out or was rejected, and
otherwise the one that was stable before. `--to` names another revision. If the agent is
deployed from a repository, revert the change there as well.

## Audit chains

### `kubectl kap audit export AGENT`

Writes the agent's whole audit chain, with the recorded steps and the signed
checkpoints, as JSON to the standard output or to the file named by `-f`.

### `kubectl kap audit verify [AGENT]`

Verifies the audit chain of an agent read from the cluster, or an export named
by `-f`. Public keys are read from the `kap-audit-public-keys` ConfigMap of the
platform namespace, or from a file of PEM-encoded keys named by `--keys`; with
`-f` and `--keys`, verification does not contact the cluster. The command exits
with status 1 if the chain fails verification.

```text
$ kubectl kap audit verify triage
Audit chain of team-a/triage: verified

Records:      1 to 1204 (1204 records)
Checkpoints:  96 valid, the latest attests record 1204 at 2026-12-19T10:05:00Z
```

To verify independently of the cluster, keep a copy of the public keys:

```sh
kubectl -n kap-system get configmap kap-audit-public-keys -o go-template='{{range .data}}{{.}}{{end}}' > audit-keys.pem
kubectl kap audit export triage -f triage-audit.json
kubectl kap audit verify -f triage-audit.json --keys audit-keys.pem
```

## Permissions

| Command | Required permission |
|---|---|
| `runs` | `list` on `runs.records.kap.dev` in the namespace, or cluster-wide with `-A` |
| `runs show`, `runs stop` without `--agent` | `get` on `runs.records.kap.dev` |
| `runs show` | `get` on `agents/runs` in `records.kap.dev` for the agent |
| `runs score` | `create` on `runs/scores` in `records.kap.dev` |
| `steps` | `list` on `steps.records.kap.dev` in the namespace, or cluster-wide with `-A`; with `--agent` alone, `get` on `agents/steps` for the agent |
| `runs stop`, `suspend`, `resume`, `quarantine`, `release` | `patch` on `agents.kap.dev` |
| `rollout status`, `rollout history` | `get` on `agents.kap.dev` and `list` on `agentrevisions.kap.dev` |
| `rollout promote`, `reject`, `retry` and `undo` | These, and `patch` on `agents.kap.dev` |
| `policy simulate` | `create` on `policysimulations` and `list` on `steps` in `records.kap.dev`; without a file, `get` on `agentpolicies.kap.dev` |
| `anomalies` | `list` on `anomalies.records.kap.dev` in the namespace, or cluster-wide with `-A` |
| `approvals`, `approvals show` | `list` or `get` on `approvals.records.kap.dev` |
| `approve`, `deny` | `update` on `approvals/approval` in `records.kap.dev`, and membership in the reviewers of the rules that list reviewers |
| `audit export`, `audit verify` | `get` on `agents/audit` in `records.kap.dev`; `get` on the `kap-audit-public-keys` ConfigMap without `--keys` |

The built-in `view` role grants reading runs and steps, `edit` and `admin` also grant the
agent commands, scoring runs and audit exports.
