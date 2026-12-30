import type { ReactNode } from "react";
import { Link } from "react-router";
import { cn } from "@/lib/utils";

/** Links to an agent. A stretched link covers its row, which must be positioned. */
export function AgentLink({
  namespace,
  name,
  children,
  stretched,
}: {
  namespace: string;
  name: string;
  children?: ReactNode;
  stretched?: boolean;
}) {
  return (
    <Link to={`/agents/${namespace}/${name}`} className={cn("font-medium text-link hover:underline", stretched && "after:absolute after:inset-0")}>
      {children ?? name}
    </Link>
  );
}

export function RunLink({ namespace, agent, run }: { namespace: string; agent: string; run: string }) {
  return (
    <Link to={`/runs/${namespace}/${agent}/${run}`} className="font-mono text-xs whitespace-nowrap text-link hover:underline">
      {run}
    </Link>
  );
}
