import * as React from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Clock3, Download, Plus, Trash2, Upload } from "lucide-react"
import { backupApi } from "@/lib/backup-api"
import type { BackupDestination, BackupUploadJob } from "@/lib/api-types"
import {
  backupCapabilityText,
  backupDestinationReady,
  backupRecipientUsesPassword,
  newBackupRequestId,
} from "@/lib/backup-targets"
import { uiText, useLanguage } from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { authSessionGeneration } from "@/lib/auth-session"
import { refreshAfterWrite } from "@/lib/query-cache"
import { savedAttempt } from "@/lib/backup-maintenance-attempt"
import { formatBytes, formatDateTime } from "@/lib/utils"
import { AdminRetryAlert, Empty, ListSkeleton } from "@/components/admin-fields"
import { StatusBadge, type StatusTone } from "@/components/status-badge"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { RefreshIcon } from "@/components/refresh-icon"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

// 任务列表、轮询和失败报告都不需要恢复向导。发现结果也仅在索引就绪后加载。
const BackupMaintenancePanel = React.lazy(() =>
  import("@/components/backup-maintenance-panel").then((module) => ({
    default: module.BackupMaintenancePanel,
  }))
)
const BackupRestoreDialog = React.lazy(() =>
  import("@/components/backup-restore-dialog").then((module) => ({
    default: module.BackupRestoreDialog,
  }))
)
const BackupDiscoveryResults = React.lazy(() =>
  import("@/components/backup-discovery-results").then((module) => ({
    default: module.BackupDiscoveryResults,
  }))
)

function active(job?: BackupUploadJob) {
  return job?.status === "queued" || job?.status === "running"
}

// Copies the server will still verify and delete: succeeded uploads whose
// retention receipt has not reached a terminal state yet.
function deletableCopies(job?: BackupUploadJob | null) {
  if (!job) return 0
  return job.results.filter((result) => {
    const state = job.pruned?.[result.destination_id]?.state
    return (
      result.state === "succeeded" &&
      !!result.object_key &&
      state !== "deleted" &&
      state !== "missing"
    )
  }).length
}

// 续传后副本数量可能不变，但对象、地点或删除回执已经变化。
function sameDeletion(target: BackupUploadJob, current?: BackupUploadJob) {
  if (!current || active(current) || current.kind === "restore") return false
  const snapshot = (job: BackupUploadJob) =>
    JSON.stringify([
      job.id,
      job.kind,
      job.status,
      job.createdAt,
      job.completedAt,
      job.resumeCount,
      job.artifact.id,
      job.artifact.sha256,
      job.artifact.bytes,
      job.locations,
      job.results.map((result) => [
        result.destination_id,
        result.state,
        result.object_key,
        job.pruned?.[result.destination_id]?.state,
      ]),
    ])
  return snapshot(target) === snapshot(current)
}

function jobStatusText(job: BackupUploadJob) {
  if (job.kind === "discover") {
    if (job.status === "succeeded" && job.discovery?.ready) return uiText("云端发现完成")
    if (job.status === "failed") return uiText("云端发现失败")
    if (job.status === "running") return uiText("正在发现和认证云端索引")
    if (job.status === "interrupted") return uiText("云端发现已中断，请重新创建发现任务")
  }
  if (job.kind === "restore") {
    if (job.status === "succeeded" && job.restore?.ready) return uiText("备份已验证并隔离暂存")
    if (job.status === "failed") return uiText("恢复验证失败")
    if (job.status === "running")
      return uiText(job.phase === "decrypting" ? "正在解密和验证备份" : "正在下载云端备份")
  }
  if (job.status === "running") {
    if (job.phase === "collecting") return uiText("正在采集数据")
    if (job.phase === "encrypting") return uiText("正在加密归档")
    if (job.phase === "uploading") return uiText("上传中")
    if (job.phase === "retaining") return uiText("正在校验和清理旧备份")
    if (job.kind === "snapshot") return uiText("正在执行备份")
  }
  if (job.kind === "snapshot") {
    if (job.status === "succeeded") return uiText("备份完成")
    if (job.status === "failed") return uiText("备份失败")
  }
  return statusText(job.status)
}

function statusText(status: string) {
  switch (status) {
    case "queued":
      return uiText("排队中")
    case "running":
      return uiText("上传中")
    case "succeeded":
      return uiText("上传完成")
    case "partial":
      return uiText("部分成功")
    case "failed":
      return uiText("上传失败")
    case "cancelled":
      return uiText("已取消")
    case "interrupted":
      return uiText("任务中断，远端结果可能不确定")
    default:
      return uiText("操作未完成，请稍后重试")
  }
}

function jobTone(status: string): StatusTone {
  switch (status) {
    case "succeeded":
      return "success"
    case "partial":
      return "warning"
    case "running":
      return "info"
    case "failed":
    case "interrupted":
      return "danger"
    default:
      return "muted"
  }
}

