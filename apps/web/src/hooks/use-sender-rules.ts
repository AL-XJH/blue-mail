import { useIsMutating, useMutation, useQueryClient, type QueryClient } from "@tanstack/react-query"
import { toast } from "@/hooks/use-toast"
import { api, type BlockedSender, type ListResponse } from "@/lib/api"
import { authSessionGeneration } from "@/lib/auth-session"
import { uiText } from "@/lib/language"
import { writeSenderRule } from "@/lib/profile-cache"
import { refreshAfterWrite } from "@/lib/query-cache"
import {
  hasReviewedSenderRule,
  indexSenderRules,
  planSenderRule,
  sameSenderRulePlan,
  type SenderRulePlan,
} from "@/lib/sender-rule-change"
import { ApiError, errorMessage } from "@/lib/ui-errors"

type SenderChange = { allow: boolean } & ({ plan: SenderRulePlan } | { item: BlockedSender })
const writes = { mutationKey: ["sender-rules"] }
const listKey = (allow: boolean) => (allow ? "allowed-senders" : "blocked-senders")

function readList(client: QueryClient, allow: boolean) {
  const state = client.getQueryState<ListResponse<BlockedSender>>([listKey(allow)])
  if (
    !state ||
    state.fetchStatus !== "idle" ||
    state.status === "pending" ||
    (state.status === "success" && state.isInvalidated)
  ) {
    throw new ApiError(409, "名单已变化，请重新核对。")
  }
  return { rows: state.data?.items ?? [], failed: state.status === "error" }
}

// 邮件页也会修改白名单。在 mutation 真正执行时重新检查两份名单，
// 避免用渲染时的旧确认覆盖新备注或移除刚出现的全局规则。
function applyChange(client: QueryClient, change: SenderChange, generation: number) {
  if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
  const { allow } = change
  const list = listKey(allow)
  const current = readList(client, allow)
  if ("item" in change) {
    const { item } = change
    if (current.failed || !hasReviewedSenderRule(item, current.rows))
      throw new ApiError(409, "名单已变化，请重新核对。")
    return writeSenderRule(client, list, async () => {
      const remove = allow ? api.deleteAllowedSender : api.deleteBlockedSender
      await remove(item.id)
      return item.id
    })
  }
  const { plan } = change
  const opposite = readList(client, !allow)
  const latest = planSenderRule(
    plan.input,
    indexSenderRules(current.rows),
    indexSenderRules(opposite.rows),
    current.failed || opposite.failed
  )
  if (!sameSenderRulePlan(plan, latest) || latest.unchanged)
    throw new ApiError(409, "名单已变化，请重新核对。")
  const save = allow ? api.createAllowedSender : api.createBlockedSender
  return writeSenderRule(client, list, () => save(plan.input))
}

export function useSenderRules() {
  const client = useQueryClient()
  const generation = authSessionGeneration()
  const pending = useIsMutating(writes) > 0
  const mutation = useMutation({
    ...writes,
    networkMode: "always",
    retry: false,
    gcTime: 0,
    mutationFn: async ({ change, session }: { change: SenderChange; session: number }) =>
      applyChange(client, change, session),
    onSuccess: (result, { change, session }) => {
      if (session !== authSessionGeneration()) return
      const { allow } = change
      if (typeof result === "string") {
        toast({ title: uiText(allow ? "白名单已移除" : "拦截规则已删除") })
        return
      }
      toast({
        title: uiText(allow ? "白名单规则已保存" : "拦截规则已保存"),
        description: result.removedOpposite
          ? uiText(
              allow
                ? "该地址原在拦截列表中，已自动移出拦截列表"
                : "该地址原在白名单中，已自动移出白名单"
            )
          : undefined,
      })
      // 另一端可能抢先删除了冲突规则，此时服务端不会返回 removedOpposite。
      if (
        result.removedOpposite ||
        ("plan" in change &&
          (change.plan.opposite || change.plan.globalOpposite || change.plan.uncertain))
      )
        return refreshAfterWrite(client, [listKey(!allow)])
    },
    onError: (error, { change, session }) => {
      if (session !== authSessionGeneration()) return
      const status = error instanceof ApiError ? error.status : 0
      const uncertain = status === 0 || status === 408 || status >= 500
      toast({
        title: uiText(
          uncertain
            ? "无法确认操作结果，请核对最新名单"
            : "item" in change
              ? "删除失败"
              : "保存失败"
        ),
        description: errorMessage(error),
        variant: "destructive",
      })
      if (uncertain || status === 404 || status === 409) {
        const refresh = refreshAfterWrite(client, [listKey(change.allow)])
        if ("item" in change) return refresh
        return Promise.all([refresh, refreshAfterWrite(client, [listKey(!change.allow)])])
      }
    },
  })
  async function submit(change: SenderChange) {
    // 两张表单在 React 提交 disabled 属性之前也不能同时写入。
    if (generation !== authSessionGeneration() || client.isMutating(writes)) return false
    try {
      await mutation.mutateAsync({ change, session: generation })
      return generation === authSessionGeneration()
    } catch {
      return false
    }
  }
  return { pending, submit }
}
