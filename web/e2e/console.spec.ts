import { expect, test, type Page, type Route } from "@playwright/test";

const RECORDS = "/api/k8s/apis/records.kap.dev/v1beta1";
const KAP = "/api/k8s/apis/kap.dev/v1beta1";

const summary = {
  metadata: { name: "triage", namespace: "team-a" },
  owner: "support-team",
  description: "Triages support tickets",
  mode: "Service",
  workload: "Managed",
  state: "Active",
  ready: true,
  pods: 2,
  models: ["openai/gpt-5-mini"],
  tools: ["tickets/*"],
  hosts: ["api.github.com"],
  lastActivityTime: new Date(Date.now() - 60_000).toISOString(),
  last24Hours: {
    runsEnded: 12,
    steps: 140,
    modelCalls: 80,
    toolCalls: 50,
    egressConnections: 10,
    denials: 3,
    inputTokens: 10_000,
    outputTokens: 2_000,
    costMicros: 1_250_000,
  },
};

type Activity = Partial<typeof summary.last24Hours>;
const other = (namespace: string, name: string, description: string, owner: string, minutes: number, activity: Activity, more = {}) => ({
  ...summary,
  metadata: { name, namespace },
  description,
  owner,
  lastActivityTime: new Date(Date.now() - minutes * 60_000).toISOString(),
  last24Hours: { ...summary.last24Hours, denials: 0, ...activity },
  ...more,
});

const idle = { runsEnded: 0, steps: 0, modelCalls: 0, toolCalls: 0, egressConnections: 0, inputTokens: 0, outputTokens: 0, costMicros: 0 };
const times = (a: typeof summary.last24Hours, n: number) => Object.fromEntries(Object.entries(a).map(([k, v]) => [k, Math.round(v * n)]));

const fleet = [
  summary,
  other("team-a", "refunds", "Prepares refunds for review", "payments", 4, { runsEnded: 41, costMicros: 3_870_000, denials: 1 }, { rollout: "Progressing", pods: 5 }),
  other("team-b", "researcher", "Answers questions from the document store", "knowledge", 2, { runsEnded: 128, costMicros: 9_420_000, inputTokens: 842_000 }, { pods: 3 }),
  other("team-b", "release-notes", "Drafts release notes from merged changes", "developer-tools", 190, { runsEnded: 6, costMicros: 410_000 }, { mode: "Scheduled", pods: 0 }),
  other("platform", "cluster-doctor", "Diagnoses failing workloads", "sre", 35, { runsEnded: 17, costMicros: 2_160_000 }, { workload: "Attached", pods: 1 }),
  other("platform", "backup-auditor", "Checks that backups can be restored", "sre", 600, idle, { ready: false, pods: 0 }),
  other("platform", "invoice-import", "Imports supplier invoices", "finance", 1500, idle, { state: "Suspended", pods: 0 }),
  other("team-c", "web-scout", "Collects public product pages", "growth", 58, { runsEnded: 9, costMicros: 780_000, denials: 212 }, { state: "Quarantined", pods: 1 }),
].map((a) => ({ ...a, last7Days: times(a.last24Hours, 6.4), last30Days: times(a.last24Hours, 25.7) }));

const access = {
  metadata: { name: "triage", namespace: "team-a" },
  observedSince: "2026-12-05T00:00:00Z",
  models: [{ grant: "openai/gpt-5*", endpoint: "https://api.openai.com/v1", allowed: 4210 }],
  tools: [{ grant: "tickets/*", endpoint: "http://tickets.team-a.svc/mcp", allowed: 1714 }],
  agents: [{ grant: "team-b/researcher", endpoint: "http://researcher.team-b.svc:8080", allowed: 212 }],
  hosts: [{ grant: "api.github.com", allowed: 0 }],
  credentials: [{ secret: "openai-key", key: "apiKey", via: "ModelProvider/openai" }],
  secrets: [{ namespace: "team-a", name: "*", verbs: ["get", "list"], via: "RoleBinding/team-a/triage-secrets → Role/secret-reader" }],
  serviceAccounts: ["kap-agent-triage"],
  observed: [
    { kind: "Model", target: "openai/gpt-5-mini", grant: "openai/gpt-5*", allowed: 4210, denied: 0 },
    { kind: "Tool", target: "tickets/close", grant: "tickets/*", allowed: 1714, denied: 0 },
    { kind: "Host", target: "pastebin.com", allowed: 0, denied: 3 },
  ],
  findings: [
    { type: "BroadGrant", kind: "Tool", target: "tickets/*", message: "all tools of ToolServer tickets are granted" },
    { type: "DeniedAccess", kind: "Host", target: "pastebin.com", message: "3 requests denied without a grant" },
    { type: "UnusedGrant", kind: "Host", target: "api.github.com", message: "not used since 2026-12-05" },
  ],
};

