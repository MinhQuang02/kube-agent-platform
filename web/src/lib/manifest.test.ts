import { parsePolicyManifest, policyManifest } from "./manifest";

const spec = {
  mode: "Enforce" as const,
  rules: [{ name: "refunds", action: "Deny" as const, match: { tools: ["shop/refund"] }, when: 'request.tool.arguments.reason == "a: b" &&\n  request.tool.arguments.amount > 100' }],
};

describe("policy manifests", () => {
  it("reads what it renders", () => {
    const manifest = policyManifest({ metadata: { name: "limits", namespace: "shop" }, spec });
    expect(manifest).toContain("apiVersion: kap.dev/v1beta1\nkind: AgentPolicy\n");
    expect(parsePolicyManifest(manifest)).toEqual({ namespace: "shop", name: "limits", spec });
  });

  it("begins rules with their name", () => {
    const rules = [{ action: "Deny" as const, message: "No.", name: "last", when: "true" }];
    expect(policyManifest({ metadata: { name: "limits" }, spec: { rules } })).toBe(
      "apiVersion: kap.dev/v1beta1\nkind: AgentPolicy\nmetadata:\n  name: limits\nspec:\n  rules:\n    - name: last\n      action: Deny\n      when: \"true\"\n      message: No.\n",
    );
  });

  it("leaves out metadata that the cluster adds", () => {
    const metadata = { name: "limits", namespace: "shop", creationTimestamp: "2026-12-01T00:00:00Z" };
    expect(policyManifest({ metadata, spec })).not.toContain("creationTimestamp");
  });

  it("skips other objects and accepts JSON", () => {
    const other = "kind: ConfigMap\napiVersion: v1\n";
    const policy = JSON.stringify({ apiVersion: "kap.dev/v1alpha1", kind: "AgentPolicy", spec });
    expect(parsePolicyManifest(`${other}---\n${policy}\n---\n`)).toEqual({ namespace: undefined, name: undefined, spec });
  });

  it.each([
    ["", "has no AgentPolicy"],
    ["kind: AgentPolicy\napiVersion: example.com/v1\nspec: {}", "has no AgentPolicy"],
    ["kind: [", "not valid YAML"],
    ["kind: AgentPolicy\napiVersion: kap.dev/v1beta1", "has no spec"],
    ["kind: AgentPolicy\napiVersion: kap.dev/v1beta1\nspec: {}\n---\nkind: AgentPolicy\napiVersion: kap.dev/v1beta1\nspec: {}", "has 2 policies"],
  ])("rejects %j", (manifest, message) => {
    expect(() => parsePolicyManifest(manifest)).toThrow(message);
  });
});
