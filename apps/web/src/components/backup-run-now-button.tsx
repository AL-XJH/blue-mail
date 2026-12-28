import * as React from "react"
import { useQuery } from "@tanstack/react-query"
import { Play } from "lucide-react"
import { backupApi } from "@/lib/backup-api"
import type { BackupDestination, BackupUploadJob } from "@/lib/api-types"
import {
  backupDestinationReady,
  backupRecipientUsesPassword,
  backupUnavailableText,
  newBackupRequestId,
} from "@/lib/backup-targets"
import { uiText, useLanguage } from "@/lib/language"
import { errorMessage } from "@/lib/ui-errors"
import { Button } from "@/components/ui/button"

export function BackupRunNowButton({
  userId,
  destination,
  revision,
  editable,
  onCreated,
}: {
  userId: string
  destination: BackupDestination
  revision: string
  editable: boolean
  onCreated: (job: BackupUploadJob) => void
}) {
  useLanguage()
  const capabilities = useQuery({
    queryKey: ["admin", "backup-capabilities", userId],
    queryFn: backupApi.backupCapabilities,
    enabled: !!userId,
    retry: false,
  })
  const [pending, setPending] = React.useState(false)
  const [error, setError] = React.useState("")
  const busy = React.useRef(false)
  const attempt = React.useRef<
    { requestId: string; revision: string; recipient: string } | undefined
  >(undefined)
  const available =
    editable &&
    backupDestinationReady(destination) &&
    capabilities.isSuccess &&
    capabilities.fetchStatus === "idle" &&
    capabilities.data.onlineBackupAvailable === true &&
    backupRecipientUsesPassword(capabilities.data.recipient)
  // 灰按钮必须给出原因：权限、地点未就绪、能力不可用、缺备份密码各说一句。
  const unavailable = available
    ? ""
    : !editable
      ? uiText("当前账号无权执行备份")
      : capabilities.isError
        ? errorMessage(capabilities.error)
        : backupUnavailableText(destination, capabilities.isSuccess ? capabilities.data : undefined)
  async function execute() {
    if (!available || busy.current) return
    busy.current = true
    setPending(true)
    setError("")
    try {
      const binding = { revision, recipient: capabilities.data!.recipient! }
      if (
        !attempt.current ||
        attempt.current.revision !== binding.revision ||
        attempt.current.recipient !== binding.recipient
      ) {
        attempt.current = { ...binding, requestId: newBackupRequestId() }
      }
      const job = await backupApi.createBackupSnapshot({
        destinationIds: [destination.id],
        destinationsRevision: attempt.current.revision,
        expectedRecipient: attempt.current.recipient,
        requestId: attempt.current.requestId,
      })
      attempt.current = undefined
      // 与云端发现共用任务面板的详情缓存和列表刷新，避免先拉一遍再打开详情。
      onCreated(job)
    } catch (cause) {
      // Retain the same nonce after an ambiguous response so another click can
      // only return the original admission, never silently create duplicate work.
      setError(errorMessage(cause))
      void capabilities.refetch()
    } finally {
      busy.current = false
      setPending(false)
    }
  }
  return (
    <div className="space-y-2" data-blue-mail-i18n-ignore>
      <Button type="button" disabled={!available || pending} onClick={() => void execute()}>
        <Play className="h-4 w-4" aria-hidden="true" />
        {uiText(pending ? "正在提交备份..." : "立即执行")}
      </Button>
      {error && (
        <div role="alert" className="text-sm text-destructive">
          {uiText(error)}
        </div>
      )}
      {unavailable && !error && (
        <div role="status" className="text-sm text-muted-foreground">
          {unavailable}
        </div>
      )}
    </div>
  )
}
