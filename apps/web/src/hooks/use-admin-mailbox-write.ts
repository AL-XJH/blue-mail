import { adminApi } from "@/lib/admin-api"
import { useQueryClient, type QueryClient } from "@tanstack/react-query"
import { toast } from "@/hooks/use-toast"
import { useCredentialMutation } from "@/hooks/use-credential-mutation"
import { invalidateAdmin } from "@/lib/admin-cache"
import type { AdminUser, Domain, ListResponse, Mailbox, User } from "@/lib/api-types"
import { authSessionGeneration } from "@/lib/auth-session"
import { uiText } from "@/lib/language"
import { hasPermission } from "@/lib/permissions"
import { invalidateExternalImapAccounts, resetMailAfterBulkWrite } from "@/lib/profile-cache"
import { refreshAfterWrite } from "@/lib/query-cache"
import { ApiError, errorMessage } from "@/lib/ui-errors"

export const mailboxWriteKey = ["admin-mailbox-write"]
const directory = ["admin", "mailboxes"]
export type MailboxOwner = Pick<AdminUser, "id" | "email">
export type MailboxEdit = Omit<Parameters<typeof adminApi.updateMailbox>[1], "userId">
type Impact = Awaited<ReturnType<typeof adminApi.mailboxTransferImpact>>
type MailboxChange =
  | {
      kind: "create"
      domain: Domain
      owner: MailboxOwner
      localPart: string
      displayName: string
      quotaMb: number
    }
  | { kind: "update"; mailbox: Mailbox; patch: MailboxEdit; owner?: never }
  | { kind: "update"; mailbox: Mailbox; patch: MailboxEdit; owner: MailboxOwner; impact: Impact }
  | { kind: "delete"; mailbox: Mailbox; password: string }

function currentRows<T>(qc: QueryClient, key: string[]) {
  const state = qc.getQueryState<ListResponse<T>>(key)
  return state?.status === "success" && !state.isInvalidated && state.fetchStatus === "idle"
    ? state.data?.items
    : undefined
}

// 列表按地址排序。插入其他邮箱会使同一行得到新对象，只比较操作依赖的字段。
export function mailboxUnchanged(items: Mailbox[] | undefined, mailbox: Mailbox) {
  const row = items?.find((item) => item.id === mailbox.id)
  return (
    row?.address === mailbox.address &&
    row.userId === mailbox.userId &&
    row.userEmail === mailbox.userEmail &&
    row.status === mailbox.status &&
    row.displayName === mailbox.displayName &&
    row.quotaMb === mailbox.quotaMb &&
    row.domainId === mailbox.domainId &&
    row.createdAt === mailbox.createdAt
  )
}

function checkChange(qc: QueryClient, change: MailboxChange, generation: number) {
  if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
  const identity = qc.getQueryState<{ user: User }>(["me"])
  const actor = identity?.status === "success" ? identity.data?.user : undefined
  if (
    !hasPermission(actor, `admin.mailboxes.${change.kind}`) ||
    (change.kind === "update" && change.owner && actor?.role !== "admin")
  )
    throw new ApiError(403, "forbidden")
  if (
    change.kind !== "create" &&
    !mailboxUnchanged(currentRows<Mailbox>(qc, directory), change.mailbox)
  )
    throw new ApiError(409, "邮箱已变化，请刷新后重新核对")
  if (
    change.kind === "create" &&
    !currentRows<Domain>(qc, ["admin", "domains"])?.includes(change.domain)
  )
    throw new ApiError(409, "域名已变化，请刷新后重新核对")
  if (change.kind !== "delete" && change.owner) {
    const owner = change.owner
    const user = currentRows<AdminUser>(qc, ["admin", "users"])?.find(
      (item) => item.id === owner.id
    )
    if (user?.disabled !== false || user.email !== owner.email)
      throw new ApiError(409, "所属用户已变化，请重新选择")
  }
}

