import {
  Background,
  Controls,
  Handle,
  MarkerType,
  Position,
  ReactFlow,
  type Edge,
  type Node,
  type NodeProps,
} from "@xyflow/react";
import "@xyflow/react/dist/style.css";
import { AlertTriangle, Bot, CircleDashed, Globe, KeyRound, Sparkles, UserCog, Wrench, XCircle } from "lucide-react";
import { useMemo, type ComponentType, type CSSProperties } from "react";
import type { AgentAccess, Finding } from "@/api/types";
import { count } from "@/lib/format";
import { cn } from "@/lib/utils";

type Kind = "Agent" | "Peer" | "Model" | "Tool" | "Host" | "Secret" | "ServiceAccount";
type Status = "used" | "unused" | "broad" | "denied" | "observed" | "none";

interface TargetData extends Record<string, unknown> {
  kind: Kind;
  label: string;
  detail?: string;
  status: Status;
  note?: string;
}

interface SectionData extends Record<string, unknown> {
  label: string;
}

const kindIcons: Record<Kind, ComponentType<{ className?: string }>> = {
  Agent: Bot,
  Peer: Bot,
  Model: Sparkles,
  Tool: Wrench,
  Host: Globe,
  Secret: KeyRound,
  ServiceAccount: UserCog,
};

function TargetNode({ data }: NodeProps<Node<TargetData>>) {
  const Icon = kindIcons[data.kind];
  return (
    <div
      className={cn(
        "w-64 rounded-lg border bg-surface px-3 py-2 text-left shadow-card",
        data.kind === "Agent" ? "border-accent bg-accent-soft" : "border-line-strong",
        data.status === "unused" && "border-dashed",
        data.status === "denied" && "border-critical",
      )}
    >
      {data.kind !== "Agent" && <Handle type="target" position={Position.Left} className="!size-1 !min-h-0 !min-w-0 !border-0 !bg-transparent" />}
      <div className="flex items-center gap-1.5 text-xs font-medium text-ink">
        <Icon className="size-3.5 shrink-0 text-muted" aria-hidden />
        <span className="truncate font-mono" title={data.label}>
          {data.label}
        </span>
      </div>
      {(data.detail || data.note) && (
        <div className="mt-1 flex items-center gap-1 text-[11px] text-muted">
          <StatusIcon status={data.status} />
          <span className="truncate" title={[data.note, data.detail].filter(Boolean).join(" · ")}>
            {[data.note, data.detail].filter(Boolean).join(" · ")}
          </span>
        </div>
      )}
      <Handle type="source" position={Position.Right} className="!size-1 !min-h-0 !min-w-0 !border-0 !bg-transparent" />
    </div>
  );
}

function StatusIcon({ status }: { status: Status }) {
  switch (status) {
    case "denied":
      return <XCircle className="size-3 shrink-0 text-critical" aria-hidden />;
    case "broad":
      return <AlertTriangle className="size-3 shrink-0 text-warning" aria-hidden />;
    case "unused":
      return <CircleDashed className="size-3 shrink-0 text-muted" aria-hidden />;
    default:
      return null;
  }
}

function SectionNode({ data }: NodeProps<Node<SectionData>>) {
  return <div className="text-xs font-semibold text-muted">{data.label}</div>;
}

const nodeTypes = { target: TargetNode, section: SectionNode };

const COLUMN = [0, 340, 700];
const ROW = 64;
const SECTION_GAP = 28;
/** Graphs larger than this are cut, with a note; the tables list everything. */
export const MAX_GRAPH_TARGETS = 150;

function findingIndex(findings: Finding[] | undefined) {
  const index = new Map<string, Finding[]>();
  for (const f of findings ?? []) {
    const key = `${f.kind}|${f.target}`;
    index.set(key, [...(index.get(key) ?? []), f]);
  }
  return index;
}

