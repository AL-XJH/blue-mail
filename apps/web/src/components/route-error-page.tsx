import { StartupReady } from "@/components/route-startup"
import * as React from "react"
import { isRouteErrorResponse } from "react-router-dom"
import { Home, RefreshCcw, TriangleAlert, WifiOff, X } from "lucide-react"
import { NativeCheckbox } from "@/components/ui/native-checkbox"
import { Button } from "@/components/ui/button"
import { uiText } from "@/lib/language"
import { useOnline } from "@/lib/use-online"

// 重新部署后，浏览器里旧页面的 hash 分块可能已经不存在。此时硬刷新会重新
// 拉取入口文件并指向新分块，是唯一能真正恢复的操作。
function isChunkLoadError(error: unknown): boolean {
  if (!(error instanceof Error)) return false
  // 懒加载模块依赖的样式预加载失败时，Vite 也会拒绝导入。
  if (error.name === "ChunkLoadError" || error.message.startsWith("Unable to preload CSS for ")) {
    return true
  }
  return /Failed to fetch dynamically imported module|Importing a module script failed|error loading dynamically imported module|ChunkLoadError/i.test(
    error.message
  )
}

// Move focus before React removes the retry control.
function restoreReloadFocus(retry: HTMLLabelElement | null) {
  return () => {
    if (retry?.contains(document.activeElement))
      retry.previousElementSibling?.querySelector("button")?.focus()
  }
}

function ErrorPanel({ error }: { error: unknown }) {
  const online = useOnline()
  const chunkError = isChunkLoadError(error)
  const offline = chunkError && !online
  const title = offline
    ? "网络已断开，请联网后重新加载"
    : chunkError
      ? "页面资源加载失败，请重新加载"
      : isRouteErrorResponse(error) && error.status === 404
        ? "页面不存在"
        : "页面加载失败"
  // 只在当前错误页保留授权。先清掉选择，即使刷新被阻止也不会反复重试。
  const retry = React.useRef(false)
  function reload() {
    retry.current = false
    window.location.reload()
  }
  React.useEffect(() => {
    if (online && retry.current && chunkError) reload()
  }, [online, chunkError])
  return (
    <div
      className="grid min-h-dvh place-items-center bg-muted/20 px-4 py-8"
      data-blue-mail-i18n-ignore
    >
      <StartupReady />
      <div className="auth-card w-full min-w-0 max-w-sm rounded-xl border bg-card px-4 py-6 text-center text-card-foreground sm:p-8">
        <div
          aria-hidden="true"
          className={
            offline
              ? "mx-auto mb-4 grid size-12 place-items-center rounded-lg border border-warning-border bg-warning-soft text-warning-strong"
              : "mx-auto mb-4 grid size-12 place-items-center rounded-lg border border-destructive/25 bg-destructive/10 text-destructive"
          }
        >
          {offline ? <WifiOff className="size-6" /> : <TriangleAlert className="size-6" />}
        </div>
        <h1
          aria-live="polite"
          className="mb-6 text-balance text-lg font-semibold leading-snug tracking-tight sm:text-xl"
        >
          {uiText(title)}
        </h1>
        <div className="grid gap-2 min-[320px]:grid-cols-2 sm:gap-3">
          <Button type="button" className="px-2" onClick={reload}>
            <RefreshCcw aria-hidden="true" />
            {uiText("重新加载")}
          </Button>
          <Button
            variant="outline"
            type="button"
            className="px-2"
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
          <label
            ref={restoreReloadFocus}
            className="mt-3 flex min-h-11 cursor-pointer items-center justify-center gap-2 rounded-lg border bg-muted/40 px-2 text-sm hover:bg-accent"
          >
            <NativeCheckbox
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

type RootErrorBoundaryState = { error: unknown; hasError: boolean; resetKey?: string }

export class RootErrorBoundary extends React.Component<
  { children: React.ReactNode; fallback?: React.ReactNode; resetKey?: string },
  RootErrorBoundaryState
> {
  state: RootErrorBoundaryState = { error: null, hasError: false }

  // 只有失败后的导航才替换错误页，正常切换查询参数时保留编辑状态。
  static getDerivedStateFromProps(
    { resetKey }: { resetKey?: string },
    state: RootErrorBoundaryState
  ) {
    return resetKey === state.resetKey ? null : { resetKey, error: null, hasError: false }
  }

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
