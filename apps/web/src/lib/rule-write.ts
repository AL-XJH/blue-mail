import type { QueryClient } from "@tanstack/react-query"
import type { api } from "./api"
import { authSessionGeneration } from "./auth-session"
import { resetMailAfterBulkWrite } from "./profile-cache"
import { refreshAfterWrite } from "./query-cache"
import { ApiError } from "./ui-errors"

export function ruleWriteUnconfirmed(error: Error) {
  return (
    !(error instanceof ApiError) ||
    error.status === 0 ||
    error.status === 408 ||
    error.status >= 500
  )
}

// 创建先插入规则、处理已有邮件，最后才回读。超时或回执异常时只回查，不重放写入。
export function ruleWriteOptions<T extends Parameters<typeof api.createRule>[0] | string, R>(
  client: QueryClient,
  mutationFn: (input: T) => Promise<R>
) {
  return {
    mutationKey: ["profile-rule"],
    mutationFn,
    networkMode: "always" as const,
    retry: false,
    onMutate: authSessionGeneration,
    onSettled(_result: R | undefined, error: Error | null, input: T, generation?: number) {
      if (generation !== authSessionGeneration()) return
      const mayHaveWritten = !error || ruleWriteUnconfirmed(error)
      if (mayHaveWritten && typeof input !== "string" && input.enabled && input.applyToExisting) {
        const mailboxId = input.mailboxId.trim()
        resetMailAfterBulkWrite(client, mailboxId === "all" ? "" : mailboxId)
      }
      if (
        mayHaveWritten ||
        (error instanceof ApiError && (error.status === 404 || error.status === 409))
      ) {
        return refreshAfterWrite(client, ["rules"])
      }
    },
  }
}
