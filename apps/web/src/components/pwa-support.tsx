import { useMatch } from "react-router-dom"

import { PwaStatus } from "./pwa-status"

export function PwaSupport({ production = true }: { production?: boolean }) {
  // 与路由器共用大小写和编码规则，子路径也属于 Telegram 环境。
  const miniApp = useMatch("/tg/*")
  if (window.top !== window || miniApp) return null
  return <PwaStatus production={production} />
}
