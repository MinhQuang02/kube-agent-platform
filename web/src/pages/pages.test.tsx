import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { fakeBackend, renderApp, status, type Call } from "@/test/fake";
import { agent, revisions, rollingOut, run, step, summary } from "@/test/fixtures";

const RECORDS = "/api/k8s/apis/records.kap.dev/v1beta1";
const KAP = "/api/k8s/apis/kap.dev/v1beta1";

describe("sign-in", () => {
  it("signs in with a token and shows the fleet", async () => {
    let signedIn = false;
    const { calls } = fakeBackend({
      "GET /api/session": () => (signedIn ? { username: "alice" } : status(401, { message: "not signed in" })),
      "POST /api/session": () => {
        signedIn = true;
        return { username: "alice" };
      },
      [`GET ${RECORDS}/agentsummaries`]: { metadata: {}, items: [summary] },
    });
    renderApp("/");
    await userEvent.type(await screen.findByLabelText("Token"), "secret-token");
    await userEvent.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByRole("link", { name: "triage" })).toBeInTheDocument();
    const post = calls.find((c) => c.method === "POST" && c.path === "/api/session");
    expect(post?.body).toEqual({ token: "secret-token" });
    expect(post?.headers.get("X-KAP-Console")).toBe("1");
  });

  it("reports a rejected token", async () => {
    fakeBackend({
      "GET /api/session": status(401, { message: "not signed in" }),
      "POST /api/session": status(401, { message: "the token was rejected" }),
    });
    renderApp("/");
    await userEvent.type(await screen.findByLabelText("Token"), "bad");
    await userEvent.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("the token was rejected");
  });

  it("explains a missing proxy credential in header mode", async () => {
    fakeBackend({
      "GET /api/config": { auth: "header", version: "v0" },
      "GET /api/session": status(401, { message: "no credential" }),
    });
    renderApp("/");
    expect(await screen.findByRole("heading", { name: "Not authenticated" })).toBeInTheDocument();
  });
});

describe("activity", () => {
  const hour = Math.floor(Date.now() / 3_600_000) * 3_600_000;
  const interval = (namespace: string, start: number, more: object) => ({
    metadata: { name: `${start}`, namespace },
    start: new Date(start).toISOString(),
    end: new Date(start + 3_600_000).toISOString(),
    activity: { ...summary.last24Hours, ...more },
  });

  it("charts the fleet by namespace and lists the agents that cost most", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/activityintervals`]: {
        metadata: {},
        items: [
          interval("team-a", hour - 7_200_000, { costMicros: 1_500_000, runsEnded: 4 }),
          interval("team-b", hour - 7_200_000, { costMicros: 500_000, runsEnded: 1 }),
          interval("team-b", hour, { costMicros: 250_000, runsEnded: 2 }),
        ],
      },
      [`GET ${RECORDS}/agentsummaries`]: {
        metadata: {},
        items: [summary, { ...summary, metadata: { name: "writer", namespace: "team-b" }, last24Hours: { ...summary.last24Hours, costMicros: 3_750_000 } }],
      },
    });
    renderApp("/activity");
    const chart = await screen.findByRole("group", { name: /^Cost per hour by namespace/ });
    expect(within(chart).getAllByTestId("column")).toHaveLength(24);
    expect(screen.getByText("$2.25")).toBeInTheDocument();
    expect(calls.find((c) => c.path.endsWith("/activityintervals"))?.query.get("interval")).toBe("Hour");

    // The values are also read with the keyboard.
    chart.focus();
    await userEvent.keyboard("{End}{ArrowLeft}{ArrowLeft}");
    expect(await screen.findByText(/\$2\.00, team-a \$1\.50, team-b \$0\.50$/)).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "Show cost as a table" }));
    const table = screen.getByRole("table", { name: "Cost per hour by namespace" });
    expect(within(table).getAllByRole("row")).toHaveLength(25);
    expect(within(table).getAllByRole("row")[1]).toHaveTextContent(/so far.*\$0\.00\$0\.25\$0\.25$/);

    const agents = screen.getAllByRole("link", { name: /^(triage|writer)$/ });
    expect(agents.map((a) => a.textContent)).toEqual(["writer", "triage"]);
    expect(screen.getByText("75%")).toBeInTheDocument();
  });

  it("asks for days in the time zone of the browser", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/activityintervals`]: { metadata: {}, items: [] },
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: agent,
    });
    renderApp("/agents/team-a/triage?tab=activity&period=7d", "team-a");
    const chart = await screen.findByRole("group", { name: /^Runs per day/ });
    expect(within(chart).getAllByTestId("column")).toHaveLength(7);
    const query = calls.find((c) => c.path.endsWith("/activityintervals"))!.query;
    expect(query.get("interval")).toBe("Day");
    expect(query.get("timeZone")).toBeTruthy();
    expect(query.get("labelSelector")).toBe("kap.dev/agent=triage");
  });

  it("reports that nothing is recorded", async () => {
    fakeBackend({
      [`GET ${RECORDS}/activityintervals`]: status(503, { message: "recording is not configured" }),
      [`GET ${RECORDS}/agentsummaries`]: { metadata: {}, items: [] },
    });
    renderApp("/activity");
    expect(await screen.findByRole("alert")).toHaveTextContent("recording is not configured");
  });
});

