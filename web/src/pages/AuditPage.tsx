import { CheckCircle2, Download, FileCheck2, XCircle } from "lucide-react";
import { useState } from "react";
import { useSearchParams } from "react-router";
import { RECORDS, errorMessage, kubeGet } from "@/api/client";
import { useAgentSummaries, useAuditVerify, useCan } from "@/api/queries";
import type { AuditReport } from "@/api/types";
import { useNamespace } from "@/app/namespace";
import { PageHeader } from "@/components/PageHeader";
import { StatTile } from "@/components/StatTile";
import { Toolbar } from "@/components/Toolbar";
import { Button } from "@/components/ui/button";
import { Card, CardHeader } from "@/components/ui/card";
import { Select } from "@/components/ui/input";
import { Empty, ErrorState, Loading } from "@/components/ui/state";
import { count, dateTime } from "@/lib/format";

/** A page of an agent's audit chain, as the records API serves it. */
interface AuditChain {
  records?: unknown[];
  checkpoints?: unknown[];
  retainedSince?: string;
  next?: number;
}

/** Exports larger than this are refused in the browser; use kubectl kap audit export. */
export const MAX_EXPORT_RECORDS = 200_000;

/** Reads an agent's whole audit chain, page by page. */
export async function exportAuditChain(
  namespace: string,
  agent: string,
  onProgress?: (records: number) => void,
): Promise<Required<Pick<AuditChain, "records" | "checkpoints">> & { retainedSince?: string }> {
  const path = `${RECORDS}/namespaces/${encodeURIComponent(namespace)}/agents/${encodeURIComponent(agent)}/audit`;
  const out = { records: [] as unknown[], checkpoints: [] as unknown[], retainedSince: undefined as string | undefined };
  let from: number | undefined;
  for (;;) {
    const page = await kubeGet<AuditChain>(path, { from, limit: 1000 });
    out.records.push(...(page.records ?? []));
    if (page.checkpoints?.length) out.checkpoints.push(...page.checkpoints);
    out.retainedSince ??= page.retainedSince;
    onProgress?.(out.records.length);
    if (page.next === undefined) return out;
    if (out.records.length >= MAX_EXPORT_RECORDS) {
      throw new Error(`The chain has more than ${count(MAX_EXPORT_RECORDS)} records; export it with kubectl kap audit export.`);
    }
    from = page.next;
  }
}

export function AuditPage() {
  const { namespace } = useNamespace();
  const [params, setParams] = useSearchParams();
  const agents = useAgentSummaries(namespace);
  const selected = params.get("agent") ?? "";
  const [selNamespace, selName] = selected.includes("/") ? selected.split("/", 2) : ["", ""];

  return (
    <>
      <PageHeader
        title="Audit"
        description="Verify that an agent's recorded steps are complete and unmodified: the hash chain links every step to the previous one, and signed checkpoints attest the chain's head."
      />
      <Card>
        <Toolbar>
          <Select
            value={selected}
            onChange={(e) => setParams(e.target.value ? { agent: e.target.value } : {}, { replace: true })}
            aria-label="Agent"
            className="min-w-72"
            disabled={!agents.data}
          >
            <option value="">{agents.isPending ? "Loading agents…" : "Select an agent"}</option>
            {agents.data?.items.map((a) => {
              const key = `${a.metadata.namespace}/${a.metadata.name}`;
              return (
                <option key={key} value={key}>
                  {namespace ? a.metadata.name : key}
                </option>
              );
            })}
          </Select>
          {agents.error !== null && <span className="text-sm text-critical-ink">{errorMessage(agents.error)}</span>}
        </Toolbar>
        {selNamespace && selName ? (
          <AuditAgent key={selected} namespace={selNamespace} agent={selName} />
        ) : (
          <Empty art="records">Select an agent to verify or export its audit chain.</Empty>
        )}
      </Card>
    </>
  );
}

