import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from "react";

const STORAGE_KEY = "kap-console.namespace";

interface NamespaceContextValue {
  /** The selected namespace, or undefined for all namespaces. */
  namespace: string | undefined;
  setNamespace: (namespace: string | undefined) => void;
}

const NamespaceContext = createContext<NamespaceContextValue | null>(null);

function stored(): string | undefined {
  try {
    return localStorage.getItem(STORAGE_KEY) || undefined;
  } catch {
    return undefined;
  }
}

export function NamespaceProvider({ children, initial }: { children: ReactNode; initial?: string }) {
  const [namespace, setState] = useState<string | undefined>(() => initial ?? stored());
  const setNamespace = useCallback((ns: string | undefined) => {
    setState(ns || undefined);
    try {
      if (ns) localStorage.setItem(STORAGE_KEY, ns);
      else localStorage.removeItem(STORAGE_KEY);
    } catch {
      // Storage may be unavailable; the selection then lasts for the page's lifetime.
    }
  }, []);
  const value = useMemo(() => ({ namespace, setNamespace }), [namespace, setNamespace]);
  return <NamespaceContext.Provider value={value}>{children}</NamespaceContext.Provider>;
}

export function useNamespace(): NamespaceContextValue {
  const ctx = useContext(NamespaceContext);
  if (!ctx) throw new Error("useNamespace must be used within a NamespaceProvider");
  return ctx;
}