describe("quick search", () => {
  const writer = { ...summary, metadata: { name: "writer", namespace: "team-b" }, owner: "docs", description: "Writes release notes" };

  it("opens an agent with the keyboard", async () => {
    fakeBackend({
      [`GET ${RECORDS}/agentsummaries`]: { metadata: {}, items: [summary, writer] },
      [`GET ${RECORDS}/namespaces/team-b/agentsummaries/writer`]: writer,
      [`GET ${KAP}/namespaces/team-b/agents/writer`]: { ...agent, metadata: { name: "writer", namespace: "team-b" } },
    });
    renderApp("/budgets");
    await screen.findByRole("heading", { name: "Budgets" });
    await userEvent.keyboard("{Control>}k{/Control}");
    const input = await screen.findByRole("combobox", { name: "Search agents and pages" });
    await userEvent.type(input, "team-b docs");
    expect(await screen.findByRole("option", { name: /writer/ })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByRole("option", { name: /triage/ })).not.toBeInTheDocument();
    await userEvent.keyboard("{Enter}");
    expect(await screen.findByRole("heading", { level: 1, name: /writer/ })).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("opens a page, and the steps of a run by its ID", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/agentsummaries`]: { metadata: {}, items: [summary] },
      [`GET ${RECORDS}/steps`]: { metadata: {}, items: [] },
    });
    renderApp("/");
    await userEvent.click(await screen.findByRole("button", { name: "Search" }));
    await userEvent.type(screen.getByRole("combobox"), "run-7f3a");
    await userEvent.click(screen.getByRole("option", { name: "Steps of run run-7f3a" }));
    expect(await screen.findByRole("heading", { name: "Steps" })).toBeInTheDocument();
    expect(screen.getByLabelText("Run ID")).toHaveValue("run-7f3a");
    const query = calls.find((c) => c.path.endsWith("/steps"))!.query;
    expect(query.get("fieldSelector")).toBe("step.runID=run-7f3a");
    expect(query.has("since")).toBe(false);
  });
});

it("keeps the navigation when a page fails", async () => {
  vi.spyOn(console, "error").mockImplementation(() => undefined);
  fakeBackend({ [`GET ${KAP}/agentbudgets`]: { metadata: {}, items: [{ metadata: { name: "broken" } }] } });
  renderApp("/budgets");
  expect(await screen.findByRole("alert")).toHaveTextContent("The console ran into an unexpected error.");
  expect(screen.getAllByRole("link", { name: "Fleet" }).length).toBeGreaterThan(0);
});

describe("lists", () => {
  it("keeps filters in the URL and reads further pages on request", async () => {
    const more = { ...run, metadata: { ...run.metadata, name: "run-older" } };
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/runs`]: (c: Call) =>
        c.query.get("continue") === "page-2" ? { metadata: {}, items: [more] } : { metadata: { continue: "page-2" }, items: [run] },
    });
    renderApp("/runs?agent=triage&since=1h");
    expect(await screen.findByLabelText("Agent")).toHaveValue("triage");
    expect(screen.getByLabelText("Time range")).toHaveValue("1h");
    expect(await screen.findByText("The 1 most recent runs are shown.")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Load more" }));
    expect(await screen.findByRole("link", { name: "run-older" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: run.metadata.name })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Load more" })).not.toBeInTheDocument();
    const last = calls.filter((c) => c.path.endsWith("/runs")).pop()!.query;
    expect(last.get("labelSelector")).toBe("kap.dev/agent=triage");
    expect(last.get("since")).toBe("1h");
  });

  it("reports that a further page could not be read", async () => {
    fakeBackend({
      [`GET ${RECORDS}/runs`]: (c: Call) =>
        c.query.has("continue") ? status(410, { message: "the continue token is invalid" }) : { metadata: { continue: "page-2" }, items: [run] },
    });
    renderApp("/runs");
    await userEvent.click(await screen.findByRole("button", { name: "Load more" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("the continue token is invalid");
    expect(screen.getByRole("link", { name: run.metadata.name })).toBeInTheDocument();
  });
});

describe("fleet", () => {
  it("shows fleets that the server lists in several pages", async () => {
    fakeBackend({
      [`GET ${RECORDS}/agentsummaries`]: (c: Call) =>
        c.query.get("continue") === "page-2"
          ? { metadata: {}, items: [{ ...summary, metadata: { name: "writer", namespace: "team-b" } }] }
          : { metadata: { continue: "page-2" }, items: [summary] },
    });
    renderApp("/");
    expect(await screen.findByRole("link", { name: "writer" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "triage" })).toBeInTheDocument();
    expect(screen.getByText(/^2 of 2 agents/)).toBeInTheDocument();
  });

  it("lists agents with their activity and filters them", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries`]: {
        metadata: {},
        items: [summary, { ...summary, metadata: { name: "writer", namespace: "team-a" }, state: "Quarantined", owner: "docs" }],
      },
    });
    renderApp("/", "team-a");
    expect(await screen.findByRole("link", { name: "triage" })).toBeInTheDocument();
    expect(screen.getAllByText("$1.25").length).toBeGreaterThan(0);
    expect(within(screen.getByRole("table")).getByText("Quarantined")).toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("Filter agents"), "docs");
    expect(screen.queryByRole("link", { name: "triage" })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "writer" })).toBeInTheDocument();
  });

  it("points to agents that are not ready", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries`]: {
        metadata: {},
        items: [
          summary,
          { ...summary, metadata: { name: "writer", namespace: "team-a" }, ready: false, pods: 0 },
          { ...summary, metadata: { name: "paused", namespace: "team-a" }, ready: false, state: "Suspended" },
        ],
      },
    });
    renderApp("/", "team-a");
    expect(await screen.findByText("1 active · 1 not ready · 1 suspended · 0 quarantined")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "1 agent is not ready" }));
    expect(screen.getByRole("link", { name: "writer" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "triage" })).not.toBeInTheDocument();
    expect(within(screen.getByRole("table")).getByText("Not ready")).toBeInTheDocument();
  });

  it("points to revisions that await promotion", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries`]: {
        metadata: {},
        items: [
          { ...summary, rollout: "AwaitingPromotion" },
          { ...summary, metadata: { name: "writer", namespace: "team-a" }, rollout: "Complete" },
        ],
      },
    });
    renderApp("/", "team-a");
    expect(await screen.findByRole("link", { name: "The new revision of triage awaits promotion" })).toHaveAttribute(
      "href",
      "/agents/team-a/triage?tab=revisions",
    );
    expect(within(screen.getByRole("table")).getAllByText("Awaits promotion")).toHaveLength(1);
  });

  it("shows API errors", async () => {
    fakeBackend({
      [`GET ${RECORDS}/agentsummaries`]: status(403, { message: "agentsummaries is forbidden", reason: "Forbidden" }),
    });
    renderApp("/");
    expect(await screen.findByRole("alert")).toHaveTextContent("Forbidden: agentsummaries is forbidden");
  });
});

describe("agent", () => {
  it("quarantines an agent with a reason", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: agent,
      [`PATCH ${KAP}/namespaces/team-a/agents/triage`]: agent,
    });
    renderApp("/agents/team-a/triage");
    await userEvent.click(await screen.findByRole("button", { name: "Quarantine" }));
    const dialog = await screen.findByRole("dialog");
    const reason = within(dialog).getByLabelText("Reason");
    await userEvent.clear(reason);
    await userEvent.type(reason, "exfiltration attempt");
    await userEvent.click(within(dialog).getByRole("button", { name: "Quarantine" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    const patch = calls.find((c) => c.method === "PATCH");
    expect(patch?.headers.get("Content-Type")).toBe("application/merge-patch+json");
    expect(patch?.body).toEqual({ spec: { quarantine: { reason: "exfiltration attempt" } } });
  });

  it("shows a rollout with its gates and changes, and promotes the revision", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: rollingOut,
      [`GET ${KAP}/namespaces/team-a/agentrevisions`]: { metadata: {}, items: revisions },
      [`PATCH ${KAP}/namespaces/team-a/agents/triage`]: rollingOut,
    });
    renderApp("/agents/team-a/triage");
    expect(await screen.findByText("Waiting: 34 of 50 runs of the step have ended")).toBeInTheDocument();
    expect(screen.getByRole("img", { name: "The new revision does 10% of the work" })).toBeInTheDocument();
    const gates = await screen.findByRole("table", { name: "Gates" });
    expect(within(gates).getByRole("row", { name: /errors Failed calls Passed 1.2% 0.9% 2.9%/ })).toBeInTheDocument();
    expect(within(gates).getByRole("row", { name: /answers Score groundedness Pending - - - Not analyzed yet/ })).toBeInTheDocument();
    const changes = screen.getByRole("table", { name: "Changes" });
    expect(within(changes).getByRole("row", { name: "containers[agent].image triage:1.1 triage:1.2" })).toBeInTheDocument();
    expect(within(changes).getByRole("row", { name: /^tools not set/ })).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "Promote" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("triage-3");
    await userEvent.click(within(dialog).getByRole("button", { name: "Promote" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({
      metadata: { annotations: { "rollout.kap.dev/promote": "triage-3", "rollout.kap.dev/reject": null } },
    });
  });

  it("does not offer decisions on a revision that is out of date", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: { ...rollingOut, metadata: { ...rollingOut.metadata, generation: 5 } },
      [`GET ${KAP}/namespaces/team-a/agentrevisions`]: { metadata: {}, items: revisions },
    });
    renderApp("/agents/team-a/triage");
    expect(await screen.findByRole("table", { name: "Gates" })).toBeInTheDocument();
    expect(await screen.findByRole("button", { name: "Suspend" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Promote" })).not.toBeInTheDocument();
  });

  it("lists the revisions, compares them and shows their runs", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: rollingOut,
      [`GET ${KAP}/namespaces/team-a/agentrevisions`]: { metadata: {}, items: revisions },
      [`GET ${RECORDS}/namespaces/team-a/agents/triage/runs`]: { metadata: {}, items: [run] },
    });
    renderApp("/agents/team-a/triage?tab=revisions");
    const history = await screen.findByRole("table", { name: "Revisions" });
    expect(within(history).getAllByRole("link").map((l) => l.textContent)).toEqual(["triage-3", "triage-2", "triage-1"]);
    await userEvent.click(within(history).getByRole("button", { name: "Compare triage-1 with the stable revision" }));
    const compared = screen.getAllByRole("table", { name: "Changes" }).at(-1) as HTMLElement;
    expect(within(compared).getByRole("row", { name: "containers[agent].image triage:1.1 triage:1.0" })).toBeInTheDocument();

    await userEvent.click(within(history).getByRole("link", { name: "triage-2" }));
    expect(await screen.findByRole("link", { name: "run-1" })).toBeInTheDocument();
    expect(calls.find((c) => c.path.endsWith("/agents/triage/runs"))?.query.get("fieldSelector")).toBe("revision=triage-2");
    await userEvent.click(screen.getByRole("button", { name: "Show all runs" }));
    await waitFor(() => expect(calls.filter((c) => c.path.endsWith("/agents/triage/runs")).at(-1)?.query.has("fieldSelector")).toBe(false));
  });

  it("says why an agent is not ready", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: { ...summary, ready: false, pods: 0 },
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: {
        ...agent,
        status: {
          pods: 0,
          conditions: [{ type: "Ready", status: "False", reason: "WaitingForPods", message: "0 of 1 pods of the Deployment are available" }],
        },
      },
    });
    renderApp("/agents/team-a/triage");
    const notice = (await screen.findByText("This agent is not ready.")).closest("[role=status]") as HTMLElement;
    expect(await within(notice).findByText("0 of 1 pods of the Deployment are available")).toBeInTheDocument();
    expect(within(notice).getByRole("link", { name: "Show its pods and events" })).toHaveAttribute("href", "/agents/team-a/triage?tab=pods");
    expect(screen.getByText("Not ready")).toBeInTheDocument();
  });

  it.each([
    ["2 of 3 sandboxes ready", { warmPool: { name: "triage-0a1b2c3d", size: 3, ready: 2 } }],
    [
      "agent-sandbox is not installed",
      { conditions: [{ type: "WarmPoolReady", status: "False", reason: "AgentSandboxNotInstalled", message: "agent-sandbox is not installed" }] },
    ],
  ])("shows the warm pool of a task agent: %s", async (want, status) => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: { ...summary, mode: "Task" },
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: {
        ...agent,
        spec: { ...agent.spec, mode: "Task", runtime: { warmPool: { size: 3 } } },
        status: { pods: 2, ...status },
      },
    });
    renderApp("/agents/team-a/triage");
    expect((await screen.findByText("Warm pool")).nextElementSibling).toHaveTextContent(want);
  });

  it.each([
    [undefined, "-"],
    [{ maxRunsPerPod: 1 }, "1, further requests wait up to 30s"],
    [{ maxRunsPerPod: 4, maxWait: "5s" }, "4, further requests wait up to 5s"],
  ])("shows the runs per pod", async (concurrency, want) => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: { ...agent, spec: { ...agent.spec, concurrency } },
    });
    renderApp("/agents/team-a/triage");
    expect((await screen.findByText("Runs per pod")).nextElementSibling).toHaveTextContent(want);
  });

  it("scales a managed service agent", async () => {
    const managed = { ...agent, spec: { ...agent.spec, workload: { template: {} }, replicas: 2, concurrency: { maxRunsPerPod: 4 } } };
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: managed,
      [`PATCH ${KAP}/namespaces/team-a/agents/triage`]: managed,
    });
    renderApp("/agents/team-a/triage");
    await userEvent.click(await screen.findByRole("button", { name: "Scale" }));
    const dialog = await screen.findByRole("dialog");
    const pods = within(dialog).getByLabelText("Pods");
    expect(pods).toHaveValue(2);
    expect(within(dialog).getByRole("button", { name: "Scale" })).toBeDisabled();
    await userEvent.clear(pods);
    expect(within(dialog).getByRole("button", { name: "Scale" })).toBeDisabled();
    await userEvent.type(pods, "5");
    expect(within(dialog).getByText("Up to 20 runs at a time")).toBeInTheDocument();
    await userEvent.click(within(dialog).getByRole("button", { name: "Scale" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({ spec: { replicas: 5 } });
  });

  it.each([
    ["an attached agent", { workload: { selector: { matchLabels: { app: "triage" } } } }],
    ["a task agent", { mode: "Task" as const, workload: { template: {} } }],
    ["a suspended agent", { workload: { template: {} }, suspend: true }],
  ])("does not offer to scale %s", async (_, spec) => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: { ...agent, spec: { ...agent.spec, ...spec } },
    });
    renderApp("/agents/team-a/triage");
    expect(await screen.findByRole("button", { name: "Quarantine" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Scale" })).not.toBeInTheDocument();
  });

  it("hides actions the user may not take", async () => {
    fakeBackend({
      "POST /api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews": { status: { allowed: false } },
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: agent,
    });
    renderApp("/agents/team-a/triage");
    expect(await screen.findByText("Triages support tickets", { exact: false })).toBeInTheDocument();
    await waitFor(() => expect(screen.getByText("Run limits")).toBeInTheDocument());
    expect(screen.queryByRole("button", { name: "Suspend" })).not.toBeInTheDocument();
  });

  it("shows what is recorded of an agent that does not declare it", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: agent,
    });
    renderApp("/agents/team-a/triage");
    await waitFor(() => expect(screen.getByText("Payload capture").nextElementSibling).toHaveTextContent("Metadata"));
  });

  it("lists the agent's denied steps", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: agent,
      [`GET ${RECORDS}/namespaces/team-a/agents/triage/steps`]: { metadata: {}, items: [step] },
    });
    renderApp("/agents/team-a/triage?tab=steps");
    expect(await screen.findByText("tickets/close_all")).toBeInTheDocument();
    await userEvent.click(screen.getByLabelText("Denied only"));
    await waitFor(() =>
      expect(calls.some((c) => c.query.get("fieldSelector") === "step.decision.allowed=false")).toBe(true),
    );
  });
});

describe("run", () => {
  it("shows the timeline and stops a running run", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agents/triage/runs/run-1`]: run,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: agent,
      [`PATCH ${KAP}/namespaces/team-a/agents/triage`]: agent,
    });
    renderApp("/runs/team-a/triage/run-1");
    expect(await screen.findByText("openai/gpt-5-mini")).toBeInTheDocument();
    expect(screen.getByText("tickets/close_all")).toBeInTheDocument();
    await userEvent.click(await screen.findByRole("button", { name: "Stop run" }));
    await userEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Stop run" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PATCH")).toBe(true));
    expect(calls.find((c) => c.method === "PATCH")?.body).toEqual({
      metadata: { annotations: { "stop.kap.dev/run-1": "stopped from the console" } },
    });
  });
});