/** Lays out an agent's access graph: the agent, its grants and the targets observed under them. */
export function accessGraph(access: AgentAccess): { nodes: Node[]; edges: Edge[]; truncated: boolean } {
  const findings = findingIndex(access.findings);
  const nodes: Node[] = [];
  const edges: Edge[] = [];
  const agentID = "agent";
  let y = 0;
  let targets = 0;
  let truncated = false;
  const recorded = access.observedSince !== undefined;

  const target = (id: string, column: number, data: TargetData, at: number) => {
    nodes.push({ id, type: "target", position: { x: COLUMN[column] ?? 0, y: at }, data, draggable: false });
  };
  const edge = (source: string, targetID: string, opts: { denied?: boolean; unused?: boolean; label?: string }) => {
    const color = opts.denied ? "var(--kap-critical)" : opts.unused ? "var(--kap-line-strong)" : "var(--kap-ink-2)";
    edges.push({
      id: `${source}->${targetID}`,
      source,
      target: targetID,
      label: opts.label,
      style: { stroke: color, strokeWidth: 1.5, strokeDasharray: opts.denied || opts.unused ? "4 4" : undefined },
      markerEnd: { type: MarkerType.ArrowClosed, color, width: 14, height: 14 },
      labelStyle: { fontSize: 11, fill: "var(--kap-ink-2)" },
      labelBgStyle: { fill: "var(--kap-surface)" },
    });
  };
  const section = (id: string, label: string) => {
    if (y > 0) y += SECTION_GAP;
    nodes.push({ id, type: "section", position: { x: COLUMN[1] ?? 0, y }, data: { label }, draggable: false, selectable: false });
    y += 24;
  };

  const grantSections: { kind: "Model" | "Tool" | "Agent" | "Host"; label: string; grants: AgentAccess["models"] }[] = [
    { kind: "Model", label: "Models", grants: access.models },
    { kind: "Tool", label: "Tools", grants: access.tools },
    { kind: "Agent", label: "Agents", grants: access.agents },
    { kind: "Host", label: "Egress hosts", grants: access.hosts },
  ];
  for (const s of grantSections) {
    // "Agent" is the node of the graph's own agent.
    const nodeKind: Kind = s.kind === "Agent" ? "Peer" : s.kind;
    const observed = (access.observed ?? []).filter((o) => o.kind === s.kind);
    const ungranted = observed.filter((o) => !o.grant);
    if (!s.grants?.length && !ungranted.length) continue;
    section(`section-${s.kind}`, s.label);
    for (const g of s.grants ?? []) {
      if (targets >= MAX_GRAPH_TARGETS) {
        truncated = true;
        break;
      }
      const id = `${s.kind}:${g.grant}`;
      const fs = findings.get(`${s.kind}|${g.grant}`) ?? [];
      const unused = fs.some((f) => f.type === "UnusedGrant");
      const broad = fs.some((f) => f.type === "BroadGrant");
      const covered = observed.filter((o) => o.grant === g.grant);
      const top = y;
      target(
        id,
        1,
        {
          kind: nodeKind,
          label: g.grant,
          detail: g.endpoint,
          status: unused ? "unused" : broad ? "broad" : "used",
          note: [unused ? "unused" : broad && "broad grant", recorded && !unused && `${count(g.allowed)} allowed`].filter(Boolean).join(" · "),
        },
        top,
      );
      targets++;
      edge(agentID, id, { unused });
      // Targets observed under a grant that names one target are the grant itself.
      const distinct = covered.filter((o) => o.target !== g.grant);
      distinct.forEach((o, i) => {
        const oid = `observed:${s.kind}:${o.target}`;
        target(
          oid,
          2,
          {
            kind: nodeKind,
            label: o.target,
            status: o.denied > 0 ? "denied" : "observed",
            note: o.denied > 0 ? `${count(o.denied)} denied` : undefined,
          },
          top + i * ROW,
        );
        targets++;
        edge(id, oid, { label: `${count(o.allowed)} allowed`, denied: o.allowed === 0 && o.denied > 0 });
      });
      y = top + Math.max(1, distinct.length) * ROW;
    }
    for (const o of ungranted) {
      if (targets >= MAX_GRAPH_TARGETS) {
        truncated = true;
        break;
      }
      const oid = `observed:${s.kind}:${o.target}`;
      target(oid, 2, { kind: nodeKind, label: o.target, status: "denied", note: `${count(o.denied)} denied, no grant` }, y);
      targets++;
      edge(agentID, oid, { denied: true, label: "denied" });
      y += ROW;
    }
  }

  const secrets = [
    ...(access.credentials ?? []).map((c) => ({
      id: `credential:${c.secret}/${c.key}`,
      label: `${access.metadata.namespace}/${c.secret}`,
      detail: `key ${c.key}, used by the platform via ${c.via}`,
      target: `${access.metadata.namespace}/${c.secret}`,
    })),
    ...(access.secrets ?? []).map((s) => ({
      id: `secret:${s.namespace}/${s.name}:${s.via}`,
      label: `${s.namespace || "*"}/${s.name}`,
      detail: `${s.verbs.join(", ")} via ${s.via}`,
      target: `${s.namespace || "*"}/${s.name}`,
    })),
  ];
  if (secrets.length) {
    section("section-Secret", "Secrets");
    for (const s of secrets) {
      if (targets >= MAX_GRAPH_TARGETS) {
        truncated = true;
        break;
      }
      const broad = (findings.get(`Secret|${s.target}`) ?? []).some((f) => f.type === "BroadGrant") || s.label.endsWith("/*");
      target(s.id, 1, { kind: "Secret", label: s.label, detail: s.detail, status: broad ? "broad" : "none", note: broad ? "broad grant" : undefined }, y);
      targets++;
      edge(agentID, s.id, {});
      y += ROW;
    }
  }

  if (access.serviceAccounts?.length) {
    section("section-ServiceAccount", "Service accounts");
    for (const sa of access.serviceAccounts) {
      const id = `sa:${sa}`;
      target(id, 1, { kind: "ServiceAccount", label: sa, status: "none" }, y);
      edge(agentID, id, {});
      y += ROW;
    }
  }

  const agentY = Math.max(0, y / 2 - ROW / 2);
  nodes.unshift({
    id: agentID,
    type: "target",
    position: { x: COLUMN[0] ?? 0, y: agentY },
    data: { kind: "Agent", label: `${access.metadata.namespace}/${access.metadata.name}`, status: "none" } satisfies TargetData,
    draggable: false,
  });
  return { nodes, edges, truncated };
}

