import { Card, CardContent } from "@/components/ui/card"
import type { MailStats } from "@/lib/api"
import { numberFormatter } from "@/lib/utils"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"

const countFormatter = numberFormatter("zh-CN")

export function StatsSummary({ stats }: { stats?: Partial<MailStats> }) {
  useUiLanguage()

  // 只放「别处没有」的指标：未读在「阅读状态」卡、附件与容量在「存储用量」卡，
  // 这里再列一遍就是同一屏里同一数字出现两次。概览页轻量 summary 不含 autoSpamCount 时展示未读。
  const hasSpamCount = typeof stats?.autoSpamCount === "number"
  const cards: { id: string; label: string; value: number }[] = [
    { id: "total", label: "总邮件", value: stats?.totalMessages || 0 },
    { id: "starred", label: "星标", value: stats?.starredMessages || 0 },
    hasSpamCount
      ? { id: "spam", label: "垃圾判定", value: stats?.autoSpamCount || 0 }
      : { id: "unread", label: "未读邮件", value: stats?.unreadMessages || 0 },
  ]
  return (
    <Card>
      <CardContent className="grid grid-cols-3 gap-4 p-4">
        {cards.map((c) => (
          <div
            key={c.id}
            className="min-w-0 border-l border-border/60 pl-4 first:border-l-0 first:pl-0"
          >
            <div className="text-xs text-muted-foreground">{uiText(c.label)}</div>
            <div className="mt-1 break-all text-lg font-semibold tabular-nums tracking-tight">
              {countFormatter.format(c.value)}
            </div>
          </div>
        ))}
      </CardContent>
    </Card>
  )
}