describe("users", () => {
  const user = { issuer: "https://login", subject: "u-1", name: "alice@example.com" };

  it("lists the runs of a user", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/runs`]: { metadata: {}, items: [{ ...run, user }, { ...run, metadata: { name: "run-2", namespace: "team-a" } }] },
    });
    renderApp("/runs?user=u-1");
    expect(await screen.findByRole("link", { name: "alice@example.com" })).toHaveAttribute("href", "/runs?user=u-1");
    const query = () => calls.filter((c) => c.path === `${RECORDS}/runs`).at(-1)?.query.get("fieldSelector");
    expect(query()).toBe("user=u-1");
    const input = screen.getByLabelText("User");
    await userEvent.clear(input);
    await waitFor(() => expect(query()).toBeNull());
    await userEvent.type(input, "ops,a=b");
    await waitFor(() => expect(query()).toBe("user=ops\\,a\\=b"));
  });

  it("names the user of a run", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agents/triage/runs/run-1`]: { ...run, user: { ...user, name: "ali\u202ece" } },
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: agent,
    });
    renderApp("/runs/team-a/triage/run-1");
    expect(await screen.findByText(/on behalf of/)).toBeInTheDocument();
    expect(screen.getByTitle("Hidden character")).toBeInTheDocument();
  });
});

