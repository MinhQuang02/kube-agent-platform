import { Loader2 } from "lucide-react";
import { errorMessage } from "@/api/client";
import { Button } from "@/components/ui/button";
import { count } from "@/lib/format";

/** The end of a list that is read in pages: how much of it is shown, and a button for more. */
export function LoadMore({
  list,
  noun,
}: {
  list: {
    data: { items: unknown[] } | undefined;
    hasNextPage: boolean;
    isFetchingNextPage: boolean;
    isFetchNextPageError: boolean;
    error: unknown;
    fetchNextPage: () => unknown;
  };
  /** What the list contains, in the plural. */
  noun: string;
}) {
  if (!list.hasNextPage || !list.data) return null;
  return (
    <div className="flex flex-wrap items-center justify-center gap-x-4 gap-y-2 border-t border-line px-4 py-3 text-xs text-muted">
      <span role={list.isFetchNextPageError ? "alert" : undefined}>
        {list.isFetchNextPageError ? errorMessage(list.error) : `The ${count(list.data.items.length)} most recent ${noun} are shown.`}
      </span>
      <Button size="sm" onClick={() => void list.fetchNextPage()} disabled={list.isFetchingNextPage}>
        {list.isFetchingNextPage && <Loader2 className="animate-spin" aria-hidden />}
        Load more
      </Button>
    </div>
  );
}
