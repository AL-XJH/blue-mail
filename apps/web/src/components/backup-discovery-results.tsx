import * as React from "react"
import { keepPreviousData, useQuery } from "@tanstack/react-query"
import { backupApi } from "@/lib/backup-api"
import type { BackupDestination, BackupUploadJob } from "@/lib/api-types"
import { uiText, useLanguage } from "@/lib/language"
import { errorMessage } from "@/lib/ui-errors"
import { formatBytes, formatDateTime } from "@/lib/utils"
import { AdminRetryButton, Empty, ListSkeleton } from "@/components/admin-fields"
import {
  BackupRestoreDialog,
  type RestoreCapabilityStatus,
} from "@/components/backup-restore-dialog"
import { Button } from "@/components/ui/button"

export function BackupDiscoveryResults({
  userId,
  source,
  destinations,
  revision,
  restoreAvailable,
  capability,
  restoreMaxBytes,
  onRestored,
}: {
  userId: string
  source: BackupUploadJob
  destinations: BackupDestination[]
  revision: string
  restoreAvailable: boolean
  capability?: RestoreCapabilityStatus
  restoreMaxBytes: number
  onRestored: (job: BackupUploadJob) => void
}) {
  useLanguage()
  const [cursors, setCursors] = React.useState([""])
  const cursor = cursors[cursors.length - 1]
  const ready =
    source.kind === "discover" && source.status === "succeeded" && !!source.discovery?.ready
  const entries = useQuery({
    queryKey: ["admin", "backup-discovery-entries", userId, source.id, cursor],
    queryFn: ({ signal }) => backupApi.backupDiscoveryEntries(source.id, cursor, signal),
    placeholderData: keepPreviousData,
    enabled: ready,
    retry: false,
  })
  if (!ready) return null

  return (
    <section
      className="@container min-w-0 space-y-3 border-t border-border/70 pt-4"
      data-blue-mail-i18n-ignore
    >
      <h4 className="text-sm font-semibold">
        {uiText("已认证云端索引 {0} 份", [source.discovery?.count || 0])}
      </h4>
      {source.discovery?.sourceFolderId && (
        <dl className="min-w-0 space-y-1 text-sm">
          <dt className="text-muted-foreground">{uiText("本次读取的 Google Drive 文件夹")}</dt>
          <dd className="font-mono text-xs wrap-anywhere">{source.discovery.sourceFolderId}</dd>
        </dl>
      )}
      <div
        role="note"
        className="rounded-md border border-border/70 bg-muted/30 p-3 text-sm leading-relaxed text-muted-foreground"
      >
        {uiText("索引认证不代表远端文件仍存在；恢复前仍会验证下载大小、摘要、密文认证和数据库")}
      </div>
      {entries.isPending && <ListSkeleton />}
      {entries.isError && (
        <div className="space-y-2">
          <div role="alert">
            <Empty state="error" text={errorMessage(entries.error)} />
          </div>
          <AdminRetryButton disabled={entries.isFetching} onClick={() => void entries.refetch()} />
        </div>
      )}
      {entries.data && !entries.data.items.length && (
        <div role="status">
          <Empty text="未发现可验证的云端备份索引" />
        </div>
      )}
      {entries.data?.items.map((entry) => (
        <div
          key={entry.id}
          className="min-w-0 space-y-4 rounded-lg border border-border/75 bg-muted/20 p-3 @sm:p-4"
        >
          <dl className="grid min-w-0 gap-3 text-sm tabular-nums @sm:grid-cols-2 [&_dt]:mb-1 [&_dt]:text-xs [&_dt]:text-muted-foreground">
            <div>
              <dt>{uiText("索引记录完成时间")}</dt>
              <dd>{formatDateTime(entry.completedAt)}</dd>
            </div>
            <div>
              <dt>{uiText("加密文件大小")}</dt>
              <dd>{formatBytes(entry.bytes)}</dd>
            </div>
            <div className="min-w-0 @sm:col-span-2">
              <dt>{uiText("云端对象标识")}</dt>
              <dd className="font-mono text-xs wrap-anywhere">{entry.objectKey}</dd>
            </div>
            <div className="min-w-0 @sm:col-span-2">
              <dt>{uiText("归档 SHA-256")}</dt>
              <dd className="font-mono text-xs wrap-anywhere">{entry.sha256}</dd>
            </div>
            <div className="min-w-0 @sm:col-span-2">
              <dt>{uiText("原备份地点 ID")}</dt>
              <dd className="font-mono text-xs wrap-anywhere">{entry.originalDestinationId}</dd>
            </div>
          </dl>
          <BackupRestoreDialog
            key={entry.id}
            source={source}
            discoveryEntry={entry}
            maxBytes={restoreMaxBytes}
            destinations={destinations}
            revision={revision}
            available={restoreAvailable}
            capability={capability}
            onCreated={onRestored}
          />
        </div>
      ))}
      {(cursors.length > 1 || entries.data?.nextCursor) && (
        <div className="flex flex-wrap items-center gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={cursors.length === 1 || entries.isFetching}
            onClick={() =>
              setCursors((current) => (current.length > 1 ? current.slice(0, -1) : current))
            }
          >
            {uiText("上一页")}
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={!entries.data?.nextCursor || entries.isFetching}
            onClick={() => {
              const next = entries.data?.nextCursor
              if (next)
                setCursors((current) =>
                  current[current.length - 1] === next ? current : [...current, next]
                )
            }}
          >
            {uiText("下一页")}
          </Button>
          {entries.isFetching && !entries.isPending && (
            <span role="status" className="text-xs text-muted-foreground">
              {uiText("正在加载...")}
            </span>
          )}
        </div>
      )}
    </section>
  )
}