const started = Date.now() - 5 * 60_000;
const at = (ms: number) => new Date(started + ms).toISOString();
const run = {
  metadata: { name: "run-1", namespace: "team-a" },
  agent: "triage",
  mode: "Service",
  startedAt: at(0),
  lastStepAt: at(4200),
  summary: { steps: 5, modelCalls: 2, toolCalls: 1, agentCalls: 1, egressConnections: 1, denials: 1, inputTokens: 1200, outputTokens: 300, costMicros: 6310 },
  steps: [
    { id: "a", time: at(0), kind: "ModelCall", namespace: "team-a", agent: "triage", runID: "run-1", provider: "openai", model: "gpt-5-mini", usage: { inputTokens: 600, outputTokens: 150, costMicros: 3155 }, decision: { allowed: true }, statusCode: 200, durationMs: 1400 },
    { id: "b", time: at(1500), kind: "ToolCall", namespace: "team-a", agent: "triage", runID: "run-1", server: "tickets", tool: "close", decision: { allowed: true }, durationMs: 300 },
    { id: "c", time: at(1900), kind: "Egress", namespace: "team-a", agent: "triage", runID: "run-1", host: "pastebin.com", port: 443, decision: { allowed: false, source: "Capability", reason: "host pastebin.com is not granted" }, durationMs: 0 },
    { id: "e", time: at(1950), kind: "AgentCall", namespace: "team-a", agent: "triage", runID: "run-1", peer: "team-b/researcher", peerRun: "run-2", method: "SendMessage", taskState: "completed", decision: { allowed: true }, statusCode: 200, durationMs: 40 },
    { id: "d", time: at(2000), kind: "ModelCall", namespace: "team-a", agent: "triage", runID: "run-1", provider: "openai", model: "gpt-5-mini", usage: { inputTokens: 600, outputTokens: 150, costMicros: 3155 }, decision: { allowed: true }, statusCode: 200, durationMs: 2200 },
  ],
};

const user = { issuer: "https://login.example.com", subject: "8d1f0c52", name: "alexandra.montgomery@example.com" };

const childRun = {
  ...run,
  user,
  metadata: { name: "run-2", namespace: "team-b" },
  agent: "researcher",
  startedAt: at(1960),
  lastStepAt: at(1985),
  endedAt: at(1985),
  summary: { ...run.summary, steps: 2, agentCalls: 0, denials: 0 },
  steps: undefined,
  origin: {
    parent: { namespace: "team-a", agent: "triage", run: "run-1" },
    root: { namespace: "team-a", agent: "triage", run: "run-1" },
    depth: 1,
  },
};

