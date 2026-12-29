import { Mail, MailOpen, ShieldAlert, Star, type LucideIcon } from "lucide-react"
import { Skeleton } from "@/components/ui/skeleton"
import { Card, CardContent } from "@/components/ui/card"
import type { MailStats } from "@/lib/api"
import { numberFormatter } from "@/lib/utils"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"

const countFormatter = numberFormatter("zh-CN")

export function StatsSummary({
  stats,
  loading = false,
}: {
  stats?: Partial<MailStats>
  loading?: boolean
}) {
  useUiLanguage()

  // 只放「别处没有」的指标：未读在「阅读状态」卡、附件与容量在「存储用量」卡，
  // 这里再列一遍就是同一屏里同一数字出现两次。概览页轻量 summary 不含 autoSpamCount 时展示未读。
  const hasSpamCount = typeof stats?.autoSpamCount === "number"
  const cards: { id: string; label: string; value: number; icon: LucideIcon }[] = [
    { id: "total", icon: Mail, label: "总邮件", value: stats?.totalMessages || 0 },
    { id: "starred", icon: Star, label: "星标", value: stats?.starredMessages || 0 },
    hasSpamCount
      ? { id: "spam", icon: ShieldAlert, label: "垃圾判定", value: stats?.autoSpamCount || 0 }
      : { id: "unread", icon: MailOpen, label: "未读邮件", value: stats?.unreadMessages || 0 },
  ]
  return (
    <Card className="@container bg-stats-soft/50" aria-hidden={loading || undefined}>
      <CardContent className="grid divide-y divide-stats/20 px-4 py-1 @sm:grid-cols-3 @sm:divide-x @sm:divide-y-0 @sm:py-4 @lg:px-5">
        {cards.map((c) => (
          <div
            key={c.id}
            className="flex min-w-0 items-center justify-between gap-3 py-2 @sm:block @sm:px-4 @sm:py-0 @sm:first:pl-0 @sm:last:pr-0"
          >
            <div className="text-xs text-muted-foreground">{uiText(c.label)}</div>
            <div className="mt-1 break-all text-lg font-semibold text-stats-strong tabular-nums tracking-tight">
              {countFormatter.format(c.value)}
            </div>
          </div>
        ))}
      </CardContent>
    </Card>
  )
}
