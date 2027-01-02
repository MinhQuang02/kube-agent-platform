import {
  Activity,
  ChartColumn,
  FileCheck2,
  LayoutGrid,
  ListChecks,
  Menu,
  PlayCircle,
  Share2,
  Shield,
  UserCheck,
  Wallet,
} from "lucide-react";
import { Dialog as D } from "radix-ui";
import { useState, type ComponentType } from "react";
import { NavLink, Outlet } from "react-router";
import { useApprovals, useCan, useConfig, useNamespaces } from "@/api/queries";
import { LogoMark } from "@/components/brand/Logo";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { cn } from "@/lib/utils";
import { useNamespace } from "./namespace";
import { UserMenu } from "./UserMenu";

type NavItem = { to: string; label: string; icon: ComponentType<{ className?: string }>; end?: boolean };

const nav: { label: string; items: NavItem[] }[] = [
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

export function Layout() {
  const [menuOpen, setMenuOpen] = useState(false);
  return (
    <div className="flex h-full">
      <a
        href="#content"
        className="sr-only z-50 rounded-lg bg-accent px-3 py-2 text-accent-ink focus:not-sr-only focus:fixed focus:top-2 focus:left-2"
      >
        Skip to content
      </a>
      <aside className="hidden w-60 shrink-0 border-r border-line bg-surface lg:block">
        <Sidebar />
      </aside>
      <div className="flex min-w-0 flex-1 flex-col">
        <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line bg-surface px-4 sm:px-6">
          <D.Root open={menuOpen} onOpenChange={setMenuOpen}>
            <D.Trigger asChild>
              <Button variant="ghost" size="icon" className="-ml-2 lg:hidden" aria-label="Open navigation">
                <Menu aria-hidden />
              </Button>
            </D.Trigger>
            <D.Portal>
              <D.Overlay className="fixed inset-0 z-40 bg-black/50 lg:hidden" />
              <D.Content
                className="fixed inset-y-0 left-0 z-50 w-64 border-r border-line bg-surface shadow-pop lg:hidden"
                aria-describedby={undefined}
              >
                <D.Title className="sr-only">Navigation</D.Title>
                <Sidebar onNavigate={() => setMenuOpen(false)} />
              </D.Content>
            </D.Portal>
          </D.Root>
          <NamespacePicker />
          <div className="ml-auto min-w-0">
            <UserMenu />
          </div>
        </header>
        <main id="content" tabIndex={-1} className="min-h-0 flex-1 overflow-y-auto outline-none">
          <div className="mx-auto max-w-[1440px] p-4 sm:p-6">
            <Outlet />
          </div>
        </main>
      </div>
    </div>
  );
}

function Sidebar({ onNavigate }: { onNavigate?: () => void }) {
  return (
    <div className="flex h-full flex-col">
      <div className="flex h-14 shrink-0 items-center gap-2.5 px-4">
        <LogoMark />
        <span className="font-semibold tracking-tight">Kube Agent Platform</span>
      </div>
      <nav className="flex flex-1 flex-col gap-5 overflow-y-auto px-3 py-3" aria-label="Main">
        {nav.map((group) => (
          <div key={group.label} role="group" aria-label={group.label} className="flex flex-col gap-0.5">
            <div className="px-2.5 pb-1 text-xs font-medium text-muted" aria-hidden>
              {group.label}
            </div>
            {group.items.map(({ to, label, icon: Icon, end }) => (
              <NavLink
                key={to}
                to={to}
                end={end}
                onClick={onNavigate}
                className={({ isActive }) =>
                  cn(
                    "flex h-9 items-center gap-2.5 rounded-lg px-2.5 text-sm",
                    isActive ? "bg-accent-soft font-medium text-link" : "text-muted hover:bg-raised hover:text-ink",
                  )
                }
              >
                <Icon className="size-4" aria-hidden />
                {label}
                {to === "/approvals" && <PendingApprovals />}
              </NavLink>
            ))}
          </div>
        ))}
      </nav>
      <Version />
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
    <span className="ml-auto min-w-5 rounded-full bg-accent px-1.5 text-center text-xs leading-5 font-medium tabular text-accent-ink">
      {n}
      <span className="sr-only"> pending</span>
    </span>
  );
}

function Version() {
  const config = useConfig();
  // The rest of the string, the commit and the build, is detail.
  const [release] = config.data?.version.split(" ") ?? [];
  return (
    <div className="px-5 py-4 text-xs text-muted" title={config.data?.version}>
      {release && `Version ${release}`}
    </div>
  );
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
        <label htmlFor="namespace" className="hidden text-xs font-medium text-muted sm:block">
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
      <label htmlFor="namespace" className="hidden text-xs font-medium text-muted sm:block">
        Namespace
      </label>
      <Select
        id="namespace"
        value={namespace ?? ALL}
        onChange={(e) => setNamespace(e.target.value || undefined)}
        className="w-44 sm:w-56"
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
