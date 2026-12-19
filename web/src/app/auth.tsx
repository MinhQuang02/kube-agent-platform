import { useQueryClient } from "@tanstack/react-query";
import { KeyRound, ShieldX } from "lucide-react";
import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { ApiError, errorMessage, onUnauthorized, request } from "@/api/client";
import { useConfig, useSession } from "@/api/queries";
import type { User } from "@/api/types";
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
    <main className="flex min-h-full items-center justify-center p-6">
      <div className="w-full max-w-lg rounded-lg border border-line bg-surface p-6">{children}</div>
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
      <div className="flex items-center gap-2">
        <KeyRound className="size-5 text-accent" aria-hidden />
        <h1 className="text-lg font-semibold">Sign in to Kube Agent Platform</h1>
      </div>
      <p className="mt-2 text-sm text-muted">
        Paste a bearer token that the cluster&apos;s API server accepts, such as an OIDC ID token or a service account
        token. The console acts with your permissions only and keeps the token in an encrypted, HTTP-only cookie.
      </p>
      <form onSubmit={submit} className="mt-4 flex flex-col gap-3">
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
        <Button type="submit" variant="primary" disabled={pending || !token.trim()}>
          {pending ? "Signing in…" : "Sign in"}
        </Button>
      </form>
      <p className="mt-4 text-xs text-muted">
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
        <h1 className="text-lg font-semibold">Not authenticated</h1>
      </div>
      <p className="mt-2 text-sm text-muted">
        The console expects an authenticating proxy to send your credential, and the request carried none the
        Kubernetes API server accepts. Sign in again through the proxy, or ask the administrator to check its
        configuration.
      </p>
    </Frame>
  );
}
