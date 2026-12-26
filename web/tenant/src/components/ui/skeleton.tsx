// shadcn/ui skeleton (base-vega style, Base UI), copied from the registry on
// 2026-12-17 and reviewed as our own code (11 §4.2, §7).
import { cn } from "../../lib/utils"

function Skeleton({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="skeleton"
      className={cn("animate-pulse rounded-md bg-muted", className)}
      {...props}
    />
  )
}

export { Skeleton }
