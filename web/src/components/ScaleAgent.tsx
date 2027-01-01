import { Scaling } from "lucide-react";
import { useId, useState, type FormEvent } from "react";
import { errorMessage } from "@/api/client";
import { useScaleAgent } from "@/api/queries";
import type { Agent } from "@/api/types";
import { Button } from "./ui/button";
import { Dialog } from "./ui/dialog";
import { Input, Label } from "./ui/input";

/** Reports whether the platform manages the number of the agent's pods. */
export function scalable(agent: Agent): boolean {
  return (agent.spec.mode ?? "Service") === "Service" && !!agent.spec.workload.template && !agent.spec.suspend;
}

/** A button that changes the number of an agent's pods. */
export function ScaleAgent({ agent }: { agent: Agent }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button onClick={() => setOpen(true)}>
        <Scaling aria-hidden />
        Scale
      </Button>
      {open && <ScaleDialog agent={agent} onClose={() => setOpen(false)} />}
    </>
  );
}

function ScaleDialog({ agent, onClose }: { agent: Agent; onClose: () => void }) {
  const form = useId();
  const current = agent.spec.replicas ?? 1;
  const [value, setValue] = useState(String(current));
  const scale = useScaleAgent(agent.metadata.namespace ?? "", agent.metadata.name);
  const replicas = /^\d{1,4}$/.test(value.trim()) ? Number(value) : undefined;
  const perPod = agent.spec.concurrency?.maxRunsPerPod;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (replicas !== undefined) scale.mutate(replicas, { onSuccess: onClose });
  };

  return (
    <Dialog
      open
      onOpenChange={(o) => !o && !scale.isPending && onClose()}
      title="Scale this agent"
      description="Pods are added or removed. Requests in progress in a pod that is removed have its termination grace period to finish."
      footer={
        <>
          <Button onClick={onClose} disabled={scale.isPending}>
            Cancel
          </Button>
          <Button type="submit" form={form} variant="primary" disabled={replicas === undefined || replicas === current || scale.isPending}>
            {scale.isPending ? "Working…" : "Scale"}
          </Button>
        </>
      }
    >
      <form id={form} onSubmit={submit}>
        <Label>
          Pods
          <Input
            type="number"
            min={0}
            max={9999}
            step={1}
            value={value}
            onChange={(e) => setValue(e.target.value)}
            onFocus={(e) => e.target.select()}
            autoFocus
            className="w-28"
          />
        </Label>
        {replicas !== undefined && perPod !== undefined && (
          <p className="mt-2 text-sm text-muted">
            Up to {(replicas * perPod).toLocaleString("en-US")} {replicas * perPod === 1 ? "run" : "runs"} at a time
          </p>
        )}
        <p className="mt-2 text-sm text-muted">An autoscaler that targets the agent replaces this number.</p>
      </form>
      {scale.error && (
        <p role="alert" className="mt-3 text-sm text-critical-ink">
          {errorMessage(scale.error)}
        </p>
      )}
    </Dialog>
  );
}
