import { type LucideIcon, RefreshCcw } from "lucide-react"
import { useMinSpin } from "@/lib/use-min-spin"

// 短请求结束后只让图标补足动画，按钮文字和禁用状态仍跟随原请求。
export function RefreshIcon({
  active,
  icon: Icon = RefreshCcw,
}: {
  active: boolean
  icon?: LucideIcon
}) {
  const spinning = useMinSpin(active)
  return <Icon aria-hidden="true" className={spinning ? "motion-safe:animate-spin" : undefined} />
}