describe("delegation", () => {
  const front = { namespace: "team-a", agent: "front", run: "f1" };
  const delegated = {
    ...run,
    origin: { parent: front, root: front, depth: 1 },
    summary: { ...run.summary, agentCalls: 1 },
    steps: [{ ...step.step, id: "s2", kind: "AgentCall", peer: "team-b/researcher", peerRun: "r1", method: "SendMessage", decision: { allowed: true } }],
  };
  const child = {
    ...run,
    metadata: { name: "r1", namespace: "team-b" },
    agent: "researcher",
    steps: undefined,
    origin: { parent: { namespace: "team-a", agent: "triage", run: "run-1" }, root: front, depth: 2 },
  };

  it("shows the tree of runs across namespaces", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agents/triage/runs/run-1`]: delegated,
      [`GET ${RECORDS}/namespaces/team-a/agents/front/runs/f1`]: status(403, { message: "forbidden", reason: "Forbidden" }),
      [`GET ${RECORDS}/runs`]: { metadata: {}, items: [delegated, child] },
    });
    renderApp("/runs/team-a/triage/run-1");
    const tree = await screen.findByRole("table", { name: "Delegation" });
    const rows = within(tree).getAllByRole("row").slice(1);
    expect(rows.map((r) => within(r).getAllByRole("link")[0]?.textContent)).toEqual(["team-a/front", "team-a/triage", "team-b/researcher"]);
    expect(rows[0]).toHaveTextContent("Not readable");
    expect(rows[1]).toHaveAttribute("aria-current", "true");
    expect(within(rows[2] as HTMLElement).getByRole("link", { name: "r1" })).toHaveAttribute("href", "/runs/team-b/researcher/r1");
    expect(calls.find((c) => c.path === `${RECORDS}/runs`)?.query.get("fieldSelector")).toBe(
      "origin.root.namespace=team-a,origin.root.agent=front,origin.root.run=f1",
    );
  });

  it("falls back to the runs of the namespace", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agents/triage/runs/run-1`]: delegated,
      [`GET ${RECORDS}/runs`]: status(403, { message: "forbidden", reason: "Forbidden" }),
      [`GET ${RECORDS}/namespaces/team-a/runs`]: { metadata: {}, items: [delegated] },
    });
    renderApp("/runs/team-a/triage/run-1");
    expect(await screen.findByText(/Runs outside the team-a namespace may be missing/)).toBeInTheDocument();
  });
});

