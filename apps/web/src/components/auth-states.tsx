import { StartupReady } from "@/components/route-startup"
import { uiText } from "@/lib/language"
import { RefreshCcw, TriangleAlert } from "lucide-react"
import { Button } from "@/components/ui/button"
export function AuthError({ message, onRetry }: { message: string; onRetry: () => void }) {
  return (
    <div className="flex min-h-dvh flex-col items-center justify-center bg-muted/30 px-4 py-10">
      <StartupReady />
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
