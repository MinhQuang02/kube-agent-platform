import { Link } from "react-router";
import type { RunUser } from "@/api/types";
import { AgentText } from "./AgentText";

/** Names the user that a run acted for, linked to the runs of that user. */
export function UserName({ user }: { user: RunUser }) {
  return (
    <Link
      to={`/runs?user=${encodeURIComponent(user.subject)}`}
      title={`${user.subject}, authenticated by ${user.issuer}`}
      className="text-link hover:underline"
    >
      <AgentText>{user.name || user.subject}</AgentText>
    </Link>
  );
}
