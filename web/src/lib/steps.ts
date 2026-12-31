import type { Step } from "@/api/types";
import { RUNTIME_KINDS } from "@/api/types";
import { humanDuration } from "./format";

/** Describes what a step acted on, like the platform's CLI. */
export function stepTarget(s: Step): string {
  switch (s.kind) {
    case "ModelCall":
      return `${s.provider ?? ""}/${s.model ?? ""}`;
    case "ToolCall":
      return `${s.server ?? ""}/${s.tool ?? ""}`;
    case "AgentCall":
      return s.peer ?? "";
    case "Egress":
    case "NetworkConnect":
      if (!s.port) return s.host ?? "";
      return s.host?.includes(":") ? `[${s.host}]:${s.port}` : `${s.host ?? ""}:${s.port}`;
    case "ProcessExec":
      return s.process ? `${s.process.binary} ${s.process.arguments ?? ""}`.trim() : "";
    case "FileAccess":
      return s.path ?? "";
    default:
      return "";
  }
}

export type Outcome = "allowed" | "approved" | "denied" | "observed" | "ended";

export function stepOutcome(s: Step): Outcome {
  if (s.kind === "RunEnded") return "ended";
  if (RUNTIME_KINDS.includes(s.kind)) return "observed";
  if (s.decision.allowed) return s.approval ? "approved" : "allowed";
  return "denied";
}

/** Describes the approval of a held tool call: approval 3f9c2a7b1e0d4c5a approved by alice after 95s. */
export function approvalDetails(a: NonNullable<Step["approval"]>): string {
  let text = `approval ${a.id} ${a.state.toLowerCase()}`;
  if (a.reviewer) text += ` by ${a.reviewer}`;
  return `${text} after ${humanDuration(a.waitMs)}`;
}

/** Names the layer and rule that denied a step: Policy ticket-safety/no-bulk-close. */
export function deniedBy(s: Step): string {
  if (stepOutcome(s) !== "denied") return "";
  const d = s.decision;
  const parts: string[] = [d.source ?? ""];
  if (d.policy) parts.push(`${d.policy}/${d.rule ?? ""}`);
  else if (d.limit) parts.push(d.limit);
  else if (d.budget) parts.push(d.budget);
  return parts.filter(Boolean).join(" ");
}

/** Summarizes the details of a step for a timeline row. */
export function stepDetails(s: Step): string {
  const parts: string[] = [];
  if (s.fallback) parts.push(`${s.fallback.requestedModel} requested, replaced by budget ${s.fallback.budget}`);
  if (s.kind === "ModelCall" && s.usage) {
    parts.push(`${s.usage.inputTokens}/${s.usage.outputTokens} tokens`);
  }
  if (s.kind === "AgentCall") {
    if (s.method) parts.push(s.method);
    if (s.taskState) parts.push(`task ${s.taskState}`);
  }
  if (s.statusCode) parts.push(`HTTP ${s.statusCode}`);
  // The reason of a denial names the approval already.
  if (s.approval) {
    parts.push(!s.decision.allowed && s.decision.reason?.includes(s.approval.id) ? `waited ${humanDuration(s.approval.waitMs)}` : approvalDetails(s.approval));
  }
  if (s.toolResultError) parts.push("tool error");
  if (s.process) {
    const p = s.process;
    if (s.kind !== "ProcessExec") parts.push(`by ${p.binary}`);
    if (p.container) parts.push(`container ${p.container}`);
    if (p.pid) parts.push(`pid ${p.pid}`);
    parts.push(`uid ${p.uid}`);
  }
  if (s.kind === "FileAccess" && s.operation) parts.unshift(s.operation.toLowerCase());
  if (!s.decision.allowed && s.decision.reason) parts.push(s.decision.reason);
  if (s.error) parts.push(s.error);
  return parts.join(", ");
}
