import { parseAllDocuments, stringify } from "yaml";
import { POLICY_API_VERSION, type AgentPolicy } from "@/api/types";

/** An AgentPolicy read from a manifest. Its spec is validated by the server. */
export interface PolicyManifest {
  namespace?: string;
  name?: string;
  spec: unknown;
}

/** Renders the manifest of a policy, without what the cluster adds to it. */
export function policyManifest(policy: Pick<AgentPolicy, "spec"> & { metadata: { name: string; namespace?: string } }): string {
  const { name, namespace } = policy.metadata;
  const { agentSelector, mode, rules, ...more } = policy.spec;
  const spec = {
    agentSelector,
    mode,
    // The API server orders fields by name, which puts the name of a rule in its middle.
    rules: rules.map(({ name, action, match, when, ...rest }) => ({ name, action, match, when, ...rest })),
    ...more,
  };
  return stringify({ apiVersion: POLICY_API_VERSION, kind: "AgentPolicy", metadata: { name, namespace }, spec }, { lineWidth: 0 });
}

function record(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value) ? (value as Record<string, unknown>) : undefined;
}

function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

/** Reads the AgentPolicy of a YAML or JSON manifest. Other objects in it are skipped. */
export function parsePolicyManifest(manifest: string): PolicyManifest {
  const policies: Record<string, unknown>[] = [];
  for (const doc of parseAllDocuments(manifest)) {
    const error = doc.errors[0];
    if (error) throw new Error(`The manifest is not valid YAML: ${error.message}`);
    const object = record(doc.toJS());
    if (object?.kind === "AgentPolicy" && String(object.apiVersion).startsWith("kap.dev/")) policies.push(object);
  }
  const policy = policies[0];
  if (!policy) throw new Error(`The manifest has no AgentPolicy of ${POLICY_API_VERSION}.`);
  if (policies.length > 1) throw new Error(`The manifest has ${policies.length} policies. Simulate them one at a time.`);
  if (!record(policy.spec)) throw new Error("The policy has no spec.");
  const metadata = record(policy.metadata);
  return { namespace: text(metadata?.namespace), name: text(metadata?.name), spec: policy.spec };
}
