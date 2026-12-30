import { Search } from "lucide-react";
import { useState, type FormEvent } from "react";
import { useAccesses } from "@/api/queries";
import type { AgentAccess } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { FindingLabel, findingCounts } from "@/components/AccessDetails";
import { AgentLink } from "@/components/links";
import { PageHeader } from "@/components/PageHeader";
import { Button } from "@/components/ui/button";
import { Card, CardHeader } from "@/components/ui/card";
import { Input, Select } from "@/components/ui/input";
import { Empty, QueryState } from "@/components/ui/state";
import { TBody, TD, TH, THead, TR, Table } from "@/components/ui/table";

/** Fields of the reverse access query, as the records API names them. */
export const reachFields = [
  { value: "reaches.host", label: "Can reach host", placeholder: "api.github.com" },
  { value: "reaches.model", label: "Can call model", placeholder: "openai/gpt-5-mini" },
  { value: "reaches.modelProvider", label: "Can use model provider", placeholder: "openai" },
  { value: "reaches.tool", label: "Can call tool", placeholder: "tickets/close" },
  { value: "reaches.toolServer", label: "Can use tool server", placeholder: "tickets" },
  { value: "reaches.agent", label: "Can call agent", placeholder: "team-b/researcher" },
  { value: "reaches.secret", label: "Can read secret", placeholder: "team-a/billing-db" },
  { value: "uses.host", label: "Connected to host", placeholder: "api.github.com" },
  { value: "uses.model", label: "Called model", placeholder: "openai/gpt-5-mini" },
  { value: "uses.tool", label: "Called tool", placeholder: "tickets/close" },
  { value: "uses.agent", label: "Called agent", placeholder: "team-b/researcher" },
] as const;

export function AccessPage() {
  const { namespace } = useNamespace();
  const [field, setField] = useState<string>(reachFields[0].value);
  const [value, setValue] = useState("");
  const [selector, setSelector] = useState<string>();
  const accesses = useAccesses(namespace, selector);
  const placeholder = reachFields.find((f) => f.value === field)?.placeholder;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const v = value.trim();
    setSelector(v ? `${field}=${v}` : undefined);
  };

  return (
    <>
      <PageHeader
        title="Access"
        description="What each agent can reach through its grants, secrets and Kubernetes permissions, and what it was observed to use."
      />
      <Card>
        <CardHeader
          title={selector ? `Agents matching ${selector}` : "Agents"}
          description="Find the agents that can reach a target, the blast radius of a leaked credential or a compromised tool."
        />
        <form onSubmit={submit} className="flex flex-wrap items-center gap-2 border-b border-line px-4 py-3" role="search">
          <Select value={field} onChange={(e) => setField(e.target.value)} aria-label="Relation">
            {reachFields.map((f) => (
              <option key={f.value} value={f.value}>
                {f.label}
              </option>
            ))}
          </Select>
          <Input value={value} onChange={(e) => setValue(e.target.value)} placeholder={placeholder} aria-label="Target" className="w-72" />
          <Button type="submit" variant="primary">
            <Search aria-hidden />
            Find agents
          </Button>
          {selector && (
            <Button
              type="button"
              variant="ghost"
              onClick={() => {
                setValue("");
                setSelector(undefined);
              }}
            >
              Clear
            </Button>
          )}
        </form>
        <QueryState query={accesses}>
          {(list) => <AccessTable items={list.items} showNamespace={!namespace} filtered={selector !== undefined} />}
        </QueryState>
      </Card>
    </>
  );
}

function AccessTable({ items, showNamespace, filtered }: { items: AgentAccess[]; showNamespace: boolean; filtered: boolean }) {
  if (!items.length) return <Empty art={filtered ? "search" : "agents"}>{filtered ? "No agent matches." : "No agents found."}</Empty>;
  return (
    <Table>
      <THead>
        <tr>
          <TH>Agent</TH>
          {showNamespace && <TH>Namespace</TH>}
          <TH className="text-right">Models</TH>
          <TH className="text-right">Tools</TH>
          <TH className="text-right">Agents</TH>
          <TH className="text-right">Hosts</TH>
          <TH className="text-right">Secrets</TH>
          <TH className="text-right">Credentials</TH>
          <TH>Findings</TH>
        </tr>
      </THead>
      <TBody>
        {items.map((a) => {
          const ns = a.metadata.namespace ?? "";
          const c = findingCounts(a.findings);
          return (
            <TR key={`${ns}/${a.metadata.name}`} className="hover:bg-raised/60">
              <TD>
                <AgentLink namespace={ns} name={a.metadata.name}>
                  {a.metadata.name}
                </AgentLink>
              </TD>
              {showNamespace && <TD className="text-muted">{ns}</TD>}
              <TD className="text-right tabular">{a.models?.length ?? 0}</TD>
              <TD className="text-right tabular">{a.tools?.length ?? 0}</TD>
              <TD className="text-right tabular">{a.agents?.length ?? 0}</TD>
              <TD className="text-right tabular">{a.hosts?.length ?? 0}</TD>
              <TD className="text-right tabular">{a.secrets?.length ?? 0}</TD>
              <TD className="text-right tabular">{a.credentials?.length ?? 0}</TD>
              <TD>
                <span className="flex flex-wrap gap-3 text-xs">
                  {(Object.keys(c) as (keyof typeof c)[])
                    .filter((k) => c[k] > 0)
                    .map((k) => (
                      <span key={k} className="inline-flex items-center gap-1">
                        <FindingLabel type={k} />
                        <span className="tabular">{c[k]}</span>
                      </span>
                    ))}
                  {!a.findings?.length && <span className="text-muted">none</span>}
                </span>
              </TD>
            </TR>
          );
        })}
      </TBody>
    </Table>
  );
}
