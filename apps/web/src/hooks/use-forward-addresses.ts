import { useQueryClient, type MutationKey, type UseQueryResult } from "@tanstack/react-query"
import { useCredentialMutation } from "@/hooks/use-credential-mutation"
import { toast } from "@/hooks/use-toast"
import { api, type ForwardAddress, type ListResponse } from "@/lib/api"
import { authSessionGeneration } from "@/lib/auth-session"
import { uiText } from "@/lib/language"
import { clearQueryCacheSnapshot } from "@/lib/query-cache"
import { ruleWriteUnconfirmed } from "@/lib/rule-write"
import { ApiError, errorMessage } from "@/lib/ui-errors"

const queryKey = ["forward-addresses"]
type Review = { generation: number; list: ListResponse<ForwardAddress> }

// 地址 ID 由邮箱决定，重发、删除再添加都可能沿用它。
function sameChallenge(a?: ForwardAddress, b?: ForwardAddress) {
  if (!a || !b) return a === b
  return (
    a.id === b.id &&
    a.email === b.email &&
    a.createdAt === b.createdAt &&
    a.verified === b.verified &&
    a.verifiedAt === b.verifiedAt &&
    a.expiresAt === b.expiresAt
  )
}

class StaleReview extends Error {}

export function useForwardAddresses(
  directory: UseQueryResult<ListResponse<ForwardAddress>> | undefined,
  ruleKey: MutationKey
) {
  const client = useQueryClient()
  // 规则引用已验证地址。与规则共用写入锁，切换页面后仍然有效。
  const writes = { mutationKey: [...ruleKey, "forward-address"] }
  const generation = authSessionGeneration()
  function review() {
    if (
      !directory ||
      generation !== authSessionGeneration() ||
      client.isMutating({ mutationKey: ruleKey }) ||
      !directory.data
    )
      return
    return { generation, list: directory.data }
  }
  function checkReview({ generation, list }: Review) {
    const state = client.getQueryState(queryKey)
    if (
      generation !== authSessionGeneration() ||
      state?.status !== "success" ||
      state.fetchStatus !== "idle" ||
      state.isInvalidated ||
      state.data !== list
    )
      throw new StaleReview("转发邮箱已变化，请重新核对。")
  }
  function saved(change: ForwardAddress | string, title: string, { generation, list }: Review) {
    if (generation !== authSessionGeneration()) return
    // 列表回查可能失败。先撤销旧读取并合入已确认的结果，避免恢复旧验证码或已移除的地址。
    void client.cancelQueries({ queryKey })
    const id = typeof change === "string" ? change : change.id
    const reviewed = list.items.find((item) => item.id === id)
    const merged = client.setQueryData<ListResponse<ForwardAddress>>(queryKey, (previous) => {
      if (!previous) return
      const items = previous.items.slice()
      const index = items.findIndex((item) => item.id === id)
      // 在途回执只可更新原挑战，不能复活已删除的地址或清除更新的验证记录。
      if (!sameChallenge(reviewed, items[index])) return
      if (typeof change === "string") {
        if (index >= 0) items.splice(index, 1)
      } else if (index >= 0) items[index] = change
      else items.push(change)
      return { items }
    })
    clearQueryCacheSnapshot()
    if (merged) toast({ title: uiText(title) })
    return client.invalidateQueries({ queryKey })
  }
  function failed(error: Error, title: string, { generation }: Review) {
    if (generation !== authSessionGeneration()) return
    if (error instanceof StaleReview) {
      toast({ title: uiText(error.message), variant: "destructive" })
      return
    }
    const uncertain = ruleWriteUnconfirmed(error)
    toast({
      title: uiText(uncertain ? "无法确认操作结果，请核对最新转发邮箱" : title),
      description: errorMessage(error),
      variant: "destructive",
    })
    if (uncertain || (error instanceof ApiError && [404, 409].includes(error.status))) {
      clearQueryCacheSnapshot()
      return client.resetQueries({ queryKey })
    }
  }
  const request = useCredentialMutation({
    ...writes,
    mutationFn: (input: Review & { email: string }) => {
      checkReview(input)
      return api.requestForwardAddressVerification(input.email)
    },
    onSuccess: (item, input) => saved(item, item.verified ? "邮箱已验证" : "验证码已发送", input),
    onError: (error, input) => failed(error, "发送失败", input),
  })
  const verify = useCredentialMutation({
    ...writes,
    mutationFn: (input: Review & { id: string; code: string; email: string }) => {
      checkReview(input)
      return api.verifyForwardAddress(input.id, input.code, input.email)
    },
    onSuccess: (item, input) => saved(item, "转发邮箱验证成功", input),
    onError: (error, input) => failed(error, "验证失败", input),
  })
  const remove = useCredentialMutation({
    ...writes,
    mutationFn: (input: Review & { id: string }) => {
      checkReview(input)
      return api.deleteForwardAddress(input.id)
    },
    onSuccess: (_, input) => saved(input.id, "转发邮箱已移除", input),
    onError: (error, input) => failed(error, "移除失败", input),
  })
  return {
    forwardAddresses: directory ? directory.data?.items || [] : undefined,
    forwardFailed: !!directory?.isError,
    forwardLoading: !!directory && (directory.isPending || directory.fetchStatus !== "idle"),
    onRetryForward: () => void directory?.refetch(),
    async onRequestForwardAddress(email: string) {
      const before = review()
      if (!before) throw new Error("转发邮箱正在更新")
      return request.mutateAsync({ ...before, email })
    },
    async onVerifyForwardAddress(id: string, code: string, email: string) {
      const before = review()
      if (!before) throw new Error("转发邮箱正在更新")
      return verify.mutateAsync({ ...before, id, code, email })
    },
    onDeleteForwardAddress(id: string) {
      const before = review()
      if (before) remove.mutate({ ...before, id })
    },
  }
}