/**
 * The access graph of an agent: what it can reach through its grants, secrets
 * and service accounts, and the targets it was observed to request.
 */
export function AccessGraph({ access }: { access: AgentAccess }) {
  const graph = useMemo(() => accessGraph(access), [access]);
  const height = Math.min(860, Math.max(240, (graph.nodes.at(-1)?.position.y ?? 0) + 120));
  if (graph.nodes.length <= 1) {
    return <p className="p-4 text-sm text-muted">The agent has no grants, secrets or service accounts.</p>;
  }
  return (
    <figure aria-label={`Access graph of ${access.metadata.name}`}>
      <div style={{ height }} className="rounded-lg border border-line bg-page">
        <ReactFlow
          nodes={graph.nodes}
          edges={graph.edges}
          nodeTypes={nodeTypes}
          fitView
          fitViewOptions={{ padding: "28px", maxZoom: 1 }}
          minZoom={0.2}
          nodesConnectable={false}
          nodesDraggable={false}
          elementsSelectable={false}
          proOptions={{ hideAttribution: true }}
          style={{ "--xy-background-color": "transparent" } as CSSProperties}
        >
          <Background gap={24} size={1} color="var(--kap-line)" />
          <Controls showInteractive={false} />
        </ReactFlow>
      </div>
      <figcaption className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted">
        <span className="inline-flex items-center gap-1">
          <span className="inline-block h-px w-5 bg-muted" aria-hidden /> grant used
        </span>
        <span className="inline-flex items-center gap-1">
          <CircleDashed className="size-3" aria-hidden /> unused grant
        </span>
        <span className="inline-flex items-center gap-1">
          <AlertTriangle className="size-3 text-warning" aria-hidden /> broad grant
        </span>
        <span className="inline-flex items-center gap-1">
          <XCircle className="size-3 text-critical" aria-hidden /> denied requests
        </span>
        {graph.truncated && <span>Showing the first {MAX_GRAPH_TARGETS} targets; the tables below list all of them.</span>}
      </figcaption>
    </figure>
  );
}
