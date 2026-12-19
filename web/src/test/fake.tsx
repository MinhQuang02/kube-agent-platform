import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { RouterProvider, createMemoryRouter } from "react-router";
import { vi } from "vitest";
import { AuthGate } from "@/app/auth";
import { NamespaceProvider } from "@/app/namespace";
import { routes } from "@/app/routes";

export interface Call {
  method: string;
  path: string;
  query: URLSearchParams;
  headers: Headers;
  body: unknown;
}

type Handler = (call: Call) => unknown;
/** A JSON reply body or a status reply; a function computes one per request. */
type Route = Handler | object;

/** A status reply, as opposed to a JSON body. */
export function status(code: number, body?: unknown) {
  return { __status: code, body };
}

/**
 * Replaces fetch with a fake console backend. Routes are keyed by
 * "METHOD /path" without the query string; unmatched requests get a 404.
 */
export function fakeBackend(routes: Record<string, Route>) {
  const calls: Call[] = [];
  const all: Record<string, Route> = {
    "GET /api/config": { auth: "token", version: "v0.0.0-test" },
    "GET /api/session": { username: "alice", groups: ["team-a"] },
    "GET /api/k8s/api/v1/namespaces": { metadata: {}, items: [{ metadata: { name: "team-a" } }] },
    "POST /api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews": { status: { allowed: true } },
    ...routes,
  };
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://console.test");
    const method = (init?.method ?? "GET").toUpperCase();
    const call: Call = {
      method,
      path: url.pathname,
      query: url.searchParams,
      headers: new Headers(init?.headers),
      body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
    };
    calls.push(call);
    const route = all[`${method} ${url.pathname}`];
    let reply: unknown = typeof route === "function" ? (route as Handler)(call) : route;
    let code = 200;
    if (reply && typeof reply === "object" && "__status" in reply) {
      code = (reply as { __status: number }).__status;
      reply = (reply as { body?: unknown }).body;
    } else if (route === undefined) {
      code = 404;
      reply = { kind: "Status", message: `${url.pathname} not found`, reason: "NotFound" };
    }
    return new Response(reply === undefined ? null : JSON.stringify(reply), {
      status: code,
      headers: { "Content-Type": "application/json" },
    });
  });
  vi.stubGlobal("fetch", fetchMock);
  return { calls };
}

/** Renders the console at a path, signed in unless the backend says otherwise. */
export function renderApp(path: string, namespace?: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createMemoryRouter(routes, { initialEntries: [path] });
  return render(
    <QueryClientProvider client={client}>
      <NamespaceProvider initial={namespace}>
        <AuthGate>
          <RouterProvider router={router} />
        </AuthGate>
      </NamespaceProvider>
    </QueryClientProvider>,
  );
}
