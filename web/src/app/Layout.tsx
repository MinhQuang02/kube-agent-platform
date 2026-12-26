import { useQueryClient } from "@tanstack/react-query";
import {
  Activity,
  FileCheck2,
  LayoutGrid,
  ListChecks,
  LogOut,
  PlayCircle,
  Share2,
  Shield,
  UserCheck,
  Wallet,
} from "lucide-react";
import { useState, type ComponentType } from "react";
import { NavLink, Outlet } from "react-router";
import { request } from "@/api/client";
import { useApprovals, useCan, useConfig, useNamespaces, useSession } from "@/api/queries";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { cn } from "@/lib/utils";
import { useNamespace } from "./namespace";

const nav: { to: string; label: string; icon: ComponentType<{ className?: string }>; end?: boolean }[] = [
  { to: "/", label: "Fleet", icon: LayoutGrid, end: true },
  { to: "/runs", label: "Runs", icon: PlayCircle },
  { to: "/steps", label: "Steps", icon: ListChecks },
  { to: "/approvals", label: "Approvals", icon: UserCheck },
  { to: "/anomalies", label: "Anomalies", icon: Activity },
  { to: "/access", label: "Access", icon: Share2 },
  { to: "/policies", label: "Policies", icon: Shield },
  { to: "/budgets", label: "Budgets", icon: Wallet },
  { to: "/audit", label: "Audit", icon: FileCheck2 },
];

export function Layout() {
  return (
    <div className="flex h-full">
      <aside className="flex w-52 shrink-0 flex-col border-r border-line bg-surface">
        <div className="flex h-12 items-center gap-2 border-b border-line px-4">
          <img src="/favicon.svg" alt="" className="size-6" />
          <span className="text-sm font-semibold">Kube Agent Platform</span>
        </div>
        <nav className="flex flex-1 flex-col gap-0.5 p-2" aria-label="Main">
          {nav.map(({ to, label, icon: Icon, end }) => (
            <NavLink
              key={to}
              to={to}
              end={end}
              className={({ isActive }) =>
                cn(
                  "flex items-center gap-2 rounded-md px-2.5 py-1.5 text-sm text-muted hover:bg-raised hover:text-ink",
                  isActive && "bg-raised font-medium text-ink",
                )
              }
            >
              <Icon className="size-4" aria-hidden />
              {label}
              {to === "/approvals" && <PendingApprovals />}
            </NavLink>
          ))}
        </nav>
        <Version />
      </aside>
      <div className="flex min-w-0 flex-1 flex-col">
        <header className="flex h-12 shrink-0 items-center justify-between gap-4 border-b border-line bg-surface px-4">
          <NamespacePicker />
          <UserMenu />
        </header>
        <main className="min-h-0 flex-1 overflow-y-auto">
          <div className="mx-auto max-w-[1400px] p-6">
            <Outlet />
          </div>
        </main>
      </div>
    </div>
  );
}

/** Shows how many tool calls of the selected namespace await a decision. */
function PendingApprovals() {
  const { namespace } = useNamespace();
  const can = useCan({ verb: "list", group: "records.kap.dev", resource: "approvals", namespace });
  const pending = useApprovals(namespace, "Pending", undefined, can.data === true);
  const n = pending.data?.items.length ?? 0;
  if (!n) return null;
  return (
    <span className="ml-auto rounded-full bg-raised px-1.5 text-xs font-medium tabular text-ink">
      {n}
      <span className="sr-only"> pending</span>
    </span>
  );
}

function Version() {
  const config = useConfig();
  return <div className="px-4 py-3 text-xs text-muted">{config.data?.version}</div>;
}

const ALL = "";

function NamespacePicker() {
  const { namespace, setNamespace } = useNamespace();
  const namespaces = useNamespaces();
  const [draft, setDraft] = useState(namespace ?? "");

  if (namespaces.error) {
    // Users who may not list namespaces type the one they work in.
    return (
      <form
        className="flex items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          setNamespace(draft.trim() || undefined);
        }}
      >
        <label htmlFor="namespace" className="text-xs text-muted">
          Namespace
        </label>
        <Input
          id="namespace"
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          placeholder="all namespaces"
          className="w-48"
        />
      </form>
    );
  }
  const names = (namespaces.data?.items ?? []).map((n) => n.metadata.name).sort();
  if (namespace && !names.includes(namespace)) names.unshift(namespace);
  return (
    <div className="flex items-center gap-2">
      <label htmlFor="namespace" className="text-xs text-muted">
        Namespace
      </label>
      <Select
        id="namespace"
        value={namespace ?? ALL}
        onChange={(e) => setNamespace(e.target.value || undefined)}
        className="w-56"
      >
        <option value={ALL}>All namespaces</option>
        {names.map((n) => (
          <option key={n} value={n}>
            {n}
          </option>
        ))}
      </Select>
    </div>
  );
}

function UserMenu() {
  const qc = useQueryClient();
  const session = useSession();
  const config = useConfig();
  const signOut = async () => {
    await request("/api/session", { method: "DELETE" });
    qc.removeQueries({ predicate: (q) => q.queryKey[0] !== "config" && q.queryKey[0] !== "session" });
    await qc.invalidateQueries({ queryKey: ["session"] });
  };
  return (
    <div className="flex items-center gap-3">
      <span className="text-sm" title={session.data?.groups?.join(", ")}>
        {session.data?.username}
      </span>
      {config.data?.auth === "token" && (
        <Button variant="ghost" size="sm" onClick={signOut}>
          <LogOut aria-hidden />
          Sign out
        </Button>
      )}
    </div>
  );
}
