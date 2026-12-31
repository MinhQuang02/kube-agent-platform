import type { AgentRevision, GateStatus, RolloutGate, RolloutMeasure } from "@/api/types";

/** A setting that differs between two revisions. */
export interface Change {
  path: string;
  before?: string;
  after?: string;
}

/** The field that identifies the items of a list, in order of preference. */
const identities = ["name", "server", "provider", "agent", "key", "containerPort", "mountPath"];

type Fields = Record<string, unknown>;

const isObject = (v: unknown): v is Fields => typeof v === "object" && v !== null && !Array.isArray(v);

function identityOf(items: unknown[]): string | undefined {
  if (items.length === 0 || !items.every(isObject)) return undefined;
  return identities.find((k) => {
    const values = items.map((i) => i[k]);
    return values.every((v) => v !== undefined) && new Set(values).size === values.length;
  });
}

function text(v: unknown): string | undefined {
  if (v === undefined) return undefined;
  if (Array.isArray(v) && v.every((i) => typeof i !== "object")) return v.join(", ");
  return typeof v === "string" ? v : JSON.stringify(v);
}

function compare(path: string, a: unknown, b: unknown, out: Change[]) {
  if (JSON.stringify(a) === JSON.stringify(b)) return;
  // A group of settings that only one revision has is listed by setting.
  const group = (v: unknown, other: unknown) => (v === undefined && isObject(other) && Object.keys(other).length > 0 ? {} : v);
  if (!path.endsWith("]")) [a, b] = [group(a, b), group(b, a)];
  if (isObject(a) && isObject(b)) {
    for (const k of [...new Set([...Object.keys(a), ...Object.keys(b)])].sort()) {
      compare(path ? `${path}.${k}` : k, a[k], b[k], out);
    }
    return;
  }
  if (Array.isArray(a) && Array.isArray(b)) {
    const id = identityOf(a) ?? identityOf(b);
    if (id && (a.length === 0 || identityOf(a) === id) && (b.length === 0 || identityOf(b) === id)) {
      const find = (list: unknown[], key: unknown) => (list as Fields[]).find((i) => i[id] === key);
      const found = out.length;
      for (const key of new Set([...a, ...b].map((i) => (i as Fields)[id]))) {
        compare(`${path}[${String(key)}]`, find(a, key), find(b, key), out);
      }
      // The same items in another order.
      if (out.length === found) out.push({ path, before: text(a), after: text(b) });
      return;
    }
  }
  out.push({ path, before: text(a), after: text(b) });
}

/** Lists the settings that differ between two revisions of an agent. */
export function revisionChanges(from: AgentRevision, to: AgentRevision): Change[] {
  const settings = ({ agent: _agent, revision: _revision, ...rest }: AgentRevision["spec"]) => rest;
  const out: Change[] = [];
  compare("", settings(from.spec), settings(to.spec), out);
  return out.map((c) => ({ ...c, path: c.path.replace(/^template\.spec\./, "") }));
}

/** The images of a revision's containers. */
export function revisionImages(r: AgentRevision): string[] {
  return (r.spec.template?.spec?.containers ?? []).map((c) => c.image ?? "").filter(Boolean);
}

export const measureLabel: Record<RolloutMeasure, string> = {
  ErrorRate: "Failed calls",
  ToolErrorRate: "Tool errors",
  DenialRate: "Denied requests",
  CostPerRun: "Cost per run",
  TokensPerRun: "Tokens per run",
  StepsPerRun: "Steps per run",
  DurationPerRun: "Duration per run",
  Score: "Score",
};

/** Formats a value of a gate with the unit of its measure. */
export function gateValue(measure: RolloutMeasure | undefined, value: string | undefined): string {
  if (!value) return "-";
  switch (measure) {
    case "ErrorRate":
    case "ToolErrorRate":
    case "DenialRate":
      return `${value}%`;
    case "CostPerRun":
      return `$${value}`;
    case "DurationPerRun":
      return `${value}s`;
    default:
      return value;
  }
}

/** Joins the gates of a rollout with their outcome; a gate that was not analyzed yet is pending. */
export function gateRows(gates: RolloutGate[], results: GateStatus[] | undefined): { gate: RolloutGate; status: GateStatus }[] {
  return gates.map((gate) => ({
    gate,
    status: results?.find((r) => r.name === gate.name) ?? { name: gate.name, result: "Pending", message: "not analyzed yet" },
  }));
}