function refreshMailbox(qc: QueryClient, change: MailboxChange) {
  if (change.kind === "delete" || (change.kind === "update" && change.owner)) {
    const { id } = change.mailbox
    // 已转移或删除的邮箱不能在返回收件箱时继续展示旧邮件或排期。
    resetMailAfterBulkWrite(qc, id)
    void qc.resetQueries({ queryKey: ["scheduled-sends", id] })
    void qc.resetQueries({ queryKey: ["mailbox-shares"] })
    void qc.resetQueries({ queryKey: ["mailboxes"] })
    invalidateExternalImapAccounts(qc)
  } else if (change.kind === "update" && change.patch.quotaMb !== undefined) {
    // 容量上限来自统计响应，目录回执不会替换已缓存的统计。
    void refreshAfterWrite(qc, ["mail-stats", change.mailbox.id])
    void refreshAfterWrite(qc, ["mail-stats-full", change.mailbox.id])
  }
  void refreshAfterWrite(qc, ["domain-collection-targets"])
  invalidateAdmin(qc)
}

export function useAdminMailboxWrite(onSuccess: () => void, onError?: () => void) {
  const qc = useQueryClient()
  const generation = authSessionGeneration()
  const write = useCredentialMutation({
    mutationKey: mailboxWriteKey,
    mutationFn: async ({ change, generation }: { change: MailboxChange; generation: number }) => {
      checkChange(qc, change, generation)
      if (change.kind === "create") {
        const { domain, owner, localPart, displayName, quotaMb } = change
        return adminApi.createMailbox({
          domainId: domain.id,
          userId: owner.id,
          localPart,
          displayName,
          quotaMb,
        })
      }
      // 影响统计不含原归属；确认不可逆操作时重新读取列表，核对用户实际审阅的那一行。
      if (change.kind === "delete" || change.owner) {
        // 独立读取，避免列表取消或回滚缓存影响确认结果。
        const [fresh, current] = await Promise.all([
          adminApi.mailboxes(),
          change.kind === "update" ? adminApi.mailboxTransferImpact(change.mailbox.id) : undefined,
        ]).catch(() => {
          throw new ApiError(409, "未能核对最新邮箱信息，操作未提交，请刷新后重试")
        })
        if (!mailboxUnchanged(fresh.items, change.mailbox))
          throw new ApiError(409, "邮箱已变化，请刷新后重新核对")
        if (
          change.kind === "update" &&
          (!current ||
            current.activeShares !== change.impact.activeShares ||
            current.scheduledSends !== change.impact.scheduledSends ||
            current.externalAccounts !== change.impact.externalAccounts ||
            current.importedMessages !== change.impact.importedMessages)
        )
          throw new ApiError(409, "转移影响范围已变化，请重新核对")
        checkChange(qc, change, generation)
      }
      const { mailbox } = change
      if (change.kind === "delete") return adminApi.deleteMailbox(mailbox.id, change.password)
      const saved = await adminApi.updateMailbox(
        mailbox.id,
        change.owner ? { ...change.patch, userId: change.owner.id } : change.patch
      )
      if (
        saved.userId !== (change.owner?.id ?? mailbox.userId) ||
        saved.address !== mailbox.address
      )
        throw new ApiError(0, "邮箱归属或地址已变化，请刷新后核对")
      return saved
    },
    onSuccess: (_, { change, generation }) => {
      if (generation !== authSessionGeneration()) return
      refreshMailbox(qc, change)
      onSuccess()
      toast({
        title: uiText(
          change.kind === "delete"
            ? "邮箱已删除"
            : change.kind === "create"
              ? "邮箱已创建"
              : "邮箱已更新"
        ),
      })
    },
    onError: (error, { change, generation }) => {
      if (generation !== authSessionGeneration()) return
      onError?.()
      const status = error instanceof ApiError ? error.status : 0
      const uncertain = status === 0 || status === 408 || status >= 500
      if (uncertain || status === 404) refreshMailbox(qc, change)
      else if (status === 403 || status === 409) invalidateAdmin(qc)
      toast({
        title: uiText(uncertain ? "无法确认操作结果，请核对最新邮箱列表" : "操作失败"),
        description: errorMessage(error),
        variant: "destructive",
      })
    },
  })
  function submit(change: MailboxChange) {
    if (!qc.isMutating({ mutationKey: mailboxWriteKey })) write.mutate({ change, generation })
  }
  return { submit, isPending: write.isPending }
}
