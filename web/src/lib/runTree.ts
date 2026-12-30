import type { Run, RunRef } from "@/api/types";

export interface RunTreeRow {
  ref: RunRef;
  depth: number;
  /** Absent for a run that the user cannot read or that is no longer recorded. */
  run?: Run;
}

export function refOf(run: Run): RunRef {
  return { namespace: run.metadata.namespace ?? "", agent: run.agent, run: run.metadata.name };
}

export function refKey(r: RunRef): string {
  return `${r.namespace}/${r.agent}/${r.run}`;
}

/** The run at the start of the chain of calls that a run belongs to. */
export function rootOf(run: Run): RunRef {
  return run.origin?.root ?? refOf(run);
}

/**
 * Orders the runs of a tree depth first, siblings by start time. A parent that
 * is not among the runs is listed under the root, because its place is unknown.
 */
export function runTreeRows(root: RunRef, runs: Run[]): RunTreeRow[] {
  const known = new Map(runs.map((r) => [refKey(refOf(r)), r]));
  const children = new Map<string, Map<string, RunRef>>();
  const add = (parent: RunRef, child: RunRef) => {
    const key = refKey(parent);
    const of = children.get(key) ?? new Map<string, RunRef>();
    children.set(key, of.set(refKey(child), child));
  };
  const rootKey = refKey(root);
  for (const r of [...known.values()].sort((a, b) => Date.parse(a.startedAt) - Date.parse(b.startedAt))) {
    const ref = refOf(r);
    if (!r.origin || refKey(ref) === rootKey) continue;
    const parent = r.origin.parent;
    add(parent, ref);
    if (!known.has(refKey(parent)) && refKey(parent) !== rootKey) add(root, parent);
  }

  const rows: RunTreeRow[] = [];
  const seen = new Set<string>();
  const walk = (ref: RunRef, depth: number) => {
    const key = refKey(ref);
    if (seen.has(key)) return;
    seen.add(key);
    rows.push({ ref, depth, run: known.get(key) });
    for (const child of children.get(key)?.values() ?? []) walk(child, depth + 1);
  };
  walk(root, 0);
  return rows;
}
