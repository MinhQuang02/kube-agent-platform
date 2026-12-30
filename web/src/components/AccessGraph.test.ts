import type { AgentAccess } from "@/api/types";
import { MAX_GRAPH_TARGETS, accessGraph } from "./AccessGraph";

const access: AgentAccess = {
  metadata: { name: "triage", namespace: "team-a" },
  observedSince: "2026-12-05T00:00:00Z",
  models: [{ grant: "openai/gpt-5*", endpoint: "https://api.openai.com/v1", allowed: 4210 }],
  tools: [{ grant: "tickets/*", allowed: 10 }],
  agents: [{ grant: "team-b/researcher", endpoint: "http://researcher.team-b.svc:8080", allowed: 7 }],
  hosts: [{ grant: "api.github.com", allowed: 0 }],
  credentials: [{ secret: "openai-key", key: "apiKey", via: "ModelProvider/openai" }],
  secrets: [{ namespace: "team-a", name: "*", verbs: ["get", "list"], via: "RoleBinding/team-a/x → Role/y" }],
  serviceAccounts: ["kap-agent-triage"],
  observed: [
    { kind: "Model", target: "openai/gpt-5-mini", grant: "openai/gpt-5*", allowed: 4210, denied: 0 },
    { kind: "Host", target: "pastebin.com", allowed: 0, denied: 3 },
  ],
  findings: [
    { type: "BroadGrant", kind: "Tool", target: "tickets/*", message: "" },
    { type: "UnusedGrant", kind: "Host", target: "api.github.com", message: "" },
    { type: "DeniedAccess", kind: "Host", target: "pastebin.com", message: "" },
  ],
};

function data(id: string, graph: ReturnType<typeof accessGraph>) {
  return graph.nodes.find((n) => n.id === id)?.data as { status: string; note?: string } | undefined;
}

describe("accessGraph", () => {
  const graph = accessGraph(access);

  it("links the agent to its grants, secrets and service accounts", () => {
    const fromAgent = graph.edges.filter((e) => e.source === "agent").map((e) => e.target);
    expect(fromAgent).toEqual(
      expect.arrayContaining([
        "Model:openai/gpt-5*",
        "Tool:tickets/*",
        "Agent:team-b/researcher",
        "Host:api.github.com",
        "credential:openai-key/apiKey",
        "sa:kap-agent-triage",
      ]),
    );
  });

  it("links observed targets to the grant that covers them", () => {
    const e = graph.edges.find((x) => x.target === "observed:Model:openai/gpt-5-mini");
    expect(e?.source).toBe("Model:openai/gpt-5*");
    expect(e?.label).toBe("4,210 allowed");
  });

  it("marks findings on grants", () => {
    expect(data("Tool:tickets/*", graph)?.status).toBe("broad");
    expect(data("Host:api.github.com", graph)?.status).toBe("unused");
    expect(data("observed:Host:pastebin.com", graph)).toMatchObject({ status: "denied", note: "3 denied, no grant" });
    expect(graph.edges.find((x) => x.target === "observed:Host:pastebin.com")?.source).toBe("agent");
  });

  it("marks broad secret access", () => {
    const secret = graph.nodes.find((n) => n.id.startsWith("secret:team-a/*"));
    expect((secret?.data as { status: string }).status).toBe("broad");
  });

  it("omits allowed counts without recording", () => {
    const g = accessGraph({ ...access, observedSince: undefined, observed: undefined });
    expect(g.edges.find((e) => e.target === "Model:openai/gpt-5*")?.label).toBeUndefined();
  });

  it("cuts large graphs", () => {
    const many = Array.from({ length: MAX_GRAPH_TARGETS + 10 }, (_, i) => ({ grant: `host-${i}.example.com`, allowed: 1 }));
    const g = accessGraph({ metadata: { name: "a", namespace: "b" }, hosts: many });
    expect(g.truncated).toBe(true);
    expect(g.nodes.filter((n) => n.type === "target").length).toBe(MAX_GRAPH_TARGETS + 1);
  });
});
