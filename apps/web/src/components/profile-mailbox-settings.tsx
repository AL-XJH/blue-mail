import type { ComponentProps } from "react"
import { useIsMutating, useMutation, useMutationState, useQueryClient } from "@tanstack/react-query"
import { MailboxManagement } from "@/components/profile-mailboxes"
import { useCredentialMutation } from "@/hooks/use-credential-mutation"
import { toast } from "@/hooks/use-toast"
import { api, type ExternalImapAccount, type ExternalImapAccountPayload } from "@/lib/api"
import { authSessionGeneration } from "@/lib/auth-session"
import { uiMessage, uiText } from "@/lib/language"
import { invalidateExternalImapAccounts, refreshExternalImap } from "@/lib/profile-cache"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import {
  externalAccountWriteKey,
  externalFolderWriteKey,
  externalConnectionChanged,
  externalTargetReady,
} from "@/lib/external-account"
import { removeCachedExternalAccount } from "@/lib/mail-message-cache"

type MailboxSettingsProps = Omit<
  ComponentProps<typeof MailboxManagement>,
  | "externalPending"
  | "externalTestingId"
  | "externalSyncingId"
  | "onCreateExternal"
  | "onUpdateExternal"
  | "onDeleteExternal"
  | "onTestExternal"
  | "onSyncExternal"
>

// 账号列表仍由路由与分块并行加载。只在进入邮箱管理时加载写入和邮件缓存清理逻辑。
export default function MailboxSettings(props: MailboxSettingsProps) {
  const qc = useQueryClient()
  const externalWrites = {
    mutationKey: externalAccountWriteKey,
    networkMode: "always" as const,
    retry: false,
    onMutate: authSessionGeneration,
  }
  // 切走再返回时原来的 mutation observer 已卸载。按共享写入键恢复锁和测试、同步进度，
  // 不订阅创建或修改账号时提交的凭据。
  const pendingAccounts = useMutationState({
    filters: { mutationKey: externalAccountWriteKey, status: "pending" },
    select: (mutation) => {
      const action = mutation.options.mutationKey?.at(-1)
      if (action !== "sync" && action !== "test") return null
      const id = mutation.state.variables
      return typeof id === "string" ? { action, id } : null
    },
  })
  const progress = pendingAccounts[0]
  const folderPending = useIsMutating({ mutationKey: externalFolderWriteKey }) > 0
  function canWriteExternal(account?: ExternalImapAccount) {
    if (qc.isMutating(externalWrites) || qc.isMutating({ mutationKey: externalFolderWriteKey }))
      return false
    if (account && !externalTargetReady(qc, account)) {
      toast({ title: uiText("邮箱配置已变化，请关闭窗口重新打开后重试"), variant: "destructive" })
      return false
    }
    return true
  }
  function reconcileExternalWrite(
    error: Error | null,
    account?: ExternalImapAccount,
    payload?: ExternalImapAccountPayload
  ) {
    const uncertain =
      error &&
      (!(error instanceof ApiError) || [0, 408].includes(error.status) || error.status >= 500)
    // 写入和回读不是一个原子操作。即使没有收到成功回执，旧镜像也可能已删除。
    if (!error || uncertain || (error instanceof ApiError && error.status === 404)) {
      if (account) {
        if (!error && !payload) removeCachedExternalAccount(qc, account.id)
        const resetMirror =
          account.storageMode === "local" &&
          (!payload ||
            externalConnectionChanged(account, payload) ||
            (error instanceof ApiError && error.status === 404))
        refreshExternalImap(qc, account.id, "replace", resetMirror ? account.mailboxId : undefined)
      } else invalidateExternalImapAccounts(qc)
    }
    if (error)
      toast({
        title: uiText(uncertain ? "无法确认操作结果，请核对最新名单" : "操作失败"),
        description: errorMessage(error),
        variant: "destructive",
      })
  }
  const createExternalImap = useCredentialMutation({
    ...externalWrites,
    mutationFn: api.createExternalImapAccount,
    onSettled: (_, error, _payload, generation) => {
      if (generation !== authSessionGeneration()) return
      reconcileExternalWrite(error)
      if (!error) toast({ title: uiText("外部 IMAP 已保存") })
    },
  })
  const updateExternalImap = useCredentialMutation({
    ...externalWrites,
    mutationFn: ({
      account,
      payload,
    }: {
      account: ExternalImapAccount
      payload: ExternalImapAccountPayload
    }) => api.updateExternalImapAccount(account.id, payload),
    onSettled: (_, error, { account, payload }, generation) => {
      if (generation !== authSessionGeneration()) return
      reconcileExternalWrite(error, account, payload)
      if (!error) toast({ title: uiText("外部 IMAP 已更新") })
    },
  })
  const deleteExternalImap = useMutation({
    ...externalWrites,
    mutationFn: (account: ExternalImapAccount) => api.deleteExternalImapAccount(account.id),
    onSettled: (_, error, account, generation) => {
      if (generation !== authSessionGeneration()) return
      reconcileExternalWrite(error, account)
      if (!error) toast({ title: uiText("外部 IMAP 已删除") })
    },
  })
  const testExternalImap = useMutation({
    ...externalWrites,
    mutationKey: [...externalAccountWriteKey, "test"],
    mutationFn: api.testExternalImapAccount,
    // 测试会写入连接状态，成功时还会更新远端文件夹快照。
    onSettled: (result, error, id, generation) => {
      if (generation !== authSessionGeneration()) return
      refreshExternalImap(qc, id, "test")
      if (result) toast({ title: uiMessage("连接成功，发现 {0} 个文件夹", [result.folders]) })
      else
        toast({
          title: uiText("连接失败"),
          description: errorMessage(error),
          variant: "destructive",
        })
    },
  })
  const syncExternalImap = useMutation({
    ...externalWrites,
    mutationKey: [...externalAccountWriteKey, "sync"],
    mutationFn: api.syncExternalImapAccount,
    // 部分文件夹导入后仍可能收到 400，失败也要更新状态和已导入的邮件。
    onSettled: (run, error, id, generation) => {
      if (generation !== authSessionGeneration()) return
      refreshExternalImap(qc, id, "sync")
      if (run)
        toast({ title: uiMessage("同步完成：导入 {0}，跳过 {1}", [run.imported, run.skipped]) })
      else
        toast({
          title: uiText("同步失败"),
          description: errorMessage(error),
          variant: "destructive",
        })
    },
  })
  return (
    <MailboxManagement
      {...props}
      externalPending={pendingAccounts.length > 0 || folderPending}
      externalTestingId={progress?.action === "test" ? progress.id : ""}
      externalSyncingId={progress?.action === "sync" ? progress.id : ""}
      onCreateExternal={async (payload) => {
        if (!canWriteExternal()) return false
        try {
          await createExternalImap.mutateAsync(payload)
          return true
        } catch {
          return false
        }
      }}
      onUpdateExternal={async (account, payload) => {
        if (!canWriteExternal(account)) return false
        try {
          await updateExternalImap.mutateAsync({ account, payload })
          return true
        } catch {
          return false
        }
      }}
      onDeleteExternal={(account) => {
        if (!canWriteExternal(account)) return false
        deleteExternalImap.mutate(account)
        return true
      }}
      onTestExternal={(account) => {
        if (canWriteExternal(account)) testExternalImap.mutate(account.id)
      }}
      onSyncExternal={(account) => {
        if (canWriteExternal(account)) syncExternalImap.mutate(account.id)
      }}
    />
  )
}