function resultError(code?: string) {
  switch (code) {
    case "discovery_failed":
      return uiText("云端索引读取或认证失败，请检查地点、主密钥和网络策略")
    case "discovery_interrupted":
      return uiText("云端发现已中断，请重新创建发现任务")
    case "key_unavailable":
      return uiText("备份加密密钥缺失或不匹配，请检查服务器配置")
    case "recovery_index_publish_failed":
      return uiText("密文已上传，但云端恢复索引发布失败；请独立保存报告")
    case "checkpoint_unavailable":
      return uiText("上传检查点无法安全保存，已停止后续传输")
    case "checkpoint_mismatch":
      return uiText("上传检查点与文件或地点不匹配，请创建新上传任务")
    case "upload_session_uncertain":
      return uiText("远端上传会话结果不确定，请检查存储端后创建新任务")
    case "upload_session_expired":
      return uiText("远端上传会话已过期，可继续任务重建会话")
    case "upload_completion_uncertain":
      return uiText("远端完成状态待确认，可继续任务重新核对")
    case "remote_verification_failed":
    case "invalid_upload_progress":
      return uiText("远端文件或进度校验失败，未确认上传成功")
    case "restore_download_failed":
      return uiText("备份下载或可信摘要校验失败，当前邮件未被覆盖")
    case "restore_verification_failed":
      return uiText("恢复密钥、归档认证或数据库检查失败，当前邮件未被覆盖")
    case "restore_workspace_unavailable":
    case "restore_configuration_changed":
      return uiText("私有恢复工作区不可用或配置已变化")
    case "restore_cleanup_failed":
      return uiText("恢复暂存清理失败，请联系管理员检查私有工作区")
    case "restore_interrupted":
      return uiText("恢复验证中断，请重新提交恢复任务")
    case "reauthorization_required":
      return uiText("Google Drive 授权已失效，请重新授权")
    case "snapshot_failed":
    case "collection_failed":
      return uiText("数据采集未完成，未生成可上传归档")
    case "encryption_failed":
      return uiText("归档加密未完成，请检查服务器备份配置")
    case "configuration_changed":
    case "recipient_changed":
    case "capture_configuration_changed":
      return uiText("备份配置已变化，请重新创建任务")
    case "snapshot_cleanup_failed":
      return uiText("私有暂存清理失败，请联系管理员检查")
    case "artifact_publication_failed":
      return uiText("加密归档发布失败，未开始上传")
    case "capture_interrupted":
      return uiText("任务中断，远端结果可能不确定")
    case "destination_changed":
      return uiText("地点配置已变化，需重新提交任务")
    case "access_denied":
      return uiText("远端拒绝访问")
    case "endpoint_blocked":
      return uiText("存储地址被安全策略拒绝")
    case "tls_error":
      return uiText("存储服务器证书校验失败")
    case "timeout":
      return uiText("上传超时")
    case "artifact_unavailable":
      return uiText("加密归档不可用或校验失败")
    case "server_shutdown":
    case "lease_expired":
    case "lease_lost":
    case "heartbeat_failed":
      return uiText("任务中断，远端结果可能不确定")
    case "user_cancelled":
    case "cancelled":
      return uiText("已取消")
    default:
      return uiText("上传未完成，请检查地点配置后重试")
  }
}

// 轮询只更新状态有变化的行，保留其余任务的时间和操作按钮。
const BackupJobRow = React.memo(function BackupJobRow({
  job,
  deletePending,
  onInspect,
  onDelete,
}: {
  job: BackupUploadJob
  deletePending: boolean
  onInspect: (id: string) => void
  onDelete: (job: BackupUploadJob) => void
}) {
  const canDelete = job.kind !== "restore" && !active(job)
  return (
    <div className="grid grid-cols-[minmax(0,1fr)_auto] items-start gap-1 rounded-lg border border-border/75 bg-muted/30 p-1.5 transition-colors hover:border-border hover:bg-muted/60 @md:items-center">
      <Button
        variant="ghost"
        className="h-auto min-w-0 flex-col items-start gap-2 whitespace-normal px-2 py-1.5 text-left shadow-none hover:bg-transparent @md:flex-row @md:items-center @md:justify-between @md:gap-4"
        aria-label={uiText(
          job.kind === "discover"
            ? "查看发现任务 {0}"
            : job.kind === "restore"
              ? "查看恢复任务 {0}"
              : "查看上传任务 {0}",
          [job.id]
        )}
        onClick={() => onInspect(job.id)}
      >
        <span className="min-w-0 space-y-1">
          <span className="block text-sm leading-snug wrap-anywhere">
            {job.destinationNames.join(" / ")}
          </span>
          <span className="block text-xs font-normal text-muted-foreground">
            {uiText(
              job.kind === "discover"
                ? "云端发现"
                : job.kind === "restore"
                  ? "恢复验证"
                  : job.kind === "snapshot"
                    ? "在线备份"
                    : "归档上传"
            )}
          </span>
          <span className="block text-xs font-normal tabular-nums text-muted-foreground">
            {formatDateTime(job.createdAt)}
          </span>
        </span>
        <StatusBadge
          tone={jobTone(job.status)}
          className="h-auto max-w-full whitespace-normal py-0.5 leading-snug @md:max-w-48"
        >
          {jobStatusText(job)}
        </StatusBadge>
      </Button>
      {canDelete && (
        <Button
          variant="destructive"
          size="icon"
          className="size-8"
          aria-label={uiText("删除备份任务 {0}", [job.id])}
          title={uiText("删除备份")}
          disabled={deletePending}
          onClick={() => onDelete(job)}
        >
          <Trash2 className="h-4 w-4" />
        </Button>
      )}
    </div>
  )
})