function AuditAgent({ namespace, agent }: { namespace: string; agent: string }) {
  const can = useCan({ verb: "get", group: "records.kap.dev", resource: "agents", subresource: "audit", namespace, name: agent });
  const verify = useAuditVerify();
  const [exporting, setExporting] = useState<number>();
  const [exportError, setExportError] = useState<unknown>();

  if (can.isPending) return <Loading />;
  if (can.data === false) {
    return (
      <p className="p-6 text-sm text-muted">
        You may not read the audit chain of {namespace}/{agent}. Reading it requires <code>get</code> on{" "}
        <code>agents/audit</code> in the records.kap.dev API group.
      </p>
    );
  }

  const download = async () => {
    setExportError(undefined);
    setExporting(0);
    try {
      const chain = await exportAuditChain(namespace, agent, setExporting);
      const body = JSON.stringify(
        { apiVersion: "records.kap.dev/v1alpha1", kind: "AuditChain", metadata: { name: agent, namespace }, ...chain },
        null,
        2,
      );
      const url = URL.createObjectURL(new Blob([body], { type: "application/json" }));
      const a = document.createElement("a");
      a.href = url;
      a.download = `audit-${namespace}-${agent}.json`;
      a.click();
      URL.revokeObjectURL(url);
    } catch (e) {
      setExportError(e);
    } finally {
      setExporting(undefined);
    }
  };

  return (
    <div className="flex flex-col gap-4 p-4">
      <div className="flex flex-wrap items-center gap-2">
        <Button variant="primary" onClick={() => verify.mutate({ namespace, agent })} disabled={verify.isPending}>
          <FileCheck2 aria-hidden />
          {verify.isPending ? "Verifying…" : "Verify chain"}
        </Button>
        <Button onClick={download} disabled={exporting !== undefined}>
          <Download aria-hidden />
          {exporting !== undefined ? `Exporting… ${count(exporting)} records` : "Export chain"}
        </Button>
      </div>
      {exportError !== undefined && <ErrorState error={exportError} className="p-0" />}
      {verify.error && <ErrorState error={verify.error} className="p-0" />}
      {verify.data && <Report report={verify.data} />}
    </div>
  );
}

function Report({ report }: { report: AuditReport }) {
  const ok = !report.problems?.length;
  if (ok && report.records === 0) {
    return (
      <Empty art="records" hint="Its audit chain starts with its first recorded step.">
        {report.agent} has no audit records to verify
      </Empty>
    );
  }
  const unattested = report.lastSeq - report.attestedSeq;
  return (
    <Card>
      <CardHeader
        title={
          <span className="inline-flex items-center gap-2">
            {ok ? (
              <CheckCircle2 className="size-4 text-good" aria-hidden />
            ) : (
              <XCircle className="size-4 text-critical" aria-hidden />
            )}
            {ok ? "Chain verified" : "Verification failed"}
          </span>
        }
        description={
          ok
            ? `Every record links to the previous one and the signed checkpoints match the chain${
                unattested > 0 ? `; the last ${unattested === 1 ? "record is" : `${count(unattested)} records are`} not yet covered by a checkpoint` : ""
              }.`
            : "The chain does not match its records or its signed checkpoints."
        }
      />
      <div className="grid grid-cols-2 gap-3 p-4 lg:grid-cols-4">
        <StatTile label="Records" value={count(report.records)} detail={`sequence ${report.firstSeq} to ${report.lastSeq}`} />
        <StatTile label="Checkpoints" value={count(report.checkpoints)} detail={report.lastCheckpoint && `last ${dateTime(report.lastCheckpoint)}`} />
        <StatTile label="Attested up to" value={count(report.attestedSeq)} />
        <StatTile label="Records without data" value={count(report.prunedData)} detail="steps removed by the retention policy" />
      </div>
      {!ok && (
        <ul className="flex flex-col gap-1 border-t border-line p-4 text-sm">
          {report.problems?.map((p) => (
            <li key={p} className="flex items-start gap-2">
              <XCircle className="mt-0.5 size-3.5 shrink-0 text-critical" aria-hidden />
              <span className="font-mono text-xs break-all">{p}</span>
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}
