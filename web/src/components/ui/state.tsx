import { AlertTriangle, Inbox, Loader2 } from "lucide-react";
import type { ReactNode } from "react";
import { errorMessage } from "@/api/client";
import { cn } from "@/lib/utils";

export function Loading({ label = "Loading", className }: { label?: string; className?: string }) {
  return (
    <div role="status" className={cn("flex items-center gap-2 p-6 text-sm text-muted", className)}>
      <Loader2 className="size-4 animate-spin" aria-hidden />
      {label}…
    </div>
  );
}

export function ErrorState({ error, className }: { error: unknown; className?: string }) {
  return (
    <div role="alert" className={cn("flex items-start gap-2 p-6 text-sm", className)}>
      <AlertTriangle className="mt-0.5 size-4 shrink-0 text-critical" aria-hidden />
      <span>{errorMessage(error)}</span>
    </div>
  );
}

export function Empty({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <div className={cn("flex items-center gap-2 p-6 text-sm text-muted", className)}>
      <Inbox className="size-4 shrink-0" aria-hidden />
      {children}
    </div>
  );
}

/** Renders a query's loading and error states, or its content. */
export function QueryState<T>({
  query,
  children,
  empty,
}: {
  query: { data: T | undefined; error: unknown; isPending: boolean };
  children: (data: T) => ReactNode;
  empty?: (data: T) => ReactNode | false;
}) {
  if (query.isPending) return <Loading />;
  if (query.error && query.data === undefined) return <ErrorState error={query.error} />;
  if (query.data === undefined) return null;
  const e = empty?.(query.data);
  return <>{e || children(query.data)}</>;
}