const approval = {
  metadata: { name: "3f9c2a7b1e0d4c5a", namespace: "team-a", creationTimestamp: new Date(Date.now() - 3 * 60_000).toISOString() },
  spec: {
    agent: "triage",
    run: "run-1",
    user,
    toolServer: "tickets",
    tool: "close_all",
    arguments: { queue: "billing", reason: "duplicate of INC-2214" },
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
  status: { state: "Pending", expiresAt: new Date(Date.now() + 27 * 60_000).toISOString() },
};

const anomalies = [
  {
    metadata: { name: "an-1", namespace: "team-a", creationTimestamp: at(1500) },
    agent: "triage",
    run: "run-1",
    type: "NewAccess",
    message: "First use of tool tickets/close_all in the agent's recent history",
    access: { kind: "Tool", target: "tickets/close_all" },
  },
  {
    metadata: { name: "an-2", namespace: "team-a", creationTimestamp: at(-3_600_000) },
    agent: "triage",
    run: "run-0",
    type: "RunOutlier",
    message: "Tool calls: 60, 6.7 times the 95th percentile of the agent's last 214 runs (9)",
    metric: { name: "toolCalls", value: 60, threshold: 27, percentile95: 9, runs: 214 },
  },
];

const revisionOf = (n: number, status: object, image: string, prompt: string, more = {}) => ({
  metadata: { name: `refunds-${n}`, namespace: "team-a", creationTimestamp: at(-(14 - n) * 86_400_000) },
  spec: {
    agent: "refunds",
    revision: n,
    template: { spec: { containers: [{ name: "agent", image, env: [{ name: "SYSTEM_PROMPT", value: prompt }] }] } },
    models: [{ provider: "openai", allow: ["gpt-5-mini"] }],
    tools: [{ server: "payments", allow: ["lookup"] }],
    ...more,
  },
  status,
});

const revisions = [
  revisionOf(5, { phase: "Superseded", promotedAt: at(-9 * 86_400_000) }, "registry.example.com/payments/refunds:2.3.0", "Prepare refunds."),
  revisionOf(6, { phase: "Rejected", rejectedAt: at(-7 * 86_400_000), message: "gate errors failed: 11.4 exceeds the limit of 3" }, "registry.example.com/payments/refunds:2.4.0", "Prepare refunds."),
  revisionOf(7, { phase: "Stable", promotedAt: at(-6 * 86_400_000) }, "registry.example.com/payments/refunds:2.4.1", "Prepare refunds for review. Never issue a refund yourself."),
  revisionOf(
    8,
    {
      phase: "Candidate",
      analysis: {
        observedAt: at(290_000),
        step: 2,
        runs: 118,
        stepRuns: 71,
        stableRuns: 402,
        gates: [
          { name: "errors", result: "Passed", value: "1.2", stableValue: "0.9", limit: "2.9" },
          { name: "cost", result: "Passed", value: "0.0121", stableValue: "0.0114", limit: "0.0137" },
          { name: "answers", result: "Pending", value: "0.86", stableValue: "0.84", limit: "0.8", message: "the candidate has 12 of 20 runs with a score" },
        ],
      },
    },
    "registry.example.com/payments/refunds:2.5.0",
    "Prepare refunds for review. Never issue a refund yourself. Explain the policy that applies to the customer, and quote the paragraph.",
    { tools: [{ server: "payments", allow: ["lookup", "draft_refund"] }], limits: { maxCost: "0.50" } },
  ),
];

const refunds = {
  metadata: { name: "refunds", namespace: "team-a", generation: 12 },
  spec: {
    mode: "Service",
    workload: { template: {} },
    rollout: {
      steps: [{ weight: 10, minRuns: 30 }, { weight: 25, minRuns: 100 }, { weight: 50, minDuration: "2h0m0s" }],
      gates: [
        { name: "errors", measure: "ErrorRate", threshold: "5", maxRegression: "2" },
        { name: "cost", measure: "CostPerRun", maxRegression: "20" },
        { name: "answers", measure: "Score", score: "groundedness", threshold: "0.8", minRuns: 20 },
      ],
      promotion: "Manual",
    },
  },
  status: {
    pods: 5,
    stableRevision: "refunds-7",
    candidateRevision: "refunds-8",
    rollout: { phase: "Progressing", revision: "refunds-8", step: 2, weight: 25, startedAt: at(-3 * 3_600_000), stepStartedAt: at(-48 * 60_000), message: "71 of 100 runs of the step have ended" },
    conditions: [{ type: "RolledOut", status: "False", reason: "Progressing", observedGeneration: 12 }],
  },
};

const simulated = (name: string, evaluated: number, denied: number, held: number, undetermined: number) => ({ name, evaluated, denied, held, allowed: 0, undetermined });
const example = (outcome: string, rule: string, step: string, hours: number, agent: string, target: string) => ({
  outcome, rule, step, time: at(-hours * 3_600_000), agent, runID: `run-${step}f3a9c2e1b4d6a`, kind: "ToolCall", target,
});
const simulation = {
  from: at(-7 * 86_400_000),
  to: at(0),
  ...simulated("", 18_930, 14, 4, 3),
  rules: [
    { name: "review-bulk-close", action: "RequireApproval", matched: 4, failed: 0, undetermined: 0 },
    { name: "no-external-mail", action: "Deny", matched: 14, failed: 2, undetermined: 3 },
  ],
  agents: [simulated("refunds", 6104, 0, 0, 3), simulated("triage", 12_826, 14, 4, 0)],
  examples: [
    example("Denied", "no-external-mail", "7", 3, "triage", "mail/send"),
    example("Held", "review-bulk-close", "4", 9, "triage", "tickets/close_all"),
    example("Denied", "no-external-mail", "2", 31, "triage", "mail/send"),
    example("Undetermined", "no-external-mail", "1", 50, "refunds", "mail/send"),
  ],
};

const policies = [
  {
    metadata: { name: "ticket-safety", namespace: "team-a", creationTimestamp: at(-9 * 86_400_000) },
    spec: {
      mode: "Enforce",
      agentSelector: { matchLabels: { tier: "production" } },
      rules: [
        { name: "review-bulk-close", action: "RequireApproval", match: { tools: ["tickets/close_all"] }, message: "Bulk closes need a support lead." },
        { name: "no-external-mail", action: "Deny", match: { tools: ["mail/send"] }, when: "!tool.arguments.to.endsWith('@example.com')" },
      ],
    },
    status: { matchedAgents: 4, conditions: [{ type: "Ready", status: "True" }] },
  },
  {
    metadata: { name: "large-models", namespace: "platform", creationTimestamp: at(-2 * 86_400_000) },
    spec: { mode: "DryRun", agentSelector: {}, rules: [{ name: "audit-large-models", action: "Audit", match: { models: ["openai/gpt-5"] } }] },
    status: { matchedAgents: 2, conditions: [{ type: "Ready", status: "True" }] },
  },
];

const fallback = (models: { provider: string; replace?: string[]; with: string }[]) => ({ modelFallback: { atPercent: 80, models } });
const falling = { conditions: [{ type: "Ready", status: "True" }, { type: "FallbackActive", status: "True", message: "usage reached 80% of the limit" }] };

const budget = (name: string, cost: string, limit: string, more = {}, spec = {}) => ({
  metadata: { name, namespace: "team-a" },
  spec: { period: "Monthly", limit: { cost: limit }, alertThresholds: [50, 80], ...spec },
  status: { usage: { cost, tokens: 1_204_000 }, matchedAgents: 3, conditions: [{ type: "Ready", status: "True" }], ...more },
});

/** The activity of four busy namespaces and two small ones, with a daily rhythm. */
function activityIntervals(query: URLSearchParams, only?: string) {
  const daily = query.get("interval") === "Day";
  const since = new Date(query.get("since") ?? 0);
  const start = new Date(since);
  start.setMinutes(0, 0, 0);
  if (daily) start.setHours(0);
  const items = [];
  const scale: Record<string, number> = { "team-b": 1, platform: 0.55, "team-a": 0.42, "team-c": 0.2, finance: 0.06, sandbox: 0.03 };
  for (let i = 0; start <= new Date(); i++) {
    const next = new Date(start);
    if (daily) next.setDate(next.getDate() + 1);
    else next.setHours(next.getHours() + 1);
    for (const [namespace, share] of Object.entries(scale)) {
      if (start <= since || (only && namespace !== only)) continue;
      const rhythm = 1 + 0.5 * Math.sin((i + namespace.length) * (daily ? 0.9 : 0.26)) + (i % 5) * 0.04;
      const n = share * rhythm * (daily ? 24 : 1) * (next > new Date() ? 0.4 : 1);
      items.push({
        metadata: { name: start.toISOString(), namespace },
        start: start.toISOString(),
        end: next.toISOString(),
        activity: {
          ...summary.last24Hours,
          runsEnded: Math.round(14 * n),
          steps: Math.round(160 * n),
          modelCalls: Math.round(90 * n),
          toolCalls: Math.round(60 * n),
          egressConnections: Math.round(10 * n),
          denials: namespace === "team-c" && i % 6 === 2 ? Math.round(90 * n) : Math.round(n),
          inputTokens: Math.round(61_000 * n),
          outputTokens: Math.round(9_000 * n),
          costMicros: Math.round(520_000 * n),
        },
      });
    }
    start.setTime(next.getTime());
  }
  return { metadata: {}, items };
}

async function json(route: Route, body: unknown, status = 200) {
  await route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) });
}

