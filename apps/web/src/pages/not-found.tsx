import { StartupReady } from "@/components/route-startup"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { Link } from "react-router-dom"
import { Button } from "@/components/ui/button"
import { Home, LogIn, MailQuestion } from "lucide-react"

export function NotFoundPage() {
  useUiLanguage()

  return (
    <div className="grid min-h-dvh place-items-center bg-muted/25 px-4 py-8">
      <StartupReady />
      <div className="auth-card w-full min-w-0 max-w-sm rounded-lg border border-border/90 bg-card px-5 py-8 text-center sm:p-8">
        <div className="mb-5 flex justify-center">
          <div className="flex size-14 items-center justify-center rounded-lg border border-brand/20 bg-brand-soft">
            <MailQuestion aria-hidden="true" className="h-7 w-7 text-brand-strong" />
          </div>
        </div>
        <h1 className="mb-2 text-6xl font-semibold tracking-tight text-brand-strong tabular-nums">
          404
        </h1>
        <p className="mb-6 text-lg font-semibold tracking-tight">{uiText("页面不存在")}</p>
        <div className="grid gap-3 border-t border-border/70 pt-5 min-[360px]:grid-cols-2">
          <Button className="h-11" asChild>
            <Link to="/">
              <Home className="h-4 w-4" />
              {uiText("返回首页")}
            </Link>
          </Button>
          <Button className="h-11" variant="outline" asChild>
            <Link to="/login">
              <LogIn aria-hidden="true" />
              {uiText("去登录")}
            </Link>
          </Button>
        </div>
      </div>
    </div>
  )
}