// 地点编辑器的表单输入不会改变已保存的地点或任务。
export const BackupUploadPanel = React.memo(function BackupUploadPanel({
  userId,
  destinations,
  revision,
  preferredId,
  canUpload,
  jobToOpen = null,
  onJobOpened,
}: {
  userId: string
  destinations: BackupDestination[]
  revision: string
  preferredId?: string
  canUpload: boolean
  jobToOpen?: BackupUploadJob | null
  onJobOpened?: (job: BackupUploadJob) => void
}) {
  useLanguage()
  const client = useQueryClient()
  const capabilities = useQuery({
    queryKey: ["admin", "backup-capabilities", userId],
    queryFn: backupApi.backupCapabilities,
    enabled: !!userId,
    retry: false,
  })
  const [pageCursors, setPageCursors] = React.useState<string[]>([""])
  const cursor = pageCursors[pageCursors.length - 1]
  const pageIndex = pageCursors.length - 1
  const [detailId, setDetailId] = React.useState("")
  const handledJob = React.useRef<BackupUploadJob | null>(null)
  const jobsKey = ["admin", "backup-jobs", userId, cursor]
  const jobs = useQuery({
    queryKey: jobsKey,
    queryFn: ({ signal }) => backupApi.backupUploadJobs(cursor, signal),
    enabled: !!userId,
    retry: false,
    refetchInterval: (q) => {
      const running = q.state.data?.items.filter(active) || []
      if (!running.length) return false
      // The detail query already refreshes this task every two seconds. Pause
      // the list only when it has no other active task to track.
      if (
        running.length === 1 &&
        running[0].id === detailId &&
        active(client.getQueryData(["admin", "backup-job", userId, detailId]))
      )
        return false
      return 2000
    },
  })
  const showJob = React.useCallback(
    (job: BackupUploadJob) => {
      const detailKey = ["admin", "backup-job", userId, job.id]
      // 创建回执只用于填充空缓存，保留已有进度和正在进行的查询。
      if (!client.getQueryData<BackupUploadJob>(detailKey)) client.setQueryData(detailKey, job)
      setDetailId(job.id)
      setPageCursors([""])
      // 新任务回到首页。所有旧游标都失效，但切换前仍在观察的历史页无需重读。
      const queryKey = ["admin", "backup-jobs", userId]
      void client.cancelQueries({ queryKey })
      void client.invalidateQueries({ queryKey, refetchType: "none" })
      return client.refetchQueries({ queryKey: [...queryKey, ""], type: "active" })
    },
    [client, userId]
  )
  React.useEffect(() => {
    if (handledJob.current === jobToOpen) return
    handledJob.current = jobToOpen
    if (!jobToOpen) return
    onJobOpened?.(jobToOpen)
    void showJob(jobToOpen)
    void client.invalidateQueries({ queryKey: ["admin", "backup-destinations", userId] })
  }, [client, jobToOpen, onJobOpened, showJob, userId])
  const detail = useQuery({
    queryKey: ["admin", "backup-job", userId, detailId],
    queryFn: ({ signal }) => backupApi.backupUploadJob(detailId, signal),
    enabled: !!userId && !!detailId,
    retry: false,
    refetchInterval: (q) => (active(q.state.data) ? 2000 : false),
  })
  const jobsRefreshing = jobs.isFetching || capabilities.isFetching
  // 父组件按用户 ID 挂载。即使当前页没有恢复任务，也要继续跟踪刷新前发出的请求。
  const [initialAttempt] = React.useState(() => savedAttempt(userId))
  const [maintenanceSource, setMaintenanceSource] = React.useState<BackupUploadJob>()
  React.useEffect(() => {
    const job =
      detail.data ||
      jobs.data?.items.find(
        (item) => item.kind === "restore" && item.status === "succeeded" && item.restore?.ready
      )
    if (job?.kind === "restore" && job.status === "succeeded" && job.restore?.ready) {
      setMaintenanceSource(job)
    }
  }, [detail.data, jobs.data])
  // 首屏、翻页和查看历史记录无需重新请求地点和归档。列表与详情轮询
  // 可能先后报告同一个任务结束，按任务和完成时间去重。
  const previousJobs = React.useRef<{
    firstPageLoaded: boolean
    visible: Set<string>
    completed: Set<string>
  } | null>(null)
  React.useEffect(() => {
    const previous = previousJobs.current
    const visible = new Set<string>()
    const completed = new Set<string>()
    let changed = false
    function observe(job: BackupUploadJob, fromList: boolean) {
      visible.add(job.id)
      if (active(job)) return
      const key = `${job.id}:${job.status}:${job.completedAt || ""}`
      completed.add(key)
      if (!previous || previous.completed.has(key)) return
      // 两次轮询之间出现并完成的新任务也要刷新。
      if (previous.visible.has(job.id) || (fromList && !cursor && previous.firstPageLoaded)) {
        changed = true
      }
    }
    jobs.data?.items.forEach((job) => observe(job, true))
    if (detail.data) observe(detail.data, false)
    previousJobs.current = { firstPageLoaded: !cursor && !!jobs.data, visible, completed }
    if (!changed) return
    void client.invalidateQueries({ queryKey: ["admin", "backup-destinations", userId] })
    void client.invalidateQueries({ queryKey: ["admin", "backup-artifacts", userId] })
  }, [client, cursor, detail.data, jobs.data, userId])
  const [upload, setUpload] = React.useState<{
    requestId: string
    revision: string
    kind: "upload" | "snapshot"
    recipient: string
  } | null>(null)
  // 读取目录会遍历并校验宿主机上的归档。任务轮询、在线备份和刷新历史无需扫描。
  const artifacts = useQuery({
    queryKey: ["admin", "backup-artifacts", userId],
    queryFn: ({ signal }) => backupApi.backupArtifacts(signal),
    subscribed: upload?.kind === "upload",
    enabled: !!userId && upload?.kind === "upload",
    staleTime: 0,
    retry: false,
  })
  const [artifactId, setArtifactId] = React.useState("")
  const catalogReady =
    upload?.kind === "upload" && artifacts.isSuccess && artifacts.fetchStatus === "idle"
  const availableArtifacts =
    catalogReady && artifacts.data?.available ? artifacts.data.items : undefined
  // 只在首次加载时默认选中最新项。后台刷新不能把用户确认的文件换成另一份。
  React.useEffect(() => {
    if (!artifactId && availableArtifacts?.length) setArtifactId(availableArtifacts[0].id)
  }, [availableArtifacts, artifactId])
  const artifactSelected =
    !!artifactId && availableArtifacts?.some((item) => item.id === artifactId)

  const [targetIds, setTargetIds] = React.useState<string[]>([])
  const [pending, setPending] = React.useState(false)
  const [error, setError] = React.useState("")
  const [deleteTarget, setDeleteTarget] = React.useState<BackupUploadJob | null>(null)
  const [deletePending, setDeletePending] = React.useState(false)
  const busy = React.useRef(false)

  const snapshotReady =
    capabilities.isSuccess &&
    capabilities.fetchStatus === "idle" &&
    capabilities.data.onlineBackupAvailable === true &&
    backupRecipientUsesPassword(capabilities.data.recipient)
  // 不允许旧弹窗指向已隐藏的地点或使用已轮换的加密设置。
  const uploadChanged =
    !!upload &&
    (upload.revision !== revision ||
      targetIds.some(
        (id) => !destinations.some((item) => item.id === id && backupDestinationReady(item))
      ) ||
      (upload.kind === "snapshot" &&
        capabilities.isSuccess &&
        upload.recipient !== capabilities.data.recipient))
  const uploadBlocked =
    !canUpload || uploadChanged || (upload?.kind === "snapshot" && !snapshotReady)

  const inspectJob = React.useCallback((id: string) => {
    setDetailId(id)
    setError("")
  }, [])

  function openUpload(kind: "upload" | "snapshot" = "upload") {
    setUpload({
      requestId: newBackupRequestId(),
      revision,
      kind,
      recipient: capabilities.data?.recipient || "",
    })
    setArtifactId("")
    const preferred =
      destinations.find((d) => d.id === preferredId && backupDestinationReady(d)) ||
      destinations.find(backupDestinationReady)
    setTargetIds(preferred ? [preferred.id] : [])
    setError("")
  }

  const deleteCheck = React.useRef<AbortController | null>(null)
  React.useEffect(() => () => deleteCheck.current?.abort(), [])
  const deleteChanged =
    !!deleteTarget &&
    !sameDeletion(
      deleteTarget,
      jobs.data?.items.find((item) => item.id === deleteTarget.id)
    )
  async function confirmDelete() {
    if (!deleteTarget || deletePending || deleteCheck.current || busy.current) return
    const target = deleteTarget
    const generation = authSessionGeneration()
    const check = new AbortController()
    deleteCheck.current = check
    const listKey = ["admin", "backup-jobs", userId]
    const detailKey = ["admin", "backup-job", userId, target.id]
    const stillCurrent = () => {
      const page = client.getQueryState<{ items: BackupUploadJob[] }>([...listKey, cursor])
      return (
        page?.status === "success" &&
        !page.isInvalidated &&
        sameDeletion(
          target,
          page.data?.items.find((item) => item.id === target.id)
        )
      )
    }
    setDeletePending(true)
    setError("")
    try {
      if (!stillCurrent()) throw new ApiError(409, "备份任务已变化，请刷新后重试")
      const current = await backupApi.backupUploadJob(target.id, check.signal)
      if (check.signal.aborted || generation !== authSessionGeneration()) return
      if (!stillCurrent() || !sameDeletion(target, current))
        throw new ApiError(409, "备份任务已变化，请刷新后重试")
      await backupApi.deleteBackupUpload(target.id)
      if (generation !== authSessionGeneration()) return
      client.removeQueries({ queryKey: detailKey, exact: true })
      if (detailId === target.id) setDetailId("")
      const remaining = (jobs.data?.items.length || 0) - 1
      if (remaining <= 0 && pageCursors.length > 1) setPageCursors((prev) => prev.slice(0, -1))
    } catch (err) {
      if (generation !== authSessionGeneration() || check.signal.aborted) return
      setError(errorMessage(err))
      void refreshAfterWrite(client, detailKey)
    } finally {
      // 远端清理可能只完成了一部分，失败时也必须更新副本和地点状态。
      if (generation === authSessionGeneration()) {
        void refreshAfterWrite(client, listKey)
        void refreshAfterWrite(client, ["admin", "backup-destinations", userId])
      }
      deleteCheck.current = null
      setDeleteTarget(null)
      setDeletePending(false)
    }
  }

  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!upload || busy.current || uploadBlocked) return
    if (
      (upload.kind === "upload" && !artifactSelected) ||
      targetIds.length < 1 ||
      targetIds.length > 16
    ) {
      setError(
        upload.kind === "snapshot" ? "请选择 1 到 16 个备份地点" : "请选择归档及 1 到 16 个地点"
      )
      return
    }
    const generation = authSessionGeneration()
    busy.current = true
    setPending(true)
    setError("")
    try {
      const payload = {
        destinationIds: targetIds,
        requestId: upload.requestId,
        destinationsRevision: upload.revision,
      }
      const job =
        upload.kind === "snapshot"
          ? await backupApi.createBackupSnapshot({
              ...payload,
              expectedRecipient: upload.recipient,
            })
          : await backupApi.createBackupUpload({ ...payload, artifactId })
      if (generation !== authSessionGeneration()) return
      setUpload(null)
      await showJob(job)
    } catch (e) {
      if (generation !== authSessionGeneration()) return
      // 超时或网络中断时后端可能已入队；保留 requestId 让重试命中同一任务，避免重复上传和采集。
      if (e instanceof ApiError && [400, 409, 422].includes(e.status)) {
        setUpload((prev) => (prev ? { ...prev, requestId: newBackupRequestId() } : prev))
      }
      setError(errorMessage(e))
    } finally {
      busy.current = false
      setPending(false)
    }
  }

  async function updateJob(job: BackupUploadJob, action: "cancel" | "resume") {
    const detailKey = ["admin", "backup-job", userId, job.id]
    const state = client.getQueryState<BackupUploadJob>(detailKey)
    if (
      busy.current ||
      !state ||
      state.status !== "success" ||
      state.data !== job ||
      state.isInvalidated ||
      job.id !== detailId
    )
      return
    if (action === "resume" ? !canUpload || !job.canResume : !active(job) || job.cancelRequested)
      return
    const generation = authSessionGeneration()
    busy.current = true
    setPending(true)
    setError("")
    let resumed = false
    try {
      if (action === "resume") {
        const updated = await backupApi.resumeBackupUpload(job.id, revision)
        if (generation !== authSessionGeneration()) return
        if (
          !active(updated) ||
          updated.kind !== job.kind ||
          updated.artifact.id !== job.artifact.id ||
          updated.artifact.sha256 !== job.artifact.sha256 ||
          (updated.resumeCount ?? 0) <= (job.resumeCount ?? 0)
        )
          throw new ApiError(0, "无法确认续传状态，请刷新后重试")
        // 续传前的失败详情不能覆盖入队回执，否则轮询会再次停止。
        void client.cancelQueries({ queryKey: detailKey, exact: true })
        client.setQueryData(detailKey, updated)
        resumed = true
      } else {
        await backupApi.cancelBackupUpload(job.id)
      }
    } catch (e) {
      if (generation === authSessionGeneration()) setError(errorMessage(e))
    } finally {
      if (generation === authSessionGeneration()) {
        // 即使回执丢失也可能已取消或续传，列表和详情都要重新核对。
        if (!resumed) void refreshAfterWrite(client, detailKey)
        void refreshAfterWrite(client, ["admin", "backup-jobs", userId])
        if (action === "resume")
          void refreshAfterWrite(client, ["admin", "backup-destinations", userId])
      }
      busy.current = false
      setPending(false)
    }
  }

  return (
    <section
      className="@container min-w-0 overflow-hidden rounded-lg border border-border/80 bg-card shadow-[var(--panel-shadow)]"
      data-blue-mail-i18n-ignore
    >
      <header className="flex flex-wrap items-center justify-between gap-3 border-b border-border/70 px-4 py-3 sm:px-5">
        <div className="flex min-w-0 items-center gap-2.5 text-sm font-semibold">
          <span
            className="grid size-8 shrink-0 place-items-center rounded-lg bg-brand-soft text-brand-strong"
            aria-hidden="true"
          >
            <Clock3 className="size-4" />
          </span>
          {uiText("备份与恢复任务")}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            className="size-8"
            variant="ghost"
            size="icon"
            aria-label={uiText("刷新上传任务")}
            disabled={pending || jobsRefreshing}
            onClick={() => {
              setError("")
              void jobs.refetch()
              void capabilities.refetch()
            }}
          >
            <RefreshIcon active={jobsRefreshing} />
          </Button>
          <Button
            size="sm"
            className="min-w-0 max-w-full"
            variant="outline"
            onClick={() => openUpload("upload")}
            disabled={!canUpload || pending || !destinations.some(backupDestinationReady)}
          >
            <Upload aria-hidden="true" />
            <span className="truncate">{uiText("上传归档")}</span>
          </Button>
          <Button
            size="sm"
            className="min-w-0 max-w-full"
            onClick={() => openUpload("snapshot")}
            disabled={
              !canUpload || pending || !snapshotReady || !destinations.some(backupDestinationReady)
            }
          >
            <Plus aria-hidden="true" />
            <span className="truncate">{uiText("新建备份")}</span>
          </Button>
        </div>
      </header>
      <div className="space-y-3 p-4 sm:p-5">
        {capabilities.isPending && <Empty state="loading" text="加载中..." />}
        {capabilities.isError && (
          <div role="alert">
            <Empty state="error" text={errorMessage(capabilities.error)} />
          </div>
        )}
        {capabilities.data && !capabilities.data.onlineBackupAvailable && (
          <div
            role="status"
            className="rounded-md border border-border/70 bg-muted/30 px-3 py-2 text-sm leading-relaxed text-muted-foreground"
          >
            {backupCapabilityText(capabilities.data.reason)}
          </div>
        )}
        {!destinations.some((d) => !d.disabled) && (
          <div
            role="status"
            className="rounded-md border border-border/70 bg-muted/30 px-3 py-2 text-sm leading-relaxed text-muted-foreground"
          >
            {uiText("请先启用至少一个备份地点")}
          </div>
        )}
        {jobs.isError && (
          <div role="alert">
            <Empty state="error" text={errorMessage(jobs.error)} />
          </div>
        )}
        {error && !upload && !detailId && (
          <div role="alert">
            <Empty state="error" text={error} />
          </div>
        )}
        {jobs.isPending && <ListSkeleton />}
        {jobs.data && !jobs.data.items.length && <Empty text="暂无上传任务" />}
        {jobs.data?.items.map((job) => (
          <BackupJobRow
            key={job.id}
            job={job}
            deletePending={deletePending || !jobs.isSuccess || pending}
            onInspect={inspectJob}
            onDelete={setDeleteTarget}
          />
        ))}
        {(pageIndex > 0 || jobs.data?.nextCursor) && (
          <div className="@container flex flex-wrap items-center gap-2">
            <Button
              variant="outline"
              size="sm"
              disabled={pageIndex === 0 || jobs.isFetching}
              onClick={() => setPageCursors((prev) => prev.slice(0, -1))}
            >
              {uiText("上一页")}
            </Button>
            <span className="min-w-0 text-xs wrap-anywhere tabular-nums text-muted-foreground @max-[14rem]:order-first @max-[14rem]:w-full">
              {uiText("第 {0} 页", [pageIndex + 1])}
            </span>
            <Button
              variant="outline"
              size="sm"
              disabled={!jobs.data?.nextCursor || jobs.isFetching}
              onClick={() => setPageCursors((prev) => [...prev, jobs.data?.nextCursor || ""])}
            >
              {uiText("下一页")}
            </Button>
          </div>
        )}
        <ConfirmDialog
          open={!!deleteTarget}
          title={uiText("删除这条备份记录？")}
          description={
            deleteChanged || jobs.isError
              ? uiText("备份任务已变化，请刷新后重试")
              : deletableCopies(deleteTarget) > 0
                ? uiText("将同时删除该备份在 {0} 个地点的远端副本，且无法恢复。", [
                    deletableCopies(deleteTarget),
                  ])
                : uiText("该备份的远端副本已清理，这里只删除任务记录。")
          }
          confirmText={uiText("删除备份")}
          destructive
          confirmDisabled={deleteChanged || !jobs.isSuccess || pending}
          pending={deletePending}
          onOpenChange={(open) => {
            if (!open && !deletePending) setDeleteTarget(null)
          }}
          onConfirm={confirmDelete}
        />
        {(initialAttempt || maintenanceSource) && (
          <React.Suspense fallback={<div role="status">{uiText("加载中...")}</div>}>
            <BackupMaintenancePanel
              key={userId}
              userId={userId}
              initialAttempt={initialAttempt}
              source={maintenanceSource}
              jobsKey={jobsKey}
              jobs={jobs.isSuccess ? jobs.data.items : undefined}
            />
          </React.Suspense>
        )}
      </div>
      <Dialog
        open={!!upload}
        onOpenChange={(open) => {
          if (!open && !pending) {
            setUpload(null)
            setError("")
          }
        }}
      >
        <DialogContent
          className="max-h-[90svh] w-[calc(100%-1rem)] overflow-y-auto p-4 sm:p-6"
          aria-describedby={undefined}
          data-blue-mail-i18n-ignore
        >
          <form onSubmit={submit} className="space-y-4">
            <DialogHeader>
              <DialogTitle>
                {uiText(upload?.kind === "snapshot" ? "新建在线备份" : "上传加密归档")}
              </DialogTitle>
            </DialogHeader>
            <div role="status" className="rounded-md bg-muted/60 p-3 text-sm">
              {uiText(
                upload?.kind === "snapshot"
                  ? "后台不停服采集数据库、邮件、附件与 DKIM，加密后上传；未索引邮件隔离保存，不是生产覆盖恢复"
                  : "仅上传已发布的归档，不会生成新的整站快照"
              )}
            </div>
            {upload?.kind === "snapshot" && (
              <div className="space-y-2">
                <Label>{uiText("备份加密方式")}</Label>
                <div className="break-all rounded-md bg-muted/60 p-3 font-mono text-xs">
                  {uiText("管理员设置的备份密码")}
                </div>
              </div>
            )}
            {upload?.kind === "upload" && (
              <div className="space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <Label htmlFor="backup-artifact">{uiText("选择加密归档")}</Label>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    disabled={pending || artifacts.fetchStatus !== "idle"}
                    onClick={() => void artifacts.refetch()}
                  >
                    {uiText(artifacts.isError ? "重试" : "刷新归档")}
                  </Button>
                </div>
                {artifacts.fetchStatus === "paused" ? (
                  <div role="status">{uiText("网络恢复后将加载归档")}</div>
                ) : artifacts.isFetching || artifacts.isPending ? (
                  <div role="status">{uiText("正在加载归档…")}</div>
                ) : artifacts.isError ? (
                  <div role="alert" className="text-sm text-destructive">
                    {uiText(errorMessage(artifacts.error))}
                  </div>
                ) : !artifacts.data.available ? (
                  <div role="status" className="text-sm text-muted-foreground">
                    {uiText("请先配置 BLUE_MAIL_BACKUP_ARTIFACT_DIR 并由宿主机发布加密归档")}
                  </div>
                ) : !availableArtifacts?.length ? (
                  <div role="status" className="text-sm text-muted-foreground">
                    {uiText("暂无已发布的加密归档")}
                  </div>
                ) : (
                  <Select
                    value={artifactSelected ? artifactId : ""}
                    onValueChange={setArtifactId}
                    disabled={pending}
                  >
                    <SelectTrigger id="backup-artifact">
                      <SelectValue placeholder={uiText("请重新选择加密归档")} />
                    </SelectTrigger>
                    <SelectContent data-blue-mail-i18n-ignore>
                      {availableArtifacts.map((item) => (
                        <SelectItem key={item.id} value={item.id}>
                          {formatDateTime(item.publishedAt)} · {formatBytes(item.bytes)} ·{" "}
                          {item.id.slice(-8)}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                )}
              </div>
            )}
            <div className="space-y-3">
              <div className="text-sm font-medium">{uiText("选择上传地点（最多 16 个）")}</div>
              {destinations
                .filter((d) => !d.disabled)
                .map((d) => (
                  <div key={d.id} className="flex items-center gap-2">
                    <Checkbox
                      id={`backup-upload-${d.id}`}
                      checked={targetIds.includes(d.id)}
                      disabled={
                        pending ||
                        !backupDestinationReady(d) ||
                        (targetIds.length >= 16 && !targetIds.includes(d.id))
                      }
                      onCheckedChange={(checked) =>
                        setTargetIds((ids) =>
                          checked ? [...ids, d.id] : ids.filter((id) => id !== d.id)
                        )
                      }
                    />
                    <Label className="break-words" htmlFor={`backup-upload-${d.id}`}>
                      {d.name}
                      {d.type === "drive" && !d.credentialsSet && (
                        <span className="ml-2 text-xs text-muted-foreground">
                          {uiText("Google Drive 需要授权")}
                        </span>
                      )}
                    </Label>
                  </div>
                ))}
            </div>
            {uploadChanged || (upload?.kind === "snapshot" && capabilities.isError) ? (
              <div role="alert" className="text-sm text-destructive">
                {uiText(
                  uploadChanged
                    ? "备份配置已变化，请重新打开后重试"
                    : errorMessage(capabilities.error)
                )}
              </div>
            ) : (
              error && (
                <div role="alert" className="text-sm text-destructive">
                  {uiText(error)}
                </div>
              )
            )}
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={pending}
                onClick={() => {
                  setUpload(null)
                  setError("")
                }}
              >
                {uiText("取消")}
              </Button>
              <Button
                type="submit"
                disabled={
                  pending ||
                  (upload?.kind === "upload" && !artifactSelected) ||
                  !targetIds.length ||
                  uploadBlocked
                }
              >
                {uiText(
                  pending
                    ? "处理中..."
                    : upload?.kind === "snapshot"
                      ? "创建备份任务"
                      : "加入上传队列"
                )}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
      <Dialog
        open={!!detailId}
        onOpenChange={(open) => {
          if (!open && !pending) {
            setDetailId("")
            setError("")
          }
        }}
      >
        <DialogContent
          className="max-h-[90svh] w-[calc(100%-1rem)] overflow-y-auto p-4 sm:max-w-2xl sm:p-6"
          aria-describedby={undefined}
          data-blue-mail-i18n-ignore
        >
          <DialogHeader>
            <DialogTitle>
              {uiText(
                detail.data?.kind === "discover"
                  ? "云端发现任务"
                  : detail.data?.kind === "restore"
                    ? "恢复任务"
                    : detail.data?.kind === "snapshot"
                      ? "备份任务"
                      : "上传任务"
              )}
            </DialogTitle>
          </DialogHeader>
          {detail.isPending &&
            (detail.fetchStatus === "paused" ? (
              <Empty text={uiText("等待网络连接后读取任务详情。")} />
            ) : (
              <ListSkeleton />
            ))}
          {detail.isError && (
            <AdminRetryAlert
              disabled={detail.isFetching || detail.fetchStatus === "paused"}
              aria-busy={detail.isFetching}
              onClick={() => void detail.refetch({ cancelRefetch: false })}
            >
              {detail.fetchStatus === "paused"
                ? uiText("等待网络连接后重新读取任务详情。")
                : errorMessage(detail.error)}
            </AdminRetryAlert>
          )}
          {detail.isSuccess && (
            <div className="min-w-0 space-y-4">
              <StatusBadge
                tone={jobTone(detail.data.status)}
                className="h-auto whitespace-normal py-0 leading-[18px]"
              >
                {jobStatusText(detail.data)}
              </StatusBadge>
              <div className="space-y-1">
                <Label>{uiText("任务 ID")}</Label>
                <div className="break-all font-mono text-xs">{detail.data.id}</div>
              </div>
              {detail.data.artifact.sha256 && (
                <div className="space-y-1">
                  <Label>{uiText("归档 SHA-256")}</Label>
                  <div className="break-all font-mono text-xs">{detail.data.artifact.sha256}</div>
                </div>
              )}
              {detail.data.artifact.id && (
                <div className="space-y-1">
                  <Label>{uiText("归档发布时间")}</Label>
                  <div className="text-sm">{formatDateTime(detail.data.artifact.publishedAt)}</div>
                </div>
              )}
              {detail.data.recipient && (
                <div className="space-y-1">
                  <Label>{uiText("备份加密方式")}</Label>
                  <div className="break-all font-mono text-xs">
                    {detail.data.recipient === "password" ||
                    backupRecipientUsesPassword(detail.data.recipient)
                      ? uiText("管理员设置的备份密码")
                      : detail.data.recipient}
                  </div>
                </div>
              )}
              {detail.data.summary && (
                <div className="space-y-2 rounded-md bg-muted/60 p-3 text-sm">
                  <div>
                    {uiText("已采集邮件 {0} 封、草稿 {1} 封、附件 {2} 个", [
                      detail.data.summary.messages,
                      detail.data.summary.drafts,
                      detail.data.summary.attachments,
                    ])}
                  </div>
                  <div>
                    {uiText("未索引候选 {0} 封（隔离保存）；外部缓存记录 {1} 条", [
                      detail.data.summary.unindexed,
                      detail.data.summary.externalCachedMessagesOnly,
                    ])}
                  </div>
                  {!!detail.data.summary.attachmentsMissing && (
                    <div className="text-muted-foreground">
                      {uiText("另有 {0} 个附件文件已丢失，本次备份已跳过，不影响其余数据", [
                        detail.data.summary.attachmentsMissing,
                      ])}
                    </div>
                  )}
                  {!!detail.data.summary.attachmentsOrphaned && (
                    <div className="text-muted-foreground">
                      {uiText("另有 {0} 条附件记录所属邮件已删除，本次备份已跳过", [
                        detail.data.summary.attachmentsOrphaned,
                      ])}
                    </div>
                  )}
                </div>
              )}
              {detail.data.errorCode && (
                <div role="status" className="text-sm text-muted-foreground">
                  {detail.data.kind === "discover" && detail.data.errorCode === "timeout"
                    ? uiText("云端发现超时，请检查网络后重试")
                    : resultError(detail.data.errorCode)}
                </div>
              )}
              {!!detail.data.resumeCount && (
                <div className="text-sm">
                  {uiText("已继续上传 {0} 次", [detail.data.resumeCount])}
                </div>
              )}
              {(detail.data.resumeCount || 0) >= 10 &&
                detail.data.status !== "succeeded" &&
                !active(detail.data) && (
                  <div role="status" className="text-sm text-muted-foreground">
                    {uiText("此任务已达到继续次数上限，请新建上传任务")}
                  </div>
                )}
              {detail.data.restore?.manifest && (
                <dl className="grid gap-3 rounded-md bg-muted/60 p-3 text-sm tabular-nums sm:grid-cols-2">
                  <div>
                    <dt>{uiText("备份创建时间")}</dt>
                    <dd>{formatDateTime(detail.data.restore.manifest.created)}</dd>
                  </div>
                  <div>
                    <dt>{uiText("数据库类型")}</dt>
                    <dd>{detail.data.restore.manifest.driver}</dd>
                  </div>
                  <div>
                    <dt>{uiText("归档格式版本")}</dt>
                    <dd>{detail.data.restore.manifest.version}</dd>
                  </div>
                  <div>
                    <dt>{uiText("备份范围")}</dt>
                    <dd>{detail.data.restore.manifest.scope}</dd>
                  </div>
                </dl>
              )}
              {detail.data.locations.map((location) => {
                const result = detail.data?.results.find((r) => r.destination_id === location.id)
                const locationStatus =
                  detail.data?.kind === "restore" || detail.data?.kind === "discover"
                    ? detail.data.status
                    : active(detail.data) && result?.state !== "succeeded"
                      ? detail.data.status
                      : result?.state || detail.data?.status || ""
                return (
                  <div key={location.id} className="space-y-2 rounded-md bg-muted/60 p-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="min-w-0 font-medium wrap-anywhere">{location.name}</span>
                      <StatusBadge
                        tone={jobTone(locationStatus)}
                        className="h-auto whitespace-normal py-0 leading-[18px]"
                      >
                        {detail.data?.kind === "restore" || detail.data?.kind === "discover"
                          ? jobStatusText(detail.data)
                          : active(detail.data) && result?.state !== "succeeded"
                            ? jobStatusText(detail.data)
                            : result
                              ? statusText(result.state)
                              : jobStatusText(detail.data!)}
                      </StatusBadge>
                    </div>
                    <div className="break-all text-xs text-muted-foreground">
                      {location.endpoint}
                      {location.bucket ? ` / ${location.bucket}` : ""}
                      {location.folderId
                        ? `${location.endpoint ? " / " : ""}${location.folderId}`
                        : ""}
                    </div>
                    {result?.object_key && (
                      <div className="break-all font-mono text-xs">{result.object_key}</div>
                    )}
                    {result?.index_state === "succeeded" && (
                      <div role="status" className="text-sm text-muted-foreground">
                        {uiText("云端恢复索引已验证")}
                      </div>
                    )}
                    {result?.index_state === "failed" && (
                      <div role="alert" className="text-sm text-destructive">
                        {uiText("密文已上传，但云端恢复索引发布失败；请独立保存报告")}
                      </div>
                    )}
                    {detail.data?.transfers?.[location.id] && (
                      <div role="status" className="text-sm text-muted-foreground">
                        {uiText("已确认传输 {0} / {1}", [
                          formatBytes(detail.data.transfers[location.id].bytes),
                          formatBytes(detail.data.transfers[location.id].total),
                        ])}
                        {detail.data.transfers[location.id].phase === "completed" && (
                          <div>{uiText("远端密文已回读校验")}</div>
                        )}
                        {detail.data.transfers[location.id].phase === "aborted" && (
                          <div>{uiText("未完成的上传会话已关闭")}</div>
                        )}
                        {detail.data.transfers[location.id].cleanupError && (
                          <div>{uiText("未完成的上传会话未能自动清理，请检查存储端")}</div>
                        )}
                      </div>
                    )}
                    {detail.data?.pruned?.[location.id] && (
                      <div role="status" className="text-sm text-muted-foreground">
                        {uiText(
                          detail.data.pruned[location.id].state === "deleted"
                            ? "此远端副本已按保留策略删除"
                            : detail.data.pruned[location.id].state === "missing"
                              ? "此远端副本不存在或不可访问"
                              : "此远端副本清理结果待确认，请勿视为可恢复备份"
                        )}
                      </div>
                    )}
                    {detail.data?.retention
                      ?.filter((item) => item.destinationId === location.id)
                      .map((item) => (
                        <div key={item.destinationId} role="status" className="text-sm">
                          {uiText("已清理旧备份 {0} 份", [item.deleted])}
                          {item.errorCode && (
                            <div className="mt-1 text-muted-foreground">
                              {uiText(
                                "旧备份清理未全部完成，请检查地点权限、校验和配置；新备份上传结果不受影响"
                              )}
                            </div>
                          )}
                        </div>
                      ))}
                    {result?.error_code && !active(detail.data) && (
                      <div className="text-sm text-destructive">
                        {resultError(result.error_code)}
                      </div>
                    )}
                  </div>
                )
              })}
              <div role="status" className="text-sm text-muted-foreground">
                {uiText(
                  detail.data.kind === "discover"
                    ? "云端发现只验证索引；列表不保证完整、最新或远端文件仍可恢复"
                    : detail.data.kind === "restore"
                      ? "恢复验证只写入隔离工作区；当前邮件未被覆盖，正式切换需要维护窗口和回滚准备"
                      : "远端上传不等于已完成解密恢复演练；请独立保存报告"
                )}
              </div>
              {detail.data.status === "cancelled" &&
                detail.data.kind !== "restore" &&
                detail.data.kind !== "discover" && (
                  <div role="status" className="text-sm text-muted-foreground">
                    {uiText("取消后应核对远端未完成内容；已成功的副本不会删除")}
                  </div>
                )}
              <React.Suspense fallback={<div role="status">{uiText("加载中...")}</div>}>
                {detail.data.kind === "discover"
                  ? detail.data.status === "succeeded" &&
                    detail.data.discovery?.ready && (
                      <BackupDiscoveryResults
                        key={`discovery-${detail.data.id}`}
                        userId={userId}
                        source={detail.data}
                        destinations={destinations}
                        revision={revision}
                        restoreAvailable={
                          capabilities.isSuccess && capabilities.data.restoreAvailable === true
                        }
                        capability={capabilities}
                        restoreMaxBytes={capabilities.data?.restoreMaxBytes || 0}
                        onRestored={showJob}
                      />
                    )
                  : detail.data.kind !== "restore" &&
                    (detail.data.status === "succeeded" || detail.data.status === "partial") && (
                      <BackupRestoreDialog
                        key={`restore-${detail.data.id}`}
                        source={detail.data}
                        destinations={destinations}
                        revision={revision}
                        available={
                          capabilities.isSuccess && capabilities.data.restoreAvailable === true
                        }
                        capability={capabilities}
                        maxBytes={capabilities.data?.restoreMaxBytes || 0}
                        onCreated={showJob}
                      />
                    )}
              </React.Suspense>
              {detail.data.kind === "discover" &&
                detail.data.locations.some((location) => location.type === "drive") && (
                  <div role="note" className="rounded-md bg-muted/60 p-3 text-sm">
                    {uiText(
                      "原 Google Drive 文件夹须对当前授权可见；更换 OAuth 客户端可能无法访问旧文件夹"
                    )}
                  </div>
                )}
            </div>
          )}
          {error && (
            <div role="alert" className="text-sm text-destructive">
              {uiText(error)}
            </div>
          )}
          <DialogFooter>
            <Button
              variant="outline"
              disabled={pending}
              onClick={() => {
                setDetailId("")
                setError("")
              }}
            >
              {uiText("关闭")}
            </Button>
            {detail.data && (
              <Button variant="outline" asChild>
                <a
                  href={`/api/admin/backups/jobs/${encodeURIComponent(detail.data.id)}?download=1`}
                  download
                >
                  <Download className="h-4 w-4" />
                  {uiText(
                    detail.data.kind === "discover"
                      ? "保存发现报告"
                      : detail.data.kind === "restore"
                        ? "保存恢复报告"
                        : "保存上传报告"
                  )}
                </a>
              </Button>
            )}
            {detail.data && active(detail.data) && (
              <Button
                variant="destructive"
                disabled={pending || !detail.isSuccess || detail.data.cancelRequested}
                onClick={() => {
                  if (detail.data) void updateJob(detail.data, "cancel")
                }}
              >
                {uiText(
                  detail.data.cancelRequested
                    ? "正在取消..."
                    : detail.data.kind === "discover"
                      ? "取消云端发现"
                      : detail.data.kind === "restore"
                        ? "取消恢复验证"
                        : detail.data.kind === "snapshot"
                          ? "取消备份"
                          : "取消上传"
                )}
              </Button>
            )}
            {detail.data?.canResume && (
              <Button
                disabled={pending || !canUpload || !detail.isSuccess}
                onClick={() => {
                  if (detail.data) void updateJob(detail.data, "resume")
                }}
              >
                {uiText(pending ? "处理中..." : "继续上传")}
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </section>
  )
})
