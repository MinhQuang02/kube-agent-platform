// The console backend forwards requests under /api/k8s to the Kubernetes API
// server with the signed-in user's credential.

import type { List } from "./types";

export const KAP = "/apis/kap.dev/v1beta1";
export const RECORDS = "/apis/records.kap.dev/v1beta1";

/** An error response of the console or the Kubernetes API. */
export class ApiError extends Error {
  readonly status: number;
  readonly reason: string | undefined;

  constructor(status: number, message: string, reason?: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.reason = reason;
  }
}

type Listener = () => void;
const unauthorizedListeners = new Set<Listener>();

/** Registers a function called when a request is rejected as unauthenticated. */
export function onUnauthorized(listener: Listener): () => void {
  unauthorizedListeners.add(listener);
  return () => unauthorizedListeners.delete(listener);
}

export async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  headers.set("X-KAP-Console", "1");
  if (!headers.has("Accept")) headers.set("Accept", "application/json");
  const resp = await fetch(path, { ...init, headers, credentials: "same-origin" });
  if (resp.status === 204) return undefined as T;
  const text = await resp.text();
  let body: unknown;
  try {
    body = text ? JSON.parse(text) : undefined;
  } catch {
    body = undefined;
  }
  if (!resp.ok) {
    const status = body as { message?: string; reason?: string } | undefined;
    if (resp.status === 401 && !path.startsWith("/api/session")) {
      unauthorizedListeners.forEach((l) => l());
    }
    throw new ApiError(resp.status, status?.message || resp.statusText || `HTTP ${resp.status}`, status?.reason);
  }
  return body as T;
}

/** Reads from the Kubernetes API. */
export function kubeGet<T>(path: string, query?: Record<string, string | number | undefined>): Promise<T> {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(query ?? {})) {
    if (value !== undefined && value !== "") params.set(key, String(value));
  }
  const qs = params.toString();
  return request<T>(`/api/k8s${path}${qs ? `?${qs}` : ""}`);
}

/** Reads all pages of a list, for resources that the server lists in pages by itself. */
export async function kubeList<T>(path: string, query?: Record<string, string | number | undefined>): Promise<List<T>> {
  const items: T[] = [];
  let page: List<T>;
  let next: string | undefined;
  do {
    page = await kubeGet<List<T>>(path, { ...query, continue: next });
    items.push(...page.items);
    next = page.metadata.continue || undefined;
  } while (next);
  return { ...page, items };
}

/** Applies a JSON merge patch to a Kubernetes resource. */
export function kubeMergePatch<T>(path: string, patch: unknown): Promise<T> {
  return request<T>(`/api/k8s${path}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/merge-patch+json" },
    body: JSON.stringify(patch),
  });
}

/** Replaces a Kubernetes resource or subresource. */
export function kubePut<T>(path: string, body: unknown): Promise<T> {
  return request<T>(`/api/k8s${path}`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

/** Creates a Kubernetes resource, such as a SelfSubjectAccessReview. */
export function kubePost<T>(path: string, body: unknown): Promise<T> {
  return request<T>(`/api/k8s${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

/** Returns the path of a resource in a namespace, or across namespaces. */
export function scoped(base: string, namespace: string | undefined, resource: string): string {
  return namespace ? `${base}/namespaces/${encodeURIComponent(namespace)}/${resource}` : `${base}/${resource}`;
}

export function errorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    return error.status === 403 ? `Forbidden: ${error.message}` : error.message;
  }
  return error instanceof Error ? error.message : String(error);
}
