import { useSearchParams } from "react-router";

/**
 * Keeps the filters of a page in the URL, so that they survive navigating back and can be
 * shared. Filters with their default value are left out of the URL.
 */
export function useFilters<T extends Record<string, string>>(defaults: T): [T, (patch: Partial<T>) => void] {
  const [params, setParams] = useSearchParams();
  const filters = Object.fromEntries(Object.entries(defaults).map(([key, value]) => [key, params.get(key) ?? value])) as T;
  const change = (patch: Partial<T>) =>
    setParams(
      (prev) => {
        for (const [key, value] of Object.entries(patch)) {
          if (value === undefined || value === defaults[key]) prev.delete(key);
          else prev.set(key, value);
        }
        return prev;
      },
      { replace: true },
    );
  return [filters, change];
}
