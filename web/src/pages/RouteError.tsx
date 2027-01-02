import { useRouteError } from "react-router";
import { PageHeader } from "@/components/PageHeader";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Empty } from "@/components/ui/state";

/** Replaces a page that failed to render, with the navigation still in place. */
export function RouteError() {
  const error = useRouteError();
  return (
    <>
      <PageHeader title="This page failed" />
      <Card>
        <div role="alert">
          <Empty art="lost" hint={error instanceof Error ? error.message : String(error)}>
            The console ran into an unexpected error.
          </Empty>
        </div>
        <div className="flex justify-center pb-10">
          <Button onClick={() => window.location.reload()}>Reload</Button>
        </div>
      </Card>
    </>
  );
}