/** Serves the console API from fixtures, signed out until a token is posted. */
async function mockBackend(page: Page) {
  let signedIn = false;
  await page.route("**/api/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const key = `${req.method()} ${url.pathname}`;
    expect(req.headers()["x-kap-console"]).toBe("1");
    switch (key) {
      case "GET /api/config":
        return json(route, { auth: "token", version: "v0.12.0 (1a2b3c4)" });
      case "GET /api/session":
        return signedIn ? json(route, { username: "alice" }) : json(route, { message: "not signed in" }, 401);
      case "POST /api/session":
        signedIn = true;
        return json(route, { username: "alice" });
      case "GET /api/k8s/api/v1/namespaces":
        return json(route, { metadata: {}, items: [{ metadata: { name: "team-a" } }] });
      case "POST /api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
        return json(route, { status: { allowed: true } });
      case `GET ${RECORDS}/agentsummaries`:
        return json(route, { metadata: {}, items: fleet });
      case `GET ${RECORDS}/namespaces/team-a/agentsummaries/triage`:
        return json(route, summary);
      case `GET ${KAP}/namespaces/team-a/agents/triage`:
        return json(route, { metadata: { name: "triage", namespace: "team-a" }, spec: { mode: "Service", workload: {} }, status: { pods: 2 } });
      case `GET ${RECORDS}/namespaces/team-a/agentsummaries/refunds`:
        return json(route, fleet[1]);
      case `GET ${KAP}/namespaces/team-a/agents/refunds`:
        return json(route, refunds);
      case `GET ${KAP}/namespaces/team-a/agentrevisions`:
        return json(route, { metadata: {}, items: revisions });
      case `GET ${RECORDS}/namespaces/team-a/agentaccesses/triage`:
        return json(route, access);
      case `GET ${RECORDS}/namespaces/team-a/agents/triage/runs/run-1`:
        return json(route, run);
      case `GET ${RECORDS}/runs`:
        return json(route, { metadata: {}, items: [childRun] });
      case `GET ${RECORDS}/anomalies`:
        return json(route, { metadata: {}, items: anomalies });
      case `GET ${RECORDS}/namespaces/team-a/anomalies`:
        return json(route, { metadata: {}, items: anomalies.slice(0, 1) });
      case `GET ${RECORDS}/approvals`:
        return json(route, { metadata: {}, items: [approval] });
      case `GET ${KAP}/agentpolicies`:
        return json(route, { metadata: {}, items: policies });
      case `GET ${KAP}/namespaces/team-a/agentpolicies/ticket-safety`:
        return json(route, policies[0]);
      case `POST ${RECORDS}/namespaces/team-a/policysimulations`:
        return json(route, { metadata: {}, spec: {}, status: simulation }, 201);
      case `GET ${KAP}/agentbudgets`:
        return json(route, { metadata: {}, items: [budget("support", "31.40", "100"), budget("research", "88.12", "100", falling, fallback([{ provider: "openai", replace: ["gpt-5", "gpt-5.1*"], with: "gpt-5-mini" }])), budget("trial", "20", "20", { conditions: [{ type: "Exhausted", status: "True" }] })] });
      case `GET ${RECORDS}/agentaccesses`:
        return json(route, { metadata: {}, items: [access] });
      case `GET ${RECORDS}/steps`:
        return json(route, { metadata: {}, items: [] });
      case `GET ${RECORDS}/activityintervals`:
        return json(route, activityIntervals(url.searchParams));
      case `GET ${RECORDS}/namespaces/team-a/activityintervals`:
        return json(route, activityIntervals(url.searchParams, "team-a"));
      default:
        return json(route, { message: `${url.pathname} not found` }, 404);
    }
  });
}

