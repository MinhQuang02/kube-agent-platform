import { useSearchParams } from "react-router";
import { periods, type Period } from "./activity";

/** The period selected in the URL, 24 hours by default. */
export function usePeriod(): [Period, (period: Period) => void] {
  const [params, setParams] = useSearchParams();
  const value = params.get("period") ?? "";
  const period = value in periods ? (value as Period) : "24h";
  return [
    period,
    (p) =>
      setParams(
        (prev) => {
          if (p === "24h") prev.delete("period");
          else prev.set("period", p);
          return prev;
        },
        { replace: true },
      ),
  ];
}
