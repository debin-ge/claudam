// shadcn/ui spinner (base-vega style, Base UI), copied from the registry on
// 2026-12-17 and reviewed as our own code (11 §4.2, §7).
import type * as React from "react"
import { cn } from "../../lib/utils"
import { Loader2Icon } from "lucide-react"


function Spinner({ className, ...props }: React.ComponentProps<"svg">) {
  return (
    <Loader2Icon data-slot="spinner" role="status" aria-label="正在加载" className={cn("size-4 animate-spin", className)} {...props} />
  )
}

export { Spinner }