let errors: string[] = [];

test.beforeEach(async ({ page }) => {
  errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  page.on("console", (m) => {
    // The signed-out session check is an expected 401.
    if (m.type() === "error" && !m.text().includes("401")) errors.push(m.text());
  });
  await mockBackend(page);
});

test.afterEach(() => {
  expect(errors).toEqual([]);
});

test("signs in and shows the fleet", async ({ page }) => {
  await page.goto("/");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("link", { name: "triage" })).toBeVisible();
  await expect(page.getByRole("columnheader", { name: "Last activity" })).toBeVisible();
  await page.mouse.move(0, 0);
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.screenshot({ path: test.info().outputPath("fleet.png"), fullPage: true });
});

test("shows the sign-in page", async ({ page }) => {
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Sign in to Kube Agent Platform" })).toBeVisible();
  await page.screenshot({ path: test.info().outputPath("sign-in.png"), fullPage: true });
});

test("filters the fleet and links to what needs attention", async ({ page }) => {
  await page.goto("/");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await page.getByRole("group", { name: "State" }).getByRole("button", { name: /Suspended/ }).click();
  await expect(page.getByRole("link", { name: "invoice-import" })).toBeVisible();
  await expect(page.getByRole("link", { name: "triage" })).toBeHidden();
  await page.getByRole("link", { name: "1 tool call awaits approval" }).click();
  await expect(page.getByRole("heading", { name: "Approvals" })).toBeVisible();
});

test("finds agents and pages", async ({ page }) => {
  await page.goto("/budgets");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("heading", { name: "Budgets" })).toBeVisible();
  await page.keyboard.press("ControlOrMeta+k");
  await page.getByRole("combobox").fill("a");
  await expect(page.getByRole("option", { name: /triage/ })).toBeVisible();
  await page.screenshot({ path: test.info().outputPath("search.png") });
  await page.getByRole("combobox").fill("activity");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Activity" })).toBeVisible();
  await page.goBack();
  await expect(page.getByRole("heading", { name: "Budgets" })).toBeVisible();
});

