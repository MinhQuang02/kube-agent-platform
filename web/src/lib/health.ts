import type { AgentState, AgentSummary } from "@/api/types";

/** The state of an agent, with active agents that cannot work yet told apart. */
export type AgentHealth = AgentState | "NotReady";

export function agentHealth(agent: Pick<AgentSummary, "state" | "ready">): AgentHealth {
  return agent.state === "Active" && !agent.ready ? "NotReady" : agent.state;
}
