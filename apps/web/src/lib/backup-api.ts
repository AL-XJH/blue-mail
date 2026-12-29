import { BULK_ACTION_TIMEOUT_MS, request } from "./api"
import { readMaintenanceStatus } from "./backup-maintenance"
import type { MaintenanceAttempt } from "./backup-maintenance-attempt"
import { readBackupJob } from "./backup-job"
import { ApiError } from "./ui-errors"
import type {
  BackupDestinationList,
  BackupDestinationPayload,
  BackupScheduleList,
  BackupSchedulePayload,
  BackupArtifact,
  BackupUploadJob,
  BackupDiscoveryPage,
  BackupMaintenancePlans,
  BackupMaintenanceStatus,
  BackupDriveClientConfiguration,
  BackupDriveClientPayload,
  BackupEncryptionConfiguration,
} from "./api-types"

// 配置写入、任务取消与删除只返回确认标志，空正文不能作为成功凭据。
async function confirmedBackupWrite(path: string, init: RequestInit & { timeoutMs?: number }) {
  const result = await request<{ ok: boolean }>(path, init)
  if (result?.ok !== true) throw new ApiError(0, "响应内容格式错误")
  return { ok: true }
}

export const backupApi = {
  backupDestinations: () => request<BackupDestinationList>("/api/admin/backups/destinations"),
  updateBackupRetention: (
    id: string,
    payload: { revision: string; keepLast: number; confirm: boolean }
  ) =>
    confirmedBackupWrite(`/api/admin/backups/destinations/${encodeURIComponent(id)}/retention`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  authorizeBackupDrive: (id: string, revision: string, signal?: AbortSignal) =>
    request<{ authorizationUrl: string }>(
      `/api/admin/backups/destinations/${encodeURIComponent(id)}/drive/authorize`,
      { signal, method: "POST", body: JSON.stringify({ revision }) }
    ),
  backupDriveClientConfiguration: () =>
    request<BackupDriveClientConfiguration>("/api/admin/backups/drive/client"),
  saveBackupDriveClientConfiguration: (payload: BackupDriveClientPayload) =>
    confirmedBackupWrite("/api/admin/backups/drive/client", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  backupSchedules: () => request<BackupScheduleList>("/api/admin/backups/schedules"),
  backupEncryptionConfiguration: () =>
    request<BackupEncryptionConfiguration>("/api/admin/backups/encryption"),
  saveBackupEncryptionConfiguration: (payload: {
    revision: string
    mode: "password"
    password?: string
    confirmPassword?: string
    currentPassword?: string
  }) =>
    confirmedBackupWrite("/api/admin/backups/encryption", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  updateBackupSchedule: (id: string, payload: BackupSchedulePayload) =>
    confirmedBackupWrite(`/api/admin/backups/destinations/${encodeURIComponent(id)}/schedule`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  backupCapabilities: () =>
    request<{
      onlineBackupAvailable: boolean
      restoreAvailable: boolean
      restoreMaxBytes: number
      discoveryAvailable: boolean
      driveOAuthAvailable: boolean
      recipient?: string
      reason?: string
    }>("/api/admin/backups/capabilities").then((data) => {
      if (
        !data ||
        ![
          data.onlineBackupAvailable,
          data.restoreAvailable,
          data.discoveryAvailable,
          data.driveOAuthAvailable,
        ].every((value) => typeof value === "boolean") ||
        !Number.isSafeInteger(data.restoreMaxBytes) ||
        data.restoreMaxBytes <= 0 ||
        (data.recipient !== undefined && typeof data.recipient !== "string") ||
        (data.onlineBackupAvailable && !data.recipient?.trim())
      )
        throw new ApiError(0, "响应内容格式错误")
      return data
    }),
  createBackupRestore: async (payload: {
    sourceJobId: string
    discoveryEntryId?: string
    destinationId: string
    expectedSHA256: string
    destinationsRevision: string
    requestId: string
    identity?: string
    encryptionMode?: "password" | "key"
    backupPassword?: string
    password: string
    twoFactorCode: string
    confirm: boolean
  }) =>
    readBackupJob(
      await request<BackupUploadJob>("/api/admin/backups/restores", {
        method: "POST",
        body: JSON.stringify(payload),
      }),
      {
        kind: "restore",
        destinationIds: [payload.destinationId],
        sourceJobId: payload.sourceJobId,
        discoveryEntryId: payload.discoveryEntryId,
        sha256: payload.expectedSHA256,
      }
    ),
  backupMaintenancePlans: async () => {
    const data = await request<BackupMaintenancePlans>("/api/admin/backups/maintenance/plans")
    if (
      typeof data?.available !== "boolean" ||
      !Array.isArray(data.items) ||
      data.items.length > 64 ||
      data.items.some(
        (plan) =>
          typeof plan?.id !== "string" ||
          !/^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(plan.id) ||
          typeof plan.templateSHA256 !== "string" ||
          !/^[a-f0-9]{64}$/.test(plan.templateSHA256) ||
          !["sqlite", "mysql", "postgres"].includes(plan.driver) ||
          typeof plan.queueQuarantine !== "boolean"
      ) ||
      new Set(data.items.map((plan) => plan.id)).size !== data.items.length
    )
      throw new ApiError(0, "响应内容格式错误")
    return data
  },
  createBackupMaintenance: async (
    payload: {
      sourceJobId: string
      planId: string
      templateSHA256: string
      requestId: string
      password: string
      twoFactorCode?: string
      confirm: boolean
    },
    attempt: MaintenanceAttempt
  ) =>
    readMaintenanceStatus(
      await request<BackupMaintenanceStatus>("/api/admin/backups/maintenance/requests", {
        method: "POST",
        body: JSON.stringify(payload),
      }),
      attempt
    ),
  backupMaintenanceStatus: async (attempt: MaintenanceAttempt) =>
    readMaintenanceStatus(
      await request<BackupMaintenanceStatus>(
        `/api/admin/backups/maintenance/requests/${encodeURIComponent(attempt.statusId)}`
      ),
      attempt
    ),
  createBackupDiscovery: async (payload: {
    destinationId: string
    destinationsRevision: string
    requestId: string
    sourceFolderId?: string
  }) =>
    readBackupJob(
      await request<BackupUploadJob>("/api/admin/backups/discoveries", {
        method: "POST",
        body: JSON.stringify(payload),
      }),
      {
        kind: "discover",
        destinationIds: [payload.destinationId],
        sourceFolderId: payload.sourceFolderId,
      }
    ),
  backupDiscoveryEntries: async (id: string, cursor = "", signal?: AbortSignal) => {
    const page = await request<BackupDiscoveryPage>(
      `/api/admin/backups/jobs/${encodeURIComponent(id)}/discovery${cursor ? `?cursor=${encodeURIComponent(cursor)}` : ""}`,
      { signal }
    )
    const invalid = () => new ApiError(0, "响应内容格式错误")
    if (
      !Array.isArray(page?.items) ||
      typeof page.nextCursor !== "string" ||
      (page.nextCursor !== "" &&
        (!page.nextCursor.trim() || !page.items.length || page.nextCursor === cursor))
    )
      throw invalid()
    const seen = new Set<string>()
    for (const entry of page.items) {
      if (
        typeof entry?.id !== "string" ||
        !/^bdi_[a-f0-9]{64}$/.test(entry.id) ||
        seen.has(entry.id) ||
        typeof entry.objectKey !== "string" ||
        !entry.objectKey.trim() ||
        typeof entry.originalDestinationId !== "string" ||
        !entry.originalDestinationId.trim() ||
        typeof entry.sha256 !== "string" ||
        !/^[a-f0-9]{64}$/i.test(entry.sha256) ||
        !Number.isSafeInteger(entry.bytes) ||
        entry.bytes <= 0 ||
        typeof entry.completedAt !== "string" ||
        !Number.isFinite(Date.parse(entry.completedAt))
      )
        throw invalid()
      seen.add(entry.id)
    }
    return page
  },
  createBackupSnapshot: async (payload: {
    destinationIds: string[]
    requestId: string
    destinationsRevision: string
    expectedRecipient: string
  }) =>
    readBackupJob(
      await request<BackupUploadJob>("/api/admin/backups/snapshots", {
        method: "POST",
        body: JSON.stringify(payload),
      }),
      {
        kind: "snapshot",
        destinationIds: payload.destinationIds,
        recipient: payload.expectedRecipient,
      }
    ),
  backupArtifacts: (signal?: AbortSignal) =>
    request<{ available: boolean; items: BackupArtifact[]; maxBytes: number }>(
      "/api/admin/backups/artifacts",
      { signal }
    ),
  backupUploadJobs: async (cursor = "", signal?: AbortSignal) => {
    const page = await request<{ items: BackupUploadJob[]; nextCursor: string }>(
      `/api/admin/backups/jobs${cursor ? `?cursor=${encodeURIComponent(cursor)}` : ""}`,
      { signal }
    )
    if (
      !Array.isArray(page?.items) ||
      typeof page.nextCursor !== "string" ||
      (cursor && page.nextCursor === cursor)
    )
      throw new ApiError(0, "响应内容格式错误")
    const seen = new Set<string>()
    for (const item of page.items) {
      readBackupJob(item)
      if (seen.has(item.id)) throw new ApiError(0, "响应内容格式错误")
      seen.add(item.id)
    }
    return page
  },
  backupUploadJob: async (id: string, signal?: AbortSignal) =>
    readBackupJob(
      await request<BackupUploadJob>(`/api/admin/backups/jobs/${encodeURIComponent(id)}`, {
        signal,
      }),
      id
    ),
  createBackupUpload: async (payload: {
    artifactId: string
    destinationIds: string[]
    requestId: string
    destinationsRevision: string
  }) =>
    readBackupJob(
      await request<BackupUploadJob>("/api/admin/backups/jobs", {
        method: "POST",
        body: JSON.stringify(payload),
      }),
      { kind: "upload", destinationIds: payload.destinationIds, artifactId: payload.artifactId }
    ),
  cancelBackupUpload: (id: string) =>
    confirmedBackupWrite(`/api/admin/backups/jobs/${encodeURIComponent(id)}/cancel`, {
      method: "POST",
    }),
  resumeBackupUpload: async (id: string, destinationsRevision: string) =>
    readBackupJob(
      await request<BackupUploadJob>(`/api/admin/backups/jobs/${encodeURIComponent(id)}/resume`, {
        method: "POST",
        body: JSON.stringify({ destinationsRevision }),
      }),
      id
    ),
  deleteBackupUpload: (id: string) =>
    confirmedBackupWrite(`/api/admin/backups/jobs/${encodeURIComponent(id)}`, {
      // 删除前会逐个校验远端副本，按批量操作等待。
      timeoutMs: BULK_ACTION_TIMEOUT_MS,
      method: "DELETE",
    }),
  createBackupDestination: (payload: BackupDestinationPayload) =>
    confirmedBackupWrite("/api/admin/backups/destinations", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  updateBackupDestination: (id: string, payload: BackupDestinationPayload) =>
    confirmedBackupWrite(`/api/admin/backups/destinations/${encodeURIComponent(id)}`, {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  deleteBackupDestination: (id: string, revision: string) =>
    confirmedBackupWrite(`/api/admin/backups/destinations/${encodeURIComponent(id)}`, {
      method: "DELETE",
      body: JSON.stringify({ revision }),
    }),
}