test("keeps the filters of a list when navigating back", async ({ page }) => {
  await page.goto("/");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await page.getByRole("searchbox", { name: "Filter agents" }).fill("triage");
  await page.getByRole("link", { name: "triage" }).click();
  await expect(page.getByRole("heading", { level: 1, name: /triage/ })).toBeVisible();
  await page.goBack();
  await expect(page.getByRole("searchbox", { name: "Filter agents" })).toHaveValue("triage");
  await expect(page.getByRole("link", { name: "researcher" })).toBeHidden();
});

test("charts activity over time", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1200 });
  await page.goto("/activity?period=30d");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  const cost = page.getByRole("group", { name: /^Cost per day by namespace/ });
  await expect(cost.getByTestId("column")).toHaveCount(30);
  await expect(page.getByText("Other namespaces")).toBeVisible();
  await page.screenshot({ path: test.info().outputPath("month.png"), fullPage: true });

  await cost.getByTestId("column").nth(20).hover();
  await expect(cost.getByText("team-b")).toBeVisible();
  await page.screenshot({ path: test.info().outputPath("tooltip.png") });

  await page.getByRole("button", { name: "24 hours" }).click();
  await expect(page).toHaveURL(/\/activity$/);
  await expect(page.getByRole("group", { name: /^Runs per hour/ }).getByTestId("column")).toHaveCount(24);
  await expect(page.getByRole("link", { name: "researcher" })).toBeVisible();
  await page.screenshot({ path: test.info().outputPath("day.png"), fullPage: true });

  await page.getByRole("button", { name: "Show cost as a table" }).click();
  await expect(page.getByRole("table", { name: "Cost per hour by namespace" }).getByRole("columnheader", { name: "Total" })).toBeVisible();
  await page.screenshot({ path: test.info().outputPath("table.png") });

  await page.setViewportSize({ width: 390, height: 2400 });
  await page.getByRole("button", { name: "Show cost as a chart" }).click();
  await page.getByRole("button", { name: "30 days" }).click();
  await expect(cost.getByTestId("column")).toHaveCount(30);
  expect(await page.locator("html").evaluate((e) => e.scrollWidth)).toBeLessThanOrEqual(390);
  await page.screenshot({ path: test.info().outputPath("phone.png"), fullPage: true });
});

test("charts the activity of an agent", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto("/agents/team-a/triage?tab=activity&period=7d");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("group", { name: /^Cost per day\./ }).getByTestId("column")).toHaveCount(7);
  await page.screenshot({ path: test.info().outputPath("agent.png"), fullPage: true });
});

