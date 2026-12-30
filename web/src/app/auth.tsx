import { useQueryClient } from "@tanstack/react-query";
import { ShieldX } from "lucide-react";
import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { ApiError, errorMessage, onUnauthorized, request } from "@/api/client";
import { useConfig, useSession } from "@/api/queries";
import type { User } from "@/api/types";
import { LogoMark } from "@/components/brand/Logo";
import { SignInArt } from "@/components/brand/SignInArt";
import { Button } from "@/components/ui/button";
import { Label, Textarea } from "@/components/ui/input";
import { ErrorState, Loading } from "@/components/ui/state";

/** Renders its children for a signed-in user, and the sign-in page otherwise. */
export function AuthGate({ children }: { children: ReactNode }) {
  const qc = useQueryClient();
  const config = useConfig();
  const session = useSession();

  useEffect(() => onUnauthorized(() => void qc.invalidateQueries({ queryKey: ["session"] })), [qc]);

  if (config.isPending || session.isPending) return <Loading label="Connecting" className="h-full justify-center" />;
  if (config.error) return <ErrorState error={config.error} className="h-full justify-center" />;
  if (session.error) {
    if (session.error instanceof ApiError && session.error.status === 401) {
      return config.data.auth === "token" ? <SignIn /> : <ProxyError />;
    }
    return <ErrorState error={session.error} className="h-full justify-center" />;
  }
  return <>{children}</>;
}

function Frame({ children }: { children: ReactNode }) {
  return (
    <main className="grid min-h-full lg:grid-cols-[minmax(0,1fr)_minmax(0,1.1fr)]">
      <div className="hidden flex-col justify-between gap-8 bg-[#142270] p-12 text-white lg:flex">
        <div className="flex items-center gap-3 text-lg font-semibold tracking-tight">
          <LogoMark className="size-9" />
          Kube Agent Platform
        </div>
        <SignInArt className="mx-auto w-full max-w-lg" />
        <p className="max-w-md text-xl leading-snug font-medium text-balance">
          Every model call, tool call and connection of your agents, authorized and on record.
        </p>
      </div>
      <div className="flex items-center justify-center bg-surface p-6 sm:p-12">
        <div className="w-full max-w-md">
          <LogoMark className="mb-6 size-12 lg:hidden" />
          {children}
        </div>
      </div>
    </main>
  );
}

export function SignIn() {
  const qc = useQueryClient();
  const [token, setToken] = useState("");
  const [error, setError] = useState<unknown>();
  const [pending, setPending] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setPending(true);
    setError(undefined);
    try {
      const user = await request<User>("/api/session", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ token }),
      });
      // The session query keeps its observers, so it is updated rather than removed.
      qc.setQueryData(["session"], user);
      qc.removeQueries({ predicate: (q) => q.queryKey[0] !== "config" && q.queryKey[0] !== "session" });
    } catch (err) {
      setError(err);
    } finally {
      setPending(false);
    }
  };

  return (
    <Frame>
      <h1 className="text-2xl font-semibold tracking-tight">Sign in to Kube Agent Platform</h1>
      <p className="mt-2 text-sm text-muted">
        Paste a bearer token that the cluster&apos;s API server accepts, such as an OIDC ID token or a service account
        token. The console acts with your permissions only and keeps the token in an encrypted, HTTP-only cookie.
      </p>
      <form onSubmit={submit} className="mt-6 flex flex-col gap-4">
        <Label>
          Token
          <Textarea
            value={token}
            onChange={(e) => setToken(e.target.value)}
            rows={5}
            required
            spellCheck={false}
            autoComplete="off"
            placeholder="eyJhbGciOi…"
          />
        </Label>
        {error !== undefined && (
          <p role="alert" className="text-sm text-critical-ink">
            {errorMessage(error)}
          </p>
        )}
        <Button type="submit" variant="primary" className="h-10" disabled={pending || !token.trim()}>
          {pending ? "Signing in…" : "Sign in"}
        </Button>
      </form>
      <p className="mt-6 text-xs text-muted">
        For a service account: <code className="font-mono">kubectl create token &lt;name&gt; -n &lt;namespace&gt;</code>
      </p>
    </Frame>
  );
}

function ProxyError() {
  return (
    <Frame>
      <div className="flex items-center gap-2">
        <ShieldX className="size-5 text-critical" aria-hidden />
        <h1 className="text-2xl font-semibold tracking-tight">Not authenticated</h1>
      </div>
      <p className="mt-2 text-sm text-muted">
        The console expects an authenticating proxy to send your credential, and the request carried none the
        Kubernetes API server accepts. Sign in again through the proxy, or ask the administrator to check its
        configuration.
      </p>
    </Frame>
  );
}
