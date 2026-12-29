import * as React from "react"
import { isRouteErrorResponse, useLocation, useRouteError } from "react-router-dom"
import { Home, RefreshCcw, TriangleAlert, WifiOff, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { uiText } from "@/lib/language"
import { useOnline } from "@/lib/use-online"
import { cn } from "@/lib/utils"

// 重新部署后，浏览器里旧页面的 hash 分块可能已经不存在。此时硬刷新会重新
// 拉取入口文件并指向新分块，是唯一能真正恢复的操作。
function isChunkLoadError(error: unknown): boolean {
  if (!(error instanceof Error)) return false
  // Vite 在执行懒加载模块前等待关联样式，样式请求失败也会拒绝整个 import。
  if (error.name === "ChunkLoadError" || /^Unable to preload CSS for /i.test(error.message))
    return true
  return /Failed to fetch dynamically imported module|Importing a module script failed|error loading dynamically imported module|ChunkLoadError/i.test(
    error.message
  )
}

function errorTitle(error: unknown, online: boolean): string {
  if (isChunkLoadError(error)) {
    return online ? "页面资源加载失败，请重新加载" : "网络已断开，请联网后重新加载"
  }
  if (isRouteErrorResponse(error) && error.status === 404) return "页面不存在"
  return "页面加载失败"
}

function ErrorPanel({ error }: { error: unknown }) {
  const online = useOnline()
  const offline = !online && isChunkLoadError(error)
  const reloadButton = React.useRef<HTMLButtonElement>(null)
  const retryFocused = React.useRef(false)
  React.useLayoutEffect(() => {
    // 网络恢复会卸载复选框。只接回因此落到页面上的焦点，不打断其他操作。
    if (online && retryFocused.current && document.activeElement === document.body)
      reloadButton.current?.focus()
    retryFocused.current = false
  }, [online])
  // 只在当前错误页保留授权。先清掉选择，即使刷新被阻止也不会反复重试。
  const retry = React.useRef(false)
  function reload() {
    retry.current = false
    window.location.reload()
  }
  React.useEffect(() => {
    if (online && retry.current && isChunkLoadError(error)) reload()
  }, [online, error])
  return (
    <div
      className="grid min-h-dvh place-items-center bg-muted/20 px-4 py-5 sm:py-8"
      data-blue-mail-i18n-ignore
    >
      <div className="auth-card w-full min-w-0 max-w-sm rounded-xl border bg-card px-4 py-6 text-center text-card-foreground sm:p-8">
        <div
          aria-hidden="true"
          className={cn(
            "mx-auto mb-5 grid size-12 place-items-center rounded-lg border shadow-[var(--control-shadow)]",
            offline
              ? "border-warning-border bg-warning-soft text-warning-strong"
              : "border-destructive/25 bg-destructive/10 text-destructive"
          )}
        >
          {offline ? <WifiOff className="size-6" /> : <TriangleAlert className="size-6" />}
        </div>
        <h1
          aria-live="polite"
          className="mb-5 text-balance text-lg font-semibold leading-relaxed sm:mb-6 sm:text-xl"
        >
          {uiText(errorTitle(error, online))}
        </h1>
        <div className="grid gap-2 min-[320px]:grid-cols-2 sm:gap-3">
          <Button ref={reloadButton} type="button" className="h-11 px-2" onClick={reload}>
            <RefreshCcw aria-hidden="true" />
            {uiText("重新加载")}
          </Button>
          <Button
            variant="outline"
            type="button"
            className="h-11 px-2"
            onClick={() => {
              retry.current = false
              window.location.assign("/")
            }}
          >
            <Home aria-hidden="true" />
            {uiText("返回首页")}
          </Button>
        </div>
        {offline && (
          <label className="mt-3 flex min-h-11 cursor-pointer items-center justify-center gap-2 rounded-lg border bg-muted/40 px-2 text-sm text-muted-foreground transition-colors hover:bg-accent hover:text-accent-foreground has-checked:border-brand has-checked:bg-brand-soft has-checked:text-brand-strong">
            <input
              type="checkbox"
              onFocus={() => {
                retryFocused.current = true
              }}
              onBlur={() => {
                retryFocused.current = false
              }}
              autoComplete="off"
              className="size-4 shrink-0 accent-brand focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring"
              onChange={(event) => {
                retry.current = event.currentTarget.checked
              }}
            />
            {uiText("联网后自动重试一次")}
          </label>
        )}
      </div>
    </div>
  )
}

export function RouteErrorPage() {
  const error = useRouteError()
  const location = useLocation()
  return <ErrorPanel key={location.key} error={error} />
}

type RootErrorBoundaryState = { error: unknown; hasError: boolean }

export class RootErrorBoundary extends React.Component<
  { children: React.ReactNode; fallback?: React.ReactNode },
  RootErrorBoundaryState
> {
  state: RootErrorBoundaryState = { error: null, hasError: false }

  static getDerivedStateFromError(error: unknown): RootErrorBoundaryState {
    return { error, hasError: true }
  }

  render() {
    if (this.state.hasError) return this.props.fallback ?? <ErrorPanel error={this.state.error} />
    return this.props.children
  }
}

function GlobalEffectsNotice() {
  const [collapsed, setCollapsed] = React.useState(false)

  const messageId = React.useId()
  return (
    <div
      className={
        collapsed
          ? "fixed bottom-[max(0.75rem,env(safe-area-inset-bottom))] left-3 z-[100]"
          : "fixed inset-x-3 bottom-[max(0.75rem,env(safe-area-inset-bottom))] z-[100] mx-auto grid max-w-md grid-cols-[minmax(0,1fr)_auto_auto] items-center gap-x-2 gap-y-1.5 rounded-lg border border-warning-border bg-card p-3 text-sm leading-relaxed text-card-foreground shadow-[var(--overlay-shadow)]"
      }
    >
      <div hidden={collapsed} id={messageId} className="col-span-2 min-w-0 min-[420px]:col-span-1">
        <div role="alert" className="flex items-center gap-2">
          <span
            aria-hidden="true"
            className="grid size-8 shrink-0 place-items-center rounded-md bg-warning-soft text-warning-strong"
          >
            <TriangleAlert className="size-4" />
          </span>
          <span className="text-pretty">
            {uiText("通知等功能暂不可用，请保存当前内容后重新加载")}
          </span>
        </div>
      </div>
      {!collapsed && (
        <Button
          type="button"
          size="sm"
          variant="outline"
          className="col-start-1 row-start-2 ml-10 justify-self-start min-[420px]:col-start-auto min-[420px]:row-start-auto min-[420px]:ml-0"
          onClick={() => window.location.reload()}
        >
          {uiText("重新加载")}
        </Button>
      )}
      <Button
        type="button"
        size="icon"
        variant={collapsed ? "outline" : "ghost"}
        className="col-start-3 row-start-1 shrink-0 self-start text-warning-strong min-[420px]:self-center"
        aria-controls={messageId}
        aria-expanded={!collapsed}
        aria-label={uiText(collapsed ? "查看功能加载失败提示" : "收起功能加载失败提示")}
        onClick={() => setCollapsed(!collapsed)}
      >
        {collapsed ? <TriangleAlert aria-hidden="true" /> : <X aria-hidden="true" />}
      </Button>
    </div>
  )
}

// 通知等辅助组件的分块加载失败时保留已打开的页面，尤其不能卸载正在编辑的表单。
export function GlobalEffectsBoundary({ children }: React.PropsWithChildren) {
  return <RootErrorBoundary fallback={<GlobalEffectsNotice />}>{children}</RootErrorBoundary>
}
