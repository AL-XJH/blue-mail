import type { ExternalImapAccount } from "./api-types"

// 外部视图可以从任意侧栏邮箱进入。清空接口按账号绑定的自有邮箱核对镜像目录。
export function externalFolderClearPayload(
  account: Pick<ExternalImapAccount, "id" | "mailboxId" | "storageMode"> | undefined,
  owned: readonly { id: string }[],
  remoteFolder: string
) {
  if (
    account?.storageMode !== "local" ||
    !account.id.trim() ||
    !account.mailboxId?.trim() ||
    !owned.some((item) => item.id === account.mailboxId) ||
    !remoteFolder.trim()
  )
    return null
  return { mailboxId: account.mailboxId, externalAccountId: account.id, remoteFolder }
}

// 请求中断时只知道已确认的数量。本轮可能已经在服务端执行，不能用上轮
// remaining 猜失败数，也不能自动重试永久删除。
export class FolderBatchError extends Error {
  readonly completed: number
  constructor(completed: number, cause: unknown) {
    super("Folder batch interrupted", { cause })
    this.completed = completed
  }
}

function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0
}

export async function runFolderBatches(
  action: "clear" | "read",
  request: () => Promise<unknown>,
  limit: number
) {
  let count = 0
  let remaining = 0
  for (let attempt = 0; attempt < limit; attempt++) {
    try {
      const response = await request()
      const result =
        response && typeof response === "object" ? (response as Record<string, unknown>) : null
      const changed = result?.[action === "clear" ? "cleared" : "updated"]
      // 清空必须明确成功。全部已读的正常响应只有 updated 和 remaining。
      if (
        !result ||
        ((action === "clear" || "ok" in result) && result.ok !== true) ||
        !isCount(changed) ||
        !isCount(result.remaining) ||
        !Number.isSafeInteger(count + changed)
      ) {
        throw new Error("文件夹操作返回了无效结果")
      }
      count += changed
      remaining = result.remaining
      if (!remaining || !changed) break
    } catch (cause) {
      throw new FolderBatchError(count, cause)
    }
  }
  return { count, remaining }
}
