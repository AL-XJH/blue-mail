import * as React from "react"
import { isRouteErrorResponse, useRouteError } from "react-router-dom"
import { Home, RefreshCcw, TriangleAlert } from "lucide-react"
import { Button } from "@/components/ui/button"
import { uiText } from "@/lib/language"

// 重新部署后，浏览器里旧页面的 hash 分块可能已经不存在。此时硬刷新会重新
// 拉取入口文件并指向新分块，是唯一能真正恢复的操作。
function isChunkLoadError(error: unknown): boolean {
  if (!(error instanceof Error)) return false
  return /Failed to fetch dynamically imported module|Importing a module script failed|error loading dynamically imported module|ChunkLoadError/i.test(
    error.message
  )
}

function errorTitle(error: unknown): string {
  if (isChunkLoadError(error)) return "应用已更新，请重新加载"
  if (isRouteErrorResponse(error) && error.status === 404) return "页面不存在"
  return "页面加载失败"
}

function ErrorPanel({ error }: { error: unknown }) {
  return (
    <div
      className="grid min-h-screen place-items-center bg-muted/20 px-4"
      data-blue-mail-i18n-ignore
    >
      <div className="w-full max-w-sm text-center">
        <div className="mb-6 flex justify-center">
          <div className="flex size-16 items-center justify-center rounded-xl border border-border/70 bg-muted/80">
            <TriangleAlert className="h-7 w-7 text-destructive/80" />
          </div>
        </div>
        <h1 className="mb-8 text-2xl font-semibold tracking-tight">{uiText(errorTitle(error))}</h1>
        <div className="flex justify-center gap-3">
          <Button type="button" onClick={() => window.location.reload()}>
            <RefreshCcw className="h-4 w-4" />
            {uiText("重新加载")}
          </Button>
          <Button variant="outline" type="button" onClick={() => window.location.assign("/")}>
            <Home className="h-4 w-4" />
            {uiText("返回首页")}
          </Button>
        </div>
      </div>
    </div>
  )
}

export function RouteErrorPage() {
  const error = useRouteError()
  return <ErrorPanel error={error} />
}

type RootErrorBoundaryState = { error: unknown; hasError: boolean }

export class RootErrorBoundary extends React.Component<
  { children: React.ReactNode },
  RootErrorBoundaryState
> {
  state: RootErrorBoundaryState = { error: null, hasError: false }

  static getDerivedStateFromError(error: unknown): RootErrorBoundaryState {
    return { error, hasError: true }
  }

  render() {
    if (this.state.hasError) return <ErrorPanel error={this.state.error} />
    return this.props.children
  }
}