describe("access", () => {
  it("finds the agents that can reach a host", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentaccesses`]: (c) => ({
        metadata: {},
        items: c.query.get("fieldSelector") === "reaches.host=pastebin.com" ? [] : [{ metadata: { name: "triage", namespace: "team-a" } }],
      }),
    });
    renderApp("/access", "team-a");
    expect(await screen.findByRole("link", { name: "triage" })).toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("Target"), "pastebin.com");
    await userEvent.click(screen.getByRole("button", { name: "Find agents" }));
    expect(await screen.findByText("No agent matches.")).toBeInTheDocument();
    expect(calls.some((c) => c.query.get("fieldSelector") === "reaches.host=pastebin.com")).toBe(true);
  });
});

describe("policies", () => {
  it("shows a policy's rules and the steps it matched", async () => {
    fakeBackend({
      [`GET ${KAP}/namespaces/team-a/agentpolicies/safety`]: {
        metadata: { name: "safety", namespace: "team-a" },
        spec: {
          mode: "Enforce",
          agentSelector: { matchLabels: { tier: "prod" } },
          rules: [{ name: "no-bulk-close", action: "Deny", match: { tools: ["tickets/close_all"] }, when: "true" }],
        },
        status: { matchedAgents: 1 },
      },
      [`GET ${RECORDS}/namespaces/team-a/steps`]: { metadata: {}, items: [step] },
    });
    renderApp("/policies/team-a/safety");
    expect(await screen.findByText("no-bulk-close")).toBeInTheDocument();
    expect(screen.getByText("tier=prod")).toBeInTheDocument();
    expect(await screen.findByRole("link", { name: "run-1" })).toBeInTheDocument();
  });
});

describe("policy simulation", () => {
  const policy = {
    metadata: { name: "safety", namespace: "team-a", creationTimestamp: "2026-12-01T00:00:00Z" },
    spec: { mode: "Enforce", agentSelector: { matchLabels: { tier: "prod" } }, rules: [{ name: "no-close", action: "Deny", match: { tools: ["tickets/close"] } }] },
    status: { matchedAgents: 1 },
  };
  const counts = { evaluated: 200, denied: 3, held: 0, allowed: 0, undetermined: 1 };
  const result = {
    from: "2026-12-26T09:00:00Z",
    to: "2027-01-02T09:00:00Z",
    ...counts,
    rules: [{ name: "no-close", action: "Deny", matched: 4, failed: 0, undetermined: 1 }],
    agents: [{ name: "triage", ...counts }],
    examples: [{ outcome: "Denied", rule: "no-close", step: "s1", time: new Date().toISOString(), agent: "triage", runID: "run-1", kind: "ToolCall", target: "tickets/close" }],
  };
  const SIMULATIONS = `POST ${RECORDS}/namespaces/team-a/policysimulations`;
  const editor = () => screen.findByLabelText<HTMLTextAreaElement>("Manifest of the policy", undefined, { timeout: 5000 });

  it("simulates a change of a policy", async () => {
    const { calls } = fakeBackend({
      [`GET ${KAP}/namespaces/team-a/agentpolicies/safety`]: policy,
      [`GET ${RECORDS}/namespaces/team-a/steps`]: { metadata: {}, items: [] },
      [SIMULATIONS]: { metadata: {}, spec: {}, status: result },
    });
    renderApp("/policies/team-a/safety");
    await userEvent.click(await screen.findByRole("link", { name: "Simulate a change" }));
    const manifest = await editor();
    expect(manifest.value).toContain("name: safety");
    expect(manifest.value).not.toContain("creationTimestamp");
    fireEvent.change(manifest, { target: { value: manifest.value.replace("tickets/close", "tickets/*") } });
    await userEvent.click(screen.getByRole("button", { name: "Simulate" }));

    const section = await screen.findByRole("region", { name: "Result" });
    expect(section).toHaveTextContent("3 requests would have had another outcome.");
    expect(section).toHaveTextContent("200 requests of 1 agent");
    expect(section).toHaveTextContent("The outcome of 1 request depends on values that were not recorded");
    expect(within(section).getByText("tickets/close")).toBeInTheDocument();
    expect(within(section).getByRole("link", { name: "run-1" })).toHaveAttribute("href", "/runs/team-a/triage/run-1");
    expect(calls.find((c) => c.path.endsWith("/policysimulations"))?.body).toMatchObject({
      kind: "PolicySimulation",
      spec: { policyName: "safety", period: "168h", policy: { ...policy.spec, rules: [{ name: "no-close", match: { tools: ["tickets/*"] } }] } },
    });
    expect(screen.queryByText(/has changed since this result/)).not.toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "24 hours" }));
    expect(screen.getByText(/has changed since this result/)).toBeInTheDocument();
  });

  it("reports manifests that cannot be simulated", async () => {
    const { calls } = fakeBackend({
      [SIMULATIONS]: status(422, { message: "policy.rules[0].when: undeclared reference to 'tool'", reason: "Invalid" }),
    });
    renderApp("/policies/simulate", "team-a");
    const manifest = await editor();
    expect(manifest.value).toContain("namespace: team-a");
    await userEvent.click(screen.getByRole("button", { name: "Simulate" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("undeclared reference to 'tool'");

    fireEvent.change(manifest, { target: { value: "kind: ConfigMap" } });
    await userEvent.click(screen.getByRole("button", { name: "Simulate" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("has no AgentPolicy");
    expect(calls.filter((c) => c.path.endsWith("/policysimulations"))).toHaveLength(1);
  });

  it("is not offered to users who may not simulate", async () => {
    const { calls } = fakeBackend({
      [`GET ${KAP}/namespaces/team-a/agentpolicies/safety`]: policy,
      [`GET ${RECORDS}/namespaces/team-a/steps`]: { metadata: {}, items: [] },
      "POST /api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews": { status: { allowed: false } },
    });
    renderApp("/policies/team-a/safety");
    expect(await screen.findByText("no-close")).toBeInTheDocument();
    await waitFor(() => expect(calls.some((c) => c.path.endsWith("/selfsubjectaccessreviews"))).toBe(true));
    expect(screen.queryByRole("link", { name: "Simulate a change" })).not.toBeInTheDocument();
  });
});

describe("budgets", () => {
  it("shows consumption against shared limits", async () => {
    fakeBackend({
      [`GET ${KAP}/namespaces/team-a/agentbudgets`]: {
        metadata: {},
        items: [
          {
            metadata: { name: "monthly", namespace: "team-a" },
            spec: { period: "Monthly", limit: { cost: "100" }, alertThresholds: [50, 90] },
            status: { usage: { cost: "60", tokens: 5 }, matchedAgents: 3, conditions: [{ type: "Ready", status: "True" }] },
          },
        ],
      },
    });
    renderApp("/budgets", "team-a");
    const meter = await screen.findByRole("meter", { name: "Cost of monthly" });
    expect(meter).toHaveAttribute("aria-valuenow", "60000000");
    expect(screen.getByText("$60.00 of $100.00")).toBeInTheDocument();
    expect(screen.getByText("60%")).toBeInTheDocument();
  });

  it("shows which models a budget replaces and what prevents it", async () => {
    fakeBackend({
      [`GET ${KAP}/namespaces/team-a/agentbudgets`]: {
        metadata: {},
        items: [
          {
            metadata: { name: "daily", namespace: "team-a" },
            spec: {
              period: "Daily",
              limit: { cost: "10" },
              modelFallback: {
                atPercent: 70,
                models: [
                  { provider: "openai", replace: ["gpt-5"], with: "gpt-5-mini" },
                  { provider: "anthropic", with: "claude-haiku-4-5" },
                ],
              },
            },
            status: {
              usage: { cost: "8" },
              matchedAgents: 2,
              conditions: [
                { type: "FallbackActive", status: "True", reason: "ThresholdReached" },
                { type: "Ready", status: "False", reason: "ReplacementUnavailable", message: "not granted to: triage" },
              ],
            },
          },
        ],
      },
    });
    renderApp("/budgets", "team-a");
    expect(await screen.findByText("Replacing models")).toBeInTheDocument();
    expect(screen.getByText("70%:")).toBeInTheDocument();
    const items = screen.getAllByRole("listitem").map((li) => li.textContent);
    expect(items).toEqual(expect.arrayContaining(["gpt-5 with openai/gpt-5-mini", "all others with anthropic/claude-haiku-4-5"]));
    expect(screen.getByText("ReplacementUnavailable")).toBeInTheDocument();
    expect(screen.getByText("not granted to: triage")).toBeInTheDocument();
  });
});

describe("audit", () => {
  it("verifies an agent's chain", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries`]: { metadata: {}, items: [summary] },
      "GET /api/audit/verify": (c) => ({
        namespace: c.query.get("namespace"),
        agent: c.query.get("agent"),
        firstSeq: 1,
        lastSeq: 120,
        records: 120,
        prunedData: 0,
        checkpoints: 4,
        attestedSeq: 100,
      }),
    });
    renderApp("/audit?agent=team-a/triage", "team-a");
    await userEvent.click(await screen.findByRole("button", { name: "Verify chain" }));
    expect(await screen.findByText("Chain verified")).toBeInTheDocument();
    expect(screen.getByText(/the last 20 records are not yet covered by a checkpoint/)).toBeInTheDocument();
  });

  it("does not call an empty chain verified", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries`]: { metadata: {}, items: [summary] },
      "GET /api/audit/verify": {
        namespace: "team-a",
        agent: "triage",
        firstSeq: 0,
        lastSeq: 0,
        records: 0,
        prunedData: 0,
        checkpoints: 0,
        attestedSeq: 0,
      },
    });
    renderApp("/audit?agent=team-a/triage", "team-a");
    await userEvent.click(await screen.findByRole("button", { name: "Verify chain" }));
    expect(await screen.findByText("triage has no audit records to verify")).toBeInTheDocument();
    expect(screen.queryByText("Chain verified")).not.toBeInTheDocument();
  });

  it("reports problems", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries`]: { metadata: {}, items: [summary] },
      "GET /api/audit/verify": {
        namespace: "team-a",
        agent: "triage",
        firstSeq: 1,
        lastSeq: 3,
        records: 3,
        prunedData: 0,
        checkpoints: 1,
        attestedSeq: 3,
        problems: ["record 2: hash does not match its content"],
      },
    });
    renderApp("/audit?agent=team-a/triage", "team-a");
    await userEvent.click(await screen.findByRole("button", { name: "Verify chain" }));
    expect(await screen.findByText("Verification failed")).toBeInTheDocument();
    expect(screen.getByText("record 2: hash does not match its content")).toBeInTheDocument();
  });
});

