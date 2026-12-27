import { Skeleton } from "@/components/ui/skeleton"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import * as React from "react"

export function InfoLine({ label, value }: { label: string; value: React.ReactNode }) {
  useUiLanguage()

  return (
    <div className="flex items-center justify-between gap-3 rounded-lg bg-muted/30 px-3 py-2">
      <span className="text-muted-foreground">{uiText(label)}</span>
      <span
        className="min-w-0 truncate font-medium tabular-nums text-foreground"
        title={typeof value === "string" ? uiText(value) : undefined}
      >
        {typeof value === "string" ? uiText(value) : value}
      </span>
    </div>
  )
}

export function Empty({ text }: { text: string }) {
  useUiLanguage()

  return (
    <div className="rounded-lg border border-dashed border-border/80 bg-muted/20 p-8 text-center text-sm text-muted-foreground">
      {uiText(text)}
    </div>
  )
}

export { PaginationBar } from "@/components/ui/pagination-bar"

export function ListSkeleton() {
  return (
    <div className="space-y-3">
      {Array.from({ length: 3 }).map((_, idx) => (
        <Skeleton key={idx} className="h-14 w-full" />
      ))}
    </div>
  )
}
