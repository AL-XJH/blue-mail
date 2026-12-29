import * as React from "react"
import type { createBrowserRouter } from "react-router-dom"
import { useQuery } from "@tanstack/react-query"
import { api } from "@/lib/api"
import { DEFAULT_SITE_TITLE } from "@/lib/constants"
import { uiText } from "@/lib/language"
import { useOnline } from "@/lib/use-online"

// 只取路由表里的固定名称，不把地址、搜索词或邮件内容写进标签和浏览历史。
const pageNames = new Map([
  ["/login", "登录"],
  ["/register", "注册"],
  ["admin", "管理后台"],
  ["profile", "个人设置"],
  ["*", "页面不存在"],
])
const noSubscription = () => () => {}

export function SiteTitleSync({ router }: { router?: ReturnType<typeof createBrowserRouter> }) {
  const page = React.useSyncExternalStore(router?.subscribe ?? noSubscription, () =>
    pageNames.get(router?.state.matches.at(-1)?.route.path ?? "")
  )
  const online = useOnline()
  const { data: title } = useQuery({
    queryKey: ["public-settings"],
    queryFn: api.publicSettings,
    // 与邮件列表共用五分钟内的公开设置。登录、注册等观察者仍按各自的时效刷新。
    staleTime: 5 * 60_000,
    // 首帧可能来自旧快照。避免 document.title 隐式转换异常值时卸载全局效果。
    select: (settings) =>
      (typeof settings?.siteTitle === "string" && settings.siteTitle.trim()) || DEFAULT_SITE_TITLE,
  })
  React.useEffect(() => {
    const site = title ?? DEFAULT_SITE_TITLE
    const label = page ? uiText(page) + " · " + site : site
    document.title = online ? label : "[离线] " + label
  }, [online, page, title])
  return null
}
