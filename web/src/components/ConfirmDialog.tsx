import { useState, type ReactNode } from "react";
import { errorMessage } from "@/api/client";
import { Button } from "./ui/button";
import { Dialog } from "./ui/dialog";
import { Input, Label } from "./ui/input";

/** Asks for confirmation of an action, optionally with a reason. */
export function ConfirmDialog({
  open,
  onOpenChange,
  title,
  description,
  confirmLabel,
  danger,
  reason,
  defaultReason = "",
  onConfirm,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description: ReactNode;
  confirmLabel: string;
  danger?: boolean;
  reason?: string;
  defaultReason?: string;
  onConfirm: (reason: string) => Promise<unknown>;
}) {
  const [value, setValue] = useState(defaultReason);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<unknown>();

  const confirm = async () => {
    setPending(true);
    setError(undefined);
    try {
      await onConfirm(value.trim());
      onOpenChange(false);
    } catch (e) {
      setError(e);
    } finally {
      setPending(false);
    }
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        if (!pending) {
          setError(undefined);
          onOpenChange(o);
        }
      }}
      title={title}
      description={description}
      footer={
        <>
          <Button onClick={() => onOpenChange(false)} disabled={pending}>
            Cancel
          </Button>
          <Button variant={danger ? "danger" : "primary"} onClick={confirm} disabled={pending}>
            {pending ? "Working…" : confirmLabel}
          </Button>
        </>
      }
    >
      {reason !== undefined && (
        <Label>
          {reason}
          <Input value={value} onChange={(e) => setValue(e.target.value)} autoFocus maxLength={256} />
        </Label>
      )}
      {error !== undefined && (
        <p role="alert" className="mt-3 text-sm text-critical-ink">
          {errorMessage(error)}
        </p>
      )}
    </Dialog>
  );
}
