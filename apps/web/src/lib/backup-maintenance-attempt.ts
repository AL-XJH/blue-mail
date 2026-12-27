export type MaintenanceAttempt = {
  requestId: string
  statusId: string
  sourceJobId: string
  planId: string
}
function pendingStorageKey(userId: string) {
  return `blue-mail:backup-maintenance-request:${userId}`
}

export function savedAttempt(userId: string): MaintenanceAttempt | null {
  try {
    const value = JSON.parse(window.sessionStorage.getItem(pendingStorageKey(userId)) || "null")
    if (
      value &&
      /^[a-f0-9]{32}$/.test(value.statusId) &&
      /^[A-Za-z0-9_-]{16,80}$/.test(value.requestId) &&
      typeof value.sourceJobId === "string" &&
      value.sourceJobId.length <= 128 &&
      /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(value.planId)
    )
      return {
        requestId: value.requestId,
        statusId: value.statusId,
        sourceJobId: value.sourceJobId,
        planId: value.planId,
      }
  } catch {
    // A blocked or invalid storage entry must not prevent status queries in memory.
  }
  return null
}

export function saveAttempt(userId: string, attempt: MaintenanceAttempt) {
  try {
    window.sessionStorage.setItem(pendingStorageKey(userId), JSON.stringify(attempt))
  } catch {
    // Keep tracking in memory if storage is unavailable. Never persist credentials.
  }
}

export function forgetAttempt(userId: string, requestId: string) {
  try {
    if (savedAttempt(userId)?.requestId === requestId) {
      window.sessionStorage.removeItem(pendingStorageKey(userId))
    }
  } catch {
    // Storage can be disabled while an attempt is in flight.
  }
}
