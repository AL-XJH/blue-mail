import { uiText } from "@/lib/language"
import { RefreshCcw, TriangleAlert } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"

function renderSidebarSection(titleWidth: string, className = "space-y-1.5 px-3") {
  return (
    <div className={className}>
      <Skeleton className={`mb-2 h-3 ${titleWidth} bg-muted/60`} />
      <Skeleton className="h-7 w-full bg-muted/50" />
      <Skeleton className="h-7 w-full bg-muted/50" />
    </div>
  )
}

export function AuthLoading() {
  return (
    <div className="flex h-dvh overflow-hidden bg-background" role="status" aria-busy="true">
      <span className="sr-only">{uiText("加载中...")}</span>
      <div
        className="hidden w-[255px] shrink-0 flex-col border-r border-border/70 bg-sidebar md:flex"
        aria-hidden="true"
      >
        <div className="border-b border-border/70 px-3 py-3">
          <div className="flex items-center gap-2">
            <Skeleton className="h-8 w-8" />
            <div className="flex-1 space-y-1.5">
              <Skeleton className="h-3.5 w-20" />
              <Skeleton className="h-3 w-28 bg-muted/60" />
            </div>
          </div>
          <div className="mt-2 flex gap-2">
            <Skeleton className="h-9 flex-1" />
            <Skeleton className="h-9 w-9" />
          </div>
          <Skeleton className="mt-2 h-10 w-full" />
        </div>
        <div className="space-y-1.5 px-3 py-3">
          {Array.from({ length: 8 }).map((_, index) => (
            <Skeleton key={index} className="h-8 w-full bg-muted/70" />
          ))}
        </div>
        {renderSidebarSection("w-12")}
        {renderSidebarSection("w-10", "mt-4 space-y-1.5 px-3")}
        <div className="mt-auto border-t border-border/70 px-3 py-3">
          <Skeleton className="h-8 w-24 bg-muted/60" />
        </div>
      </div>
      <main className="flex min-w-0 flex-1 flex-col" aria-hidden="true">
        <div className="flex items-center gap-3 border-b border-border/70 px-4 py-3 md:px-6">
          <Skeleton className="h-8 w-8 md:hidden" />
          <Skeleton className="h-4 w-28" />
          <Skeleton className="ml-auto h-8 w-16 bg-muted/60" />
        </div>
        <div className="flex-1 p-4 md:p-6">
          <div className="mx-auto w-full max-w-3xl space-y-4">
            <Skeleton className="h-3.5 w-24 bg-muted/60" />
            {Array.from({ length: 10 }).map((_, index) => (
              <div key={index} className="flex items-center gap-3">
                <Skeleton className="h-8 w-8 shrink-0" />
                <div className="min-w-0 flex-1 space-y-1.5">
                  <Skeleton className="h-3.5 w-1/3" />
                  <Skeleton className="h-3 w-3/4 bg-muted/60" />
                </div>
                <Skeleton className="hidden h-3 w-12 shrink-0 bg-muted/60 sm:block" />
              </div>
            ))}
          </div>
        </div>
      </main>
    </div>
  )
}

export function AuthError({ message, onRetry }: { message: string; onRetry: () => void }) {
  return (
    <div className="flex min-h-dvh flex-col items-center justify-center bg-muted/30 px-4 py-10">
      <div
        className="auth-card w-full max-w-sm rounded-lg border border-border/80 bg-card p-6 text-center"
        role="alert"
      >
        <div
          className="mx-auto mb-4 flex size-12 items-center justify-center rounded-lg border border-destructive/25 bg-destructive/10 text-destructive dark:text-rose-300"
          aria-hidden="true"
        >
          <TriangleAlert className="h-6 w-6" />
        </div>
        <div className="text-lg font-semibold tracking-tight">{uiText("无法连接后端服务")}</div>
        <div className="mt-2 text-sm leading-relaxed text-muted-foreground [overflow-wrap:anywhere]">
          {uiText(message)}
        </div>
        <Button type="button" variant="outline" className="mt-6 h-11 w-full" onClick={onRetry}>
          <RefreshCcw className="h-4 w-4" />
          {uiText("重新加载")}
        </Button>
      </div>
    </div>
  )
}