test("keeps the chosen theme", async ({ page }) => {
  await page.goto("/");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await page.getByRole("button", { name: "Account of alice" }).click();
  await page.getByRole("menuitemradio", { name: "Dark" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await page.screenshot({ path: test.info().outputPath("menu.png") });
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
});

test.describe("on a phone", () => {
  test.use({ viewport: { width: 390, height: 844 } });

  test("fits the result of a simulation", async ({ page }) => {
    await page.goto("/policies/team-a/ticket-safety/simulate");
    await page.getByLabel("Token").fill("token");
    await page.getByRole("button", { name: "Sign in" }).click();
    await page.getByRole("button", { name: "Simulate" }).click();
    await expect(page.getByText("Would be held for approval")).toBeInViewport();
    await page.screenshot({ path: test.info().outputPath("result.png") });
    expect(await page.locator("html").evaluate((e) => e.scrollWidth)).toBeLessThanOrEqual(390);
  });

  test("fits the screen and opens the navigation", async ({ page }) => {
    await page.goto("/runs/team-a/triage/run-1");
    await page.getByLabel("Token").fill("token");
    await page.getByRole("button", { name: "Sign in" }).click();
    await expect(page.getByText("pastebin.com:443")).toBeVisible();
    await page.screenshot({ path: test.info().outputPath("run.png") });
    expect(await page.locator("html").evaluate((e) => e.scrollWidth)).toBeLessThanOrEqual(390);
    await page.getByRole("button", { name: "Open navigation" }).click();
    await page.getByRole("link", { name: "Fleet" }).click();
    await expect(page.getByRole("dialog")).toBeHidden();
    await expect(page.getByRole("heading", { name: "Fleet" })).toBeVisible();
    await page.screenshot({ path: test.info().outputPath("fleet.png") });
  });
});

for (const [path, heading, text] of [
  ["/agents/team-a/triage", "triage Active", "Service level objectives"],
  ["/policies", "Policies", "ticket-safety"],
  ["/policies/simulate", "Simulate a policy", "Nothing is applied to the cluster."],
  ["/budgets", "Budgets", "research"],
  ["/access", "Access", "Broad grant"],
  ["/steps", "Steps", "No steps match."],
  ["/audit", "Audit", "Select an agent to verify or export its audit chain."],
] as const) {
  test(`shows ${path}`, async ({ page }) => {
    await page.goto(path);
    await page.getByLabel("Token").fill("token");
    await page.getByRole("button", { name: "Sign in" }).click();
    await expect(page.getByRole("heading", { name: heading, exact: true, level: 1 })).toBeVisible();
    await expect(page.getByText(text).first()).toBeVisible();
    await page.screenshot({ path: test.info().outputPath("page.png") });
  });
}

test("shows a rollout and the history of revisions", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 1500 });
  await page.goto("/agents/team-a/refunds?tab=revisions");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("table", { name: "Gates" }).getByText("The candidate has 12 of 20 runs with a score")).toBeVisible();
  await expect(page.getByRole("table", { name: "Changes" }).getByText("tools[payments].allow")).toBeVisible();
  await expect(page.getByRole("button", { name: "Promote" })).toBeVisible();
  const cutOff = await page.locator("main, main .overflow-x-auto").evaluateAll((all) => all.map((e) => e.scrollWidth - e.clientWidth));
  expect(Math.max(...cutOff)).toBeLessThanOrEqual(0);
  await page.screenshot({ path: test.info().outputPath("rollout.png"), fullPage: true });
  await page.setViewportSize({ width: 390, height: 2000 });
  expect(await page.locator("html").evaluate((e) => e.scrollWidth)).toBeLessThanOrEqual(390);
  await page.screenshot({ path: test.info().outputPath("rollout-phone.png"), fullPage: true });
});

test("simulates a policy", async ({ page }) => {
  await page.goto("/policies/team-a/ticket-safety/simulate");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByLabel("Manifest of the policy")).toHaveValue(/name: ticket-safety/);
  await page.screenshot({ path: test.info().outputPath("manifest.png") });
  await page.getByRole("button", { name: "Simulate" }).click();
  await expect(page.getByText("18 requests would have had another outcome.")).toBeVisible();
  // The result is scrolled into view.
  await expect(page.getByText("Would be held for approval")).toBeInViewport();
  await expect(page.getByRole("heading", { name: "Agents" })).toBeInViewport();
  await page.screenshot({ path: test.info().outputPath("result.png") });
  await page.getByText("The ten latest of each outcome.").scrollIntoViewIfNeeded();
  await page.screenshot({ path: test.info().outputPath("requests.png") });
});

test("draws the access graph", async ({ page }) => {
  await page.goto("/agents/team-a/triage?tab=access");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  const graph = page.getByRole("figure", { name: "Access graph of triage" });
  await expect(graph.locator(".react-flow__node-target")).toHaveCount(11);
  await expect(graph.getByText("pastebin.com")).toBeVisible();
  await expect(page.getByRole("cell", { name: "3 requests denied without a grant" })).toBeVisible();
  await page.screenshot({ path: test.info().outputPath("access.png"), fullPage: true });
});

test("shows a run's timeline", async ({ page }) => {
  await page.goto("/runs/team-a/triage/run-1");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByText("pastebin.com:443")).toBeVisible();
  await expect(page.getByRole("button", { name: "Stop run" })).toBeVisible();
  await expect(page.getByRole("table", { name: "Delegation" }).getByRole("link", { name: "run-2" })).toBeVisible();
  await page.screenshot({ path: test.info().outputPath("run.png"), fullPage: true });
});

test("lists held tool calls for approval", async ({ page }) => {
  await page.goto("/approvals");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByText("tickets/close_all")).toBeVisible();
  await expect(page.getByRole("link", { name: /Approvals\s*1 pending/ })).toBeVisible();
  await expect(page.getByRole("button", { name: "Approve tickets/close_all of triage" })).toBeVisible();
  await page.screenshot({ path: test.info().outputPath("approvals.png"), fullPage: true });
});

