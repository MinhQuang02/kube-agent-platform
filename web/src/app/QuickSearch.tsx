import { Bot, ListChecks, Search } from "lucide-react";
import { Dialog as D } from "radix-ui";
import { useEffect, useId, useMemo, useRef, useState, type ComponentType, type KeyboardEvent } from "react";
import { useNavigate } from "react-router";
import { useAgentSummaries } from "@/api/queries";
import type { AgentSummary } from "@/api/types";
import { cn } from "@/lib/utils";
import { useNamespace } from "./namespace";
import { navigation } from "./navigation";

interface Result {
  to: string;
  label: string;
  detail?: string;
  icon: ComponentType<{ className?: string }>;
}

interface Group {
  label: string;
  results: Result[];
}

const MAX_AGENTS = 8;

const isMac = /mac/i.test(navigator.platform);

/** Opens an agent or a page by a part of its name, with Ctrl+K or ⌘K from everywhere. */
export function QuickSearch() {
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const onKeyDown = (e: globalThis.KeyboardEvent) => {
      if (e.key.toLowerCase() === "k" && (isMac ? e.metaKey : e.ctrlKey) && !e.shiftKey && !e.altKey) {
        e.preventDefault();
        setOpen((o) => !o);
      }
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, []);
  return (
    <D.Root open={open} onOpenChange={setOpen}>
      <D.Trigger
        aria-label="Search"
        aria-keyshortcuts={isMac ? "Meta+K" : "Control+K"}
        className="flex h-9 items-center gap-2 rounded-lg px-2.5 text-sm text-muted hover:bg-raised hover:text-ink md:w-64 md:border md:border-line-strong md:bg-surface"
      >
        <Search className="size-4 shrink-0" aria-hidden />
        <span className="hidden md:block">Search agents and pages</span>
        <kbd className="ml-auto hidden font-sans text-xs md:block">{isMac ? "⌘K" : "Ctrl K"}</kbd>
      </D.Trigger>
      <D.Portal>
        <D.Overlay className="fixed inset-0 z-40 bg-black/50" />
        <D.Content
          aria-describedby={undefined}
          className="fixed top-[12vh] left-1/2 z-50 flex max-h-[70vh] w-[min(36rem,calc(100vw-2rem))] -translate-x-1/2 flex-col overflow-hidden rounded-xl border border-line bg-surface shadow-pop"
        >
          <D.Title className="sr-only">Search</D.Title>
          <SearchBox onDone={() => setOpen(false)} />
        </D.Content>
      </D.Portal>
    </D.Root>
  );
}

function SearchBox({ onDone }: { onDone: () => void }) {
  const { namespace } = useNamespace();
  const agents = useAgentSummaries(namespace);
  const navigate = useNavigate();
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState(0);
  const list = useRef<HTMLDivElement>(null);
  const id = useId();

  const groups = useMemo(() => search(query, agents.data?.items ?? []), [query, agents.data]);
  const results = groups.flatMap((g) => g.results);
  const current = Math.min(selected, results.length - 1);

  useEffect(() => {
    list.current?.querySelector("[aria-selected=true]")?.scrollIntoView({ block: "nearest" });
  }, [current, groups]);

  const openResult = (r: Result | undefined) => {
    if (!r) return;
    onDone();
    void navigate(r.to);
  };
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const step = e.key === "ArrowDown" ? 1 : -1;
      if (results.length) setSelected((current + step + results.length) % results.length);
    } else if (e.key === "Enter" && !e.nativeEvent.isComposing) {
      e.preventDefault();
      openResult(results[current]);
    }
  };

  return (
    <>
      <div className="flex items-center gap-3 border-b border-line px-4">
        <Search className="size-4 shrink-0 text-muted" aria-hidden />
        <input
          autoFocus
          role="combobox"
          aria-label="Search agents and pages"
          aria-expanded
          aria-controls={`${id}-results`}
          aria-activedescendant={results.length ? `${id}-${current}` : undefined}
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            setSelected(0);
          }}
          onKeyDown={onKeyDown}
          placeholder={namespace ? `Agents in ${namespace}, pages and run IDs` : "Agents, pages and run IDs"}
          className="h-12 min-w-0 flex-1 bg-transparent outline-none placeholder:text-muted"
        />
      </div>
      <div ref={list} id={`${id}-results`} role="listbox" aria-label="Results" className="min-h-0 overflow-y-auto p-2">
        {groups.map((g, i) => {
          const offset = groups.slice(0, i).reduce((n, h) => n + h.results.length, 0);
          return (
            <div key={g.label} role="group" aria-label={g.label} className="mb-1 last:mb-0">
              <div className="px-2.5 py-1.5 text-xs font-medium text-muted" aria-hidden>
                {g.label}
              </div>
              {g.results.map((r, j) => (
                <div
                  key={r.to}
                  id={`${id}-${offset + j}`}
                  role="option"
                  aria-selected={offset + j === current}
                  onPointerMove={() => setSelected(offset + j)}
                  onClick={() => openResult(r)}
                  className={cn("flex min-h-9 cursor-pointer items-center gap-2.5 rounded-lg px-2.5 py-1.5", offset + j === current && "bg-accent-soft")}
                >
                  <r.icon className="size-4 shrink-0 text-muted" />
                  <span className="min-w-0 truncate font-medium">{r.label}</span>
                  {r.detail && <span className="ml-auto min-w-0 shrink-0 truncate pl-4 text-xs text-muted">{r.detail}</span>}
                </div>
              ))}
            </div>
          );
        })}
        {!results.length && <p className="px-2.5 py-6 text-center text-muted">{agents.isPending ? "Loading agents…" : "Nothing matches."}</p>}
      </div>
    </>
  );
}

/** Finds the pages and agents that contain every word of a query, and offers a run ID as a filter. */
function search(query: string, agents: AgentSummary[]): Group[] {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  const matches = (...texts: (string | undefined)[]) => words.every((w) => texts.some((t) => t?.toLowerCase().includes(w)));
  const first = words[0] ?? "";
  const rank = (name: string) => (name.startsWith(first) ? 0 : name.includes(first) ? 1 : 2);

  const found = agents
    .filter((a) => matches(a.metadata.name, a.metadata.namespace, a.owner, a.description))
    .sort((a, b) => rank(a.metadata.name) - rank(b.metadata.name) || a.metadata.name.localeCompare(b.metadata.name))
    .slice(0, MAX_AGENTS)
    .map((a) => ({ to: `/agents/${a.metadata.namespace}/${a.metadata.name}`, label: a.metadata.name, detail: a.metadata.namespace, icon: Bot }));
  const pages = navigation.flatMap((g) => g.items).filter((p) => matches(p.label));
  const run = query.trim();

  return [
    { label: "Agents", results: found },
    { label: "Pages", results: pages.map(({ to, label, icon }) => ({ to, label, icon })) },
    {
      label: "Runs",
      // Run IDs have digits; agents choose their form.
      results: /^\S*\d\S*$/.test(run) && run.length >= 4 ? [{ to: `/steps?since=&run=${encodeURIComponent(run)}`, label: `Steps of run ${run}`, icon: ListChecks }] : [],
    },
  ].filter((g) => g.results.length > 0);
}
