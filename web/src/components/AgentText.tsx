import { visibleParts } from "@/lib/visible";

/** Text that an agent wrote, with hidden characters shown as escape sequences. */
export function AgentText({ children }: { children: string }) {
  return (
    <bdi>
      {visibleParts(children).map((p, i) =>
        p.hidden ? (
          <span key={i} title="Hidden character" className="mx-px rounded border border-critical px-0.5 font-mono text-xs text-critical-ink">
            {p.text}
          </span>
        ) : (
          p.text
        ),
      )}
    </bdi>
  );
}
