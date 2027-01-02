import { Activity, ChartColumn, FileCheck2, LayoutGrid, ListChecks, PlayCircle, Share2, Shield, UserCheck, Wallet } from "lucide-react";
import type { ComponentType } from "react";

export interface NavItem {
  to: string;
  label: string;
  icon: ComponentType<{ className?: string }>;
  end?: boolean;
}

/** The pages of the console, grouped by what they are for. */
export const navigation: { label: string; items: NavItem[] }[] = [
  {
    label: "Observe",
    items: [
      { to: "/", label: "Fleet", icon: LayoutGrid, end: true },
      { to: "/activity", label: "Activity", icon: ChartColumn },
      { to: "/runs", label: "Runs", icon: PlayCircle },
      { to: "/steps", label: "Steps", icon: ListChecks },
      { to: "/anomalies", label: "Anomalies", icon: Activity },
      { to: "/access", label: "Access", icon: Share2 },
    ],
  },
  {
    label: "Control",
    items: [
      { to: "/approvals", label: "Approvals", icon: UserCheck },
      { to: "/policies", label: "Policies", icon: Shield },
      { to: "/budgets", label: "Budgets", icon: Wallet },
    ],
  },
  { label: "Verify", items: [{ to: "/audit", label: "Audit", icon: FileCheck2 }] },
];
