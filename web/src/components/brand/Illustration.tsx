import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

export type Art = "agents" | "records" | "approvals" | "anomalies" | "policies" | "budgets" | "search" | "lost";

const line = "var(--kap-line-strong)";
const fill = "var(--kap-raised)";
const accent = "var(--kap-accent)";
const soft = "var(--kap-accent-soft)";

/** A pod: the rounded hexagon of the logo, 44 units wide around its center. */
function Pod({ x, y, scale = 1, stroke = line, paint = fill, dashed }: { x: number; y: number; scale?: number; stroke?: string; paint?: string; dashed?: boolean }) {
  return (
    <path
      d="M0-25 21.7-12.5v25L0 25-21.7 12.5v-25z"
      transform={`translate(${x} ${y}) scale(${scale})`}
      fill={paint}
      stroke={stroke}
      strokeDasharray={dashed ? "5 5" : undefined}
      vectorEffect="non-scaling-stroke"
    />
  );
}

const art: Record<Art, ReactNode> = {
  agents: (
    <>
      <Pod x={36} y={70} scale={0.8} dashed paint="none" />
      <Pod x={124} y={70} scale={0.8} dashed paint="none" />
      <Pod x={80} y={56} scale={1.35} stroke={accent} paint={soft} />
      <path d="M80 44v24M68 56h24" stroke={accent} strokeWidth={3} />
    </>
  ),
  records: (
    <>
      <rect x={24} y={22} width={112} height={76} rx={10} fill={fill} stroke={line} />
      <path d="M42 42h28M42 60h52M42 78h20" stroke={line} />
      <path d="M78 42h40M102 60h16M70 78h32" stroke={accent} strokeWidth={5} />
    </>
  ),
  approvals: (
    <>
      <path d="M14 60h42M104 60h42" stroke={line} strokeDasharray="5 5" />
      <Pod x={80} y={60} scale={1.5} stroke={accent} paint={soft} />
      <path d="M68 60l9 9 16-18" stroke={accent} strokeWidth={4} fill="none" />
      <circle cx={14} cy={60} r={5} fill={fill} stroke={line} />
      <circle cx={146} cy={60} r={5} fill={fill} stroke={line} />
    </>
  ),
  anomalies: (
    <>
      <rect x={16} y={48} width={128} height={30} rx={6} fill={fill} stroke="none" />
      <path d="M16 64c10-10 16 8 26 0s14-6 24 0 14 6 22 0 12-6 20 0 22 4 36-2" stroke={line} fill="none" />
      <circle cx={96} cy={28} r={8} fill={soft} stroke={accent} />
      <path d="M96 40v16" stroke={accent} strokeDasharray="4 5" />
      <path d="M16 98h128" stroke={line} />
    </>
  ),
  policies: (
    <>
      <path d="M12 38h44M12 60h44M12 82h44" stroke={line} />
      <path d="M72 20v80" stroke={accent} strokeWidth={7} />
      <path d="M88 38h44M88 82h44" stroke={accent} />
      <path d="M58 54l-9 12M49 54l9 12" stroke={line} />
      <circle cx={140} cy={38} r={7} fill={soft} stroke={accent} />
      <circle cx={140} cy={82} r={7} fill={soft} stroke={accent} />
    </>
  ),
  budgets: (
    <>
      <path d="M32 88a48 48 0 0 1 96 0" stroke={fill} strokeWidth={14} fill="none" />
      <path d="M32 88a48 48 0 0 1 62-46" stroke={accent} strokeWidth={14} fill="none" />
      <path d="M80 88l16-26" stroke={line} strokeWidth={4} />
      <circle cx={80} cy={88} r={6} fill={fill} stroke={line} />
    </>
  ),
  search: (
    <>
      <rect x={20} y={24} width={96} height={18} rx={6} fill={fill} stroke={line} />
      <rect x={20} y={52} width={96} height={18} rx={6} fill={fill} stroke={line} />
      <rect x={20} y={80} width={96} height={18} rx={6} fill={fill} stroke={line} />
      <circle cx={104} cy={62} r={22} fill={soft} stroke={accent} strokeWidth={3} />
      <path d="M120 78l18 18" stroke={accent} strokeWidth={5} />
    </>
  ),
  lost: (
    <>
      <Pod x={44} y={60} scale={1.1} stroke={accent} paint={soft} />
      <path d="M70 60h18" stroke={accent} />
      <path d="M92 60h18" stroke={line} strokeDasharray="4 6" />
      <Pod x={136} y={60} scale={0.7} dashed paint="none" />
    </>
  ),
};

/** A decorative drawing for pages and lists without content. */
export function Illustration({ name, className }: { name: Art; className?: string }) {
  return (
    <svg
      viewBox="0 0 160 120"
      className={cn("h-24 w-32", className)}
      fill="none"
      strokeWidth={2}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden
    >
      {art[name]}
    </svg>
  );
}
