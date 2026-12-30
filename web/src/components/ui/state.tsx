import { AlertTriangle, Loader2 } from "lucide-react";
import type { ReactNode } from "react";
import { errorMessage } from "@/api/client";
import { Illustration, type Art } from "@/components/brand/Illustration";
import { cn } from "@/lib/utils";

export function Loading({ label = "Loading", className }: { label?: string; className?: string }) {
  return (
    <div role="status" className={cn("flex items-center gap-2 p-6 text-sm text-muted", className)}>
      <Loader2 className="size-4 animate-spin" aria-hidden />
      {label}…
    </div>
  );
}

/** Holds the place of content that is loading. */
function Skeleton() {
  return (
    <div role="status" className="flex flex-col gap-3 p-4">
      <span className="sr-only">Loading…</span>
      {["w-full", "w-11/12", "w-4/5", "w-11/12"].map((w, i) => (
        <span key={i} className={cn("h-5 animate-pulse rounded-md bg-raised", w)} aria-hidden />
      ))}
    </div>
  );
}

export function ErrorState({ error, className }: { error: unknown; className?: string }) {
  return (
    <div role="alert" className={cn("flex items-start gap-2 p-6 text-sm", className)}>
      <AlertTriangle className="mt-0.5 size-4 shrink-0 text-critical" aria-hidden />
      <span className="min-w-0 break-words">{errorMessage(error)}</span>
    </div>
  );
}

/** Says that there is nothing to show; with art, as the main content of a page. */
export function Empty({ children, art, hint, className }: { children: ReactNode; art?: Art; hint?: ReactNode; className?: string }) {
  if (!art) return <p className={cn("px-4 py-6 text-center text-sm text-muted", className)}>{children}</p>;
  return (
    <div className={cn("flex flex-col items-center px-6 py-12 text-center", className)}>
      <Illustration name={art} />
      <p className="mt-4 font-medium">{children}</p>
      {hint && <p className="mt-1 max-w-md text-muted">{hint}</p>}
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
  if (query.isPending) return <Skeleton />;
  if (query.error && query.data === undefined) return <ErrorState error={query.error} />;
  if (query.data === undefined) return null;
  const e = empty?.(query.data);
  return <>{e || children(query.data)}</>;
}
