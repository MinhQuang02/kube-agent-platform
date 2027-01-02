import { lazy, Suspense } from "react";
import { useParams } from "react-router";
import { usePolicy } from "@/api/queries";
import type { AgentPolicy } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { PageHeader } from "@/components/PageHeader";
import { Loading, QueryState } from "@/components/ui/state";

// The YAML parser is loaded only when a policy is simulated.
const PolicySimulator = lazy(() => import("@/components/PolicySimulator").then((m) => ({ default: m.PolicySimulator })));

/** What a new policy starts from. */
function example(namespace: string): Pick<AgentPolicy, "metadata" | "spec"> {
  return {
    metadata: { name: "example", namespace },
    spec: {
      agentSelector: {},
      rules: [{ name: "no-deletion", action: "Deny", match: { tools: ["*/delete_*"] }, message: "Agents may not delete data." }],
    },
  };
}

/** Simulates a change of a policy, or a new policy if the address names none. */
export function SimulatePolicyPage() {
  const { namespace, name } = useParams();
  const selected = useNamespace().namespace;
  return (
    <>
      <PageHeader
        crumbs={[{ label: "Policies", to: "/policies" }, ...(namespace && name ? [{ label: name, to: `/policies/${namespace}/${name}` }] : [])]}
        title="Simulate a policy"
        description="Evaluates a policy against the requests that agents made in the past, and shows those whose outcome it would have changed. Nothing is applied to the cluster."
      />
      <Suspense fallback={<Loading />}>
        {namespace && name ? (
          <ExistingPolicy namespace={namespace} name={name} />
        ) : (
          <PolicySimulator key={selected} policy={example(selected ?? "default")} />
        )}
      </Suspense>
    </>
  );
}

function ExistingPolicy({ namespace, name }: { namespace: string; name: string }) {
  const policy = usePolicy(namespace, name);
  return <QueryState query={policy}>{(p) => <PolicySimulator policy={p} />}</QueryState>;
}