test("lists anomalies", async ({ page }) => {
  await page.goto("/anomalies");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByText("First use of tool tickets/close_all in the agent's recent history")).toBeVisible();
  await expect(page.getByRole("cell", { name: "Run outlier" })).toBeVisible();
  await page.screenshot({ path: test.info().outputPath("anomalies.png"), fullPage: true });
});

test("fits the names that clusters use without cutting off columns", async ({ page }) => {
  const ns = "customer-operations";
  const agentName = "incident-summarizer-eu";
  const runID = "f24931d9-4ea8-4ea9-b19c-e0b792ae254c";
  const denied = {
    ...run.steps[1],
    namespace: ns,
    agent: agentName,
    pod: "incident-summarizer-eu-57fb6cd5c4-hv6xn",
    runID,
    server: "customer-notifications",
    tool: "send_email_to_distribution_list",
    approval: { id: "424e09b0652f3903", state: "Pending", waitMs: 30_000 },
    decision: {
      allowed: false,
      source: "Approval",
      policy: `${ns}/email-needs-approval`,
      rule: "outgoing-email",
      reason: "the agent stopped waiting for the approval: approval 424e09b0652f3903 is pending",
    },
  };
  const modelCall = { ...denied, kind: "ModelCall", server: undefined, tool: undefined, approval: undefined, decision: { allowed: true }, provider: "shared-model-gateway", model: "example-org/general-purpose-large-instruct-2026-10" };
  const lists: Record<string, unknown[]> = {
    [`${RECORDS}/agentsummaries`]: [{ ...summary, metadata: { name: agentName, namespace: ns }, owner: "customer-operations-emea", workload: "Attached" }],
    [`${RECORDS}/runs`]: [{ ...run, metadata: { name: runID, namespace: ns }, agent: agentName, user, steps: undefined, summary: { ...run.summary, inputTokens: 1_204_000, costMicros: 12_345_678 } }],
    [`${RECORDS}/steps`]: [
      { metadata: { name: "s1", namespace: ns }, step: denied },
      { metadata: { name: "s2", namespace: ns }, step: modelCall },
    ],
    [`${RECORDS}/anomalies`]: [{ ...anomalies[1], metadata: { ...anomalies[1].metadata, namespace: ns }, agent: agentName, run: runID }],
    [`${RECORDS}/approvals`]: [
      {
        ...approval,
        metadata: { ...approval.metadata, namespace: ns },
        spec: { ...approval.spec, agent: agentName, run: runID, toolServer: denied.server, tool: denied.tool, arguments: { to: "a".repeat(200), body: "First line\n\nSecond line", attachments: [{ name: "report.pdf", url: `https://files.example.com/${"x".repeat(200)}` }] } },
      },
    ],
    [`${KAP}/agentbudgets`]: [{
      ...budget("customer-operations-monthly", "2204.123456", "2500",
        { conditions: [{ type: "FallbackActive", status: "True" }, { type: "Ready", status: "False", reason: "ReplacementUnavailable", message: 'the replacement "gpt-4.1-mini-2025-04-14" of model provider "openai-production" is not granted to: customer-operations-escalation-triage' }] },
        fallback([{ provider: "openai-production", with: "gpt-4.1-mini-2025-04-14" }])),
      metadata: { name: "customer-operations-monthly", namespace: ns },
    }],
  };
  await page.route("**/api/k8s/apis/**", (route) => {
    const items = lists[new URL(route.request().url()).pathname];
    return items && route.request().method() === "GET" ? json(route, { metadata: {}, items }) : route.fallback();
  });
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto("/");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  for (const path of ["/", "/runs", "/steps", "/anomalies", "/approvals", "/budgets"]) {
    await page.goto(path);
    await expect(page.getByRole("main").getByText(ns, { exact: path !== "/approvals" }).first()).toBeVisible();
    const cutOff = await page.locator("main, main .overflow-x-auto").evaluateAll((all) => all.map((e) => e.scrollWidth - e.clientWidth));
    expect(Math.max(...cutOff), `columns cut off on ${path}`).toBeLessThanOrEqual(0);
    await page.screenshot({ path: test.info().outputPath(`long${path.replace("/", "-")}.png`), fullPage: true });
  }
});

test("lists held tool calls on a phone", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/approvals");
  await page.getByLabel("Token").fill("token");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.getByRole("button", { name: "Approve tickets/close_all of triage" })).toBeInViewport({ ratio: 1 });
  await expect(page.getByRole("button", { name: "Deny tickets/close_all of triage" })).toBeInViewport({ ratio: 1 });
  await page.screenshot({ path: test.info().outputPath("approvals-phone.png"), fullPage: true });
});
