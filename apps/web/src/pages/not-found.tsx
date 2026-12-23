import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { Link } from "react-router-dom"
import { Button } from "@/components/ui/button"
import { Home, MailQuestion } from "lucide-react"

export function NotFoundPage() {
  useUiLanguage()

  return (
    <div className="grid min-h-dvh place-items-center bg-muted/20 px-4">
      <div className="w-full max-w-sm text-center">
        <div className="mb-6 flex justify-center">
          <div className="flex size-16 items-center justify-center rounded-xl border border-border/70 bg-muted/80">
            <MailQuestion className="h-7 w-7 text-brand/70" />
          </div>
        </div>
        <h1 className="mb-2 text-6xl font-semibold tracking-tight tabular-nums">404</h1>
        <p className="mb-8 text-lg text-muted-foreground">{uiText("页面不存在")}</p>
        <div className="flex flex-wrap justify-center gap-3">
          <Button asChild>
            <Link to="/">
              <Home className="h-4 w-4" />
              {uiText("返回首页")}
            </Link>
          </Button>
          <Button variant="outline" asChild>
            <Link to="/login">{uiText("去登录")}</Link>
          </Button>
        </div>
      </div>
    </div>
  )
}
