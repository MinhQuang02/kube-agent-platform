import { Link } from "react-router";
import { Illustration } from "@/components/brand/Illustration";
import { Button } from "@/components/ui/button";

export function NotFound() {
  return (
    <div className="flex flex-col items-center py-20 text-center">
      <Illustration name="lost" className="h-36 w-48" />
      <h1 className="mt-6 text-2xl font-semibold tracking-tight">Page not found</h1>
      <p className="mt-1 text-muted">The page does not exist.</p>
      <Button asChild variant="primary" className="mt-6">
        <Link to="/">Go to the fleet</Link>
      </Button>
    </div>
  );
}
