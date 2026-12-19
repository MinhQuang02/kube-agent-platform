import type { ReactNode } from "react";
import { Link } from "react-router";

export function AgentLink({ namespace, name, children }: { namespace: string; name: string; children?: ReactNode }) {
  return (
    <Link to={`/agents/${namespace}/${name}`} className="font-medium text-link hover:underline">
      {children ?? name}
    </Link>
  );
}

export function RunLink({ namespace, agent, run }: { namespace: string; agent: string; run: string }) {
  return (
    <Link to={`/runs/${namespace}/${agent}/${run}`} className="font-mono text-xs text-link hover:underline">
      {run}
    </Link>
  );
}
