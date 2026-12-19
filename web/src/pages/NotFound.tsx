import { Link } from "react-router";
import { PageHeader } from "@/components/PageHeader";

export function NotFound() {
  return (
    <>
      <PageHeader title="Page not found" description="The page does not exist." />
      <Link to="/" className="text-sm text-link hover:underline">
        Go to the fleet
      </Link>
    </>
  );
}
