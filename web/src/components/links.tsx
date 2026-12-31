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

/** Links to an agent, with its namespace below if a list covers several. */
export function AgentCell({ namespace, name, showNamespace }: { namespace: string; name: string; showNamespace?: boolean }) {
  return (
    <div className="whitespace-nowrap">
      <AgentLink namespace={namespace} name={name} />
      {showNamespace && <div className="text-xs text-muted">{namespace}</div>}
    </div>
  );
}

export function RunLink({ namespace, agent, run }: { namespace: string; agent: string; run: string }) {
  return (
    <Link to={`/runs/${namespace}/${agent}/${run}`} className="font-mono text-xs whitespace-nowrap text-link hover:underline">
      {run}
    </Link>
  );
}
