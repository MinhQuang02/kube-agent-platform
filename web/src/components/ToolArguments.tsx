import { useState } from "react";
import { Button } from "@/components/ui/button";
import { count } from "@/lib/format";
import { cn } from "@/lib/utils";
import { AgentText } from "./AgentText";

/** Shows the arguments of a tool call for review: one row for each argument. */
export function ToolArguments({ value }: { value: unknown }) {
  const [json, setJSON] = useState(false);
  const entries = typeof value === "object" && value !== null && !Array.isArray(value) ? Object.entries(value) : undefined;
  if (entries?.length === 0) return <p className="text-sm text-muted">The call has no arguments.</p>;
  return (
    <div className="rounded-lg border border-line bg-page">
      <div className="flex items-center justify-between gap-2 border-b border-line py-1 pr-1 pl-3">
        <span className="text-xs font-medium text-muted">Arguments</span>
        {entries && (
          <Button variant="ghost" size="sm" className="h-7" aria-pressed={json} onClick={() => setJSON(!json)}>
            {json ? "Show as list" : "Show as JSON"}
          </Button>
        )}
      </div>
      {entries && !json ? (
        <dl className="divide-y divide-line">
          {entries.map(([name, v]) => (
            <div key={name} className="grid gap-x-4 gap-y-1 px-3 py-2 sm:grid-cols-[8rem_minmax(0,1fr)]">
              <dt className="font-mono text-xs leading-5 break-words text-muted">
                <AgentText>{name}</AgentText>
              </dt>
              <dd className="min-w-0">
                <Value value={v} />
              </dd>
            </div>
          ))}
        </dl>
      ) : (
        <div className="p-3">
          <LongText text={JSON.stringify(value, null, 2)} mono />
        </div>
      )}
    </div>
  );
}

/** Strings that would read as another type without quotes. */
const ambiguous = /^\s|\s$|^(true|false|null|[-+]?[\d.]+(e[-+]?\d+)?|[[{].*)$/is;

function Value({ value }: { value: unknown }) {
  if (typeof value !== "string") return <LongText text={JSON.stringify(value, null, 2)} mono />;
  if (value === "") return <span className="text-muted">empty</span>;
  if (!value.includes("\n") && ambiguous.test(value)) return <LongText text={JSON.stringify(value)} mono />;
  return <LongText text={value} />;
}

const MAX_LINES = 12;
const MAX_CHARACTERS = 1000;

/** Shows text with its line breaks, and long text only in part until it is expanded. */
function LongText({ text, mono }: { text: string; mono?: boolean }) {
  const [open, setOpen] = useState(false);
  const short = text.split("\n").slice(0, MAX_LINES).join("\n").slice(0, MAX_CHARACTERS);
  const cut = short.length < text.length;
  return (
    <>
      <div className={cn("break-words whitespace-pre-wrap", mono && "font-mono text-xs leading-5")}>
        <AgentText>{open || !cut ? text : short}</AgentText>
        {cut && !open && "…"}
      </div>
      {cut && (
        <Button size="sm" className="mt-2" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? "Show less" : `Show all ${count(text.length)} characters`}
        </Button>
      )}
    </>
  );
}