describe("routing", () => {
  it("shows a not-found page", async () => {
    fakeBackend({});
    renderApp("/nowhere");
    expect(await screen.findByRole("heading", { name: "Page not found" })).toBeInTheDocument();
  });
});

const approval = {
  metadata: { name: "3f9c2a7b1e0d4c5a", namespace: "team-a", creationTimestamp: new Date(Date.now() - 120_000).toISOString() },
  spec: {
    agent: "triage",
    run: "run-1",
    toolServer: "tickets",
    tool: "close_all",
    arguments: { queue: "billing", count: 140 },
    rules: [
      {
        policy: "ticket-safety",
        rule: "review-bulk-close",
        message: "Bulk closes need a support lead.",
        reviewers: [{ kind: "Group", name: "support-leads" }],
      },
    ],
    timeout: "30m0s",
  },
  status: { state: "Pending", expiresAt: new Date(Date.now() + 28 * 60_000).toISOString() },
};

describe("approvals", () => {
  it("lists pending tool calls and approves one with a reason", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/approvals`]: { metadata: {}, items: [approval] },
      [`PUT ${RECORDS}/namespaces/team-a/approvals/3f9c2a7b1e0d4c5a/approval`]: {
        ...approval,
        status: { ...approval.status, state: "Approved", reviewer: "alice" },
      },
    });
    renderApp("/approvals", "team-a");
    const list = await screen.findByRole("list", { name: "Approvals" });
    expect(within(list).getByRole("heading", { name: "tickets/close_all" })).toBeInTheDocument();
    expect(within(list).getByText("Bulk closes need a support lead.")).toBeInTheDocument();
    expect(within(list).getByText("billing")).toBeInTheDocument();
    expect(within(list).getByText("140")).toBeInTheDocument();
    expect(within(list).getByText(/Expires in 2[78]m/)).toBeInTheDocument();
    await userEvent.click(within(list).getByRole("button", { name: "Show as JSON" }));
    expect(within(list).getByText(/"count": 140/)).toBeInTheDocument();
    expect(calls.find((c) => c.path.endsWith("/approvals"))?.query.get("fieldSelector")).toBe("status.state=Pending");

    await userEvent.click(await screen.findByRole("button", { name: "Approve tickets/close_all of triage" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByLabelText("Reason"), "queue was migrated");
    await userEvent.click(within(dialog).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    const put = calls.find((c) => c.method === "PUT");
    expect(put?.headers.get("Content-Type")).toBe("application/json");
    expect(put?.body).toMatchObject({ kind: "Approval", status: { state: "Approved", reason: "queue was migrated" } });
  });

  it("hides decisions the user may not take and lists decided approvals", async () => {
    const { calls } = fakeBackend({
      "POST /api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews": { status: { allowed: false } },
      [`GET ${RECORDS}/namespaces/team-a/approvals`]: (c) =>
        c.query.get("fieldSelector")
          ? { metadata: {}, items: [approval] }
          : {
              metadata: {},
              items: [
                {
                  ...approval,
                  status: { ...approval.status, state: "Denied", reviewer: "bob", reason: "wrong queue", decidedAt: approval.metadata.creationTimestamp },
                },
              ],
            },
    });
    renderApp("/approvals", "team-a");
    expect(await screen.findByText("tickets/close_all")).toBeInTheDocument();
    await waitFor(() => expect(calls.some((c) => c.path.endsWith("selfsubjectaccessreviews"))).toBe(true));
    expect(screen.queryByRole("button", { name: /Approve/ })).not.toBeInTheDocument();

    await userEvent.selectOptions(screen.getByLabelText("State"), "All states");
    expect(await screen.findByText("wrong queue")).toBeInTheDocument();
    expect(screen.getByText(/^Denied by bob, /)).toBeInTheDocument();
  });

  it("shows what the arguments of a tool call contain", async () => {
    const body = Array.from({ length: 30 }, (_, i) => `line ${i + 1}`).join("\n");
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/approvals`]: {
        metadata: {},
        items: [
          { ...approval, spec: { ...approval.spec, arguments: { to: "a\u202emoc@example", id: "42", cc: "", body } } },
          { ...approval, metadata: { ...approval.metadata, name: "b" }, spec: { ...approval.spec, arguments: undefined, argumentsOmitted: true } },
        ],
      },
    });
    renderApp("/approvals", "team-a");
    // Hidden characters are visible, and strings that look like numbers are quoted.
    expect(await screen.findByText("\\u202e")).toBeInTheDocument();
    expect(screen.getByText('"42"')).toBeInTheDocument();
    expect(screen.getByText("empty")).toBeInTheDocument();
    expect(screen.queryByText(/line 30/)).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Show all 230 characters" }));
    expect(screen.getByText(/line 30/)).toBeInTheDocument();
    expect(screen.getByText(/cannot be reviewed/)).toBeInTheDocument();
  });

  it("shows approved tool calls in run timelines", async () => {
    fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agents/triage/runs/run-1`]: {
        ...run,
        steps: [
          {
            ...step.step,
            decision: { allowed: true },
            approval: { id: "3f9c2a7b1e0d4c5a", state: "Approved", reviewer: "alice", waitMs: 95_000 },
          },
        ],
      },
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: agent,
    });
    renderApp("/runs/team-a/triage/run-1");
    expect(await screen.findByText("approved")).toBeInTheDocument();
    expect(screen.getByText(/approval 3f9c2a7b1e0d4c5a approved by alice after 95s/)).toBeInTheDocument();
  });
});

const anomaly = {
  metadata: { name: "an-1", namespace: "team-a", creationTimestamp: new Date(Date.now() - 300_000).toISOString() },
  agent: "triage",
  run: "run-1",
  type: "NewAccess",
  message: "First use of tool tickets/close_all in the agent's recent history",
  access: { kind: "Tool", target: "tickets/close_all" },
};

describe("anomalies", () => {
  it("lists anomalies and filters them by type", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/anomalies`]: { metadata: {}, items: [anomaly] },
    });
    renderApp("/anomalies", "team-a");
    const table = await screen.findByRole("table");
    expect(within(table).getByText(/First use of tool tickets\/close_all/)).toBeInTheDocument();
    expect(within(table).getByRole("link", { name: "run-1" })).toHaveAttribute("href", "/runs/team-a/triage/run-1");
    await userEvent.selectOptions(screen.getByLabelText("Type"), "Run outlier");
    await waitFor(() => expect(calls.some((c) => c.query.get("fieldSelector") === "type=RunOutlier")).toBe(true));
  });

  it("shows the anomalies of an agent and of a run", async () => {
    const { calls } = fakeBackend({
      [`GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`]: summary,
      [`GET ${KAP}/namespaces/team-a/agents/triage`]: agent,
      [`GET ${RECORDS}/namespaces/team-a/agents/triage/runs/run-1`]: run,
      [`GET ${RECORDS}/namespaces/team-a/anomalies`]: { metadata: {}, items: [anomaly] },
    });
    const { unmount } = renderApp("/agents/team-a/triage?tab=anomalies");
    expect(await screen.findByText(/First use of tool/)).toBeInTheDocument();
    expect(calls.some((c) => c.query.get("labelSelector") === "kap.dev/agent=triage")).toBe(true);
    unmount();
    renderApp("/runs/team-a/triage/run-1");
    expect(within(await screen.findByRole("list", { name: "Anomalies of the run" })).getByText(/First use of tool/)).toBeInTheDocument();
    expect(calls.some((c) => c.query.get("fieldSelector") === "run=run-1")).toBe(true);
  });
});
