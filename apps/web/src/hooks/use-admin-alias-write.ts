import { adminApi } from "@/lib/admin-api"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "@/hooks/use-toast"
import { aliasListState, domainListState, refreshAliases } from "@/lib/admin-cache"
import type { Alias, Domain, User } from "@/lib/api-types"
import { authSessionGeneration } from "@/lib/auth-session"
import { uiText } from "@/lib/language"
import { hasPermission } from "@/lib/permissions"
import { ApiError, errorMessage } from "@/lib/ui-errors"

export const aliasWriteKey = ["admin-alias-write"]
type Change =
  | { kind: "create"; domain: Domain; source: string; destination: string }
  | { kind: "toggle" | "delete"; alias: Alias }

export function reviewedAlias(items: Alias[] | undefined, alias: Alias) {
  return items?.find(
    (item) =>
      item.id === alias.id &&
      item.domainId === alias.domainId &&
      item.source === alias.source &&
      item.destination === alias.destination &&
      item.enabled === alias.enabled
  )
}

export function useAdminAliasWrite(onSuccess: () => void) {
  const qc = useQueryClient()
  const generation = authSessionGeneration()
  const write = useMutation({
    mutationKey: aliasWriteKey,
    networkMode: "always",
    retry: false,
    mutationFn: async ({ change, generation }: { change: Change; generation: number }) => {
      function checkAccess() {
        if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
        const identity = qc.getQueryState<{ user: User }>(["me"])
        const action = change.kind === "toggle" ? "update" : change.kind
        if (
          identity?.status !== "success" ||
          !hasPermission(identity.data?.user, `admin.aliases.${action}`)
        )
          throw new ApiError(403, "forbidden")
      }
      checkAccess()
      if (change.kind === "create") {
        const { domain, source, destination } = change
        const state = domainListState(qc)
        if (
          state?.status !== "success" ||
          state.fetchStatus !== "idle" ||
          state.isInvalidated ||
          !state.data?.items.some((item) => item.id === domain.id && item.name === domain.name)
        )
          throw new ApiError(409, "域名已变化，请重新核对")
        const result = await adminApi.createAlias({
          domainId: domain.id,
          source,
          destination,
          enabled: true,
        })
        if (!result.source.endsWith("@" + domain.name)) throw new ApiError(0, "响应内容格式错误")
        return undefined
      }
      const current = () => {
        const before = aliasListState(qc)
        const state = before.state
        const alias = reviewedAlias(state?.data?.items, change.alias)
        if (
          !alias ||
          state?.status !== "success" ||
          state.fetchStatus !== "idle" ||
          state.isInvalidated
        )
          throw new ApiError(409, "别名或投递目标已变化，请重新核对")
        return { before, alias }
      }
      let snapshot = current()
      // 启用未知目标会改变邮件投递；删除也不能依据缓存中已经过时的地址。
      if (change.kind === "delete" || !change.alias.enabled) {
        // 列表取消查询时可能恢复旧缓存。写前核对只接受独立请求的实际响应。
        const fresh = await adminApi.aliases().catch(() => {
          throw new ApiError(409, "无法核对别名，操作未提交，请刷新后重试")
        })
        checkAccess()
        if (!reviewedAlias(fresh.items, change.alias))
          throw new ApiError(409, "别名或投递目标已变化，请重新核对")
        snapshot = current()
        const cached = snapshot.before.state?.data
        if (
          cached?.nextCursor !== fresh.nextCursor ||
          cached?.totalCount !== fresh.totalCount ||
          cached?.items.length !== fresh.items.length ||
          cached.items.some((item, index) => {
            const actual = fresh.items[index]
            return (
              item.id !== actual.id ||
              item.domainId !== actual.domainId ||
              item.source !== actual.source ||
              item.destination !== actual.destination ||
              item.enabled !== actual.enabled ||
              item.createdAt !== actual.createdAt
            )
          })
        ) {
          // 完整目录已不同，撤掉可就地合并的基线，成功后沿用列表回查。
          snapshot = { ...snapshot, before: { ...snapshot.before, state: undefined } }
        }
      }
      const { alias } = snapshot
      if (change.kind === "delete")
        return {
          ...snapshot,
          kind: "delete" as const,
          result: await adminApi.deleteAlias(alias.id),
        }
      // 只提交状态，不能用旧地址覆盖并发修改。
      return {
        ...snapshot,
        kind: "toggle" as const,
        result: await adminApi.updateAlias(alias.id, { enabled: !alias.enabled }),
      }
    },
    onSuccess: (receipt, { generation }) => {
      if (generation !== authSessionGeneration()) return
      if (!refreshAliases(qc, receipt)) {
        toast({ title: uiText("无法确认别名投递目标，请核对最新列表"), variant: "destructive" })
        return
      }
      onSuccess()
      toast({
        title: uiText(
          !receipt ? "别名已创建" : receipt.kind === "delete" ? "别名已删除" : "别名已更新"
        ),
      })
    },
    onError: (error, { generation }) => {
      if (generation !== authSessionGeneration()) return
      const status = error instanceof ApiError ? error.status : 0
      const uncertain = !status || status === 408 || status >= 500
      if (uncertain || status === 404 || status === 409) refreshAliases(qc)
      toast({
        title: uiText(uncertain ? "无法确认操作结果，请核对最新别名列表" : "操作失败"),
        description: errorMessage(error),
        variant: "destructive",
      })
    },
  })
  function submit(change: Change) {
    if (!qc.isMutating({ mutationKey: aliasWriteKey })) write.mutate({ change, generation })
  }
  return { submit, isPending: write.isPending }
}
