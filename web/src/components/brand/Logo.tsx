import { cn } from "@/lib/utils";

/** The logo mark. It is decorative: the product name stands next to it. */
export function LogoMark({ className }: { className?: string }) {
  return <img src="/favicon.svg" alt="" className={cn("size-7", className)} />;
}
