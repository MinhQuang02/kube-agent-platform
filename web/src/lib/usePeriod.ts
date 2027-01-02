import { periods, type Period } from "./activity";
import { useFilters } from "./useFilters";

/** The period selected in the URL, 24 hours by default. */
export function usePeriod(): [Period, (period: Period) => void] {
  const [{ period }, change] = useFilters({ period: "24h" });
  return [period in periods ? (period as Period) : "24h", (p) => change({ period: p })];
}
