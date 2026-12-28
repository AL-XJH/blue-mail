import type { ComponentProps } from "react"
import { useIsMutating, useMutation, useQueryClient } from "@tanstack/react-query"
import { toast } from "@/hooks/use-toast"
import { uiText } from "@/lib/language"
import { refreshAfterWrite } from "@/lib/query-cache"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import { api, type APIToken, type ListResponse } from "@/lib/api"
import { authSessionGeneration, credentialMutationOptions } from "@/lib/auth-session"
import { CREDENTIAL_WRITE_KEY } from "@/lib/profile-cache"
import ApiTokensSection from "@/components/profile-api-tokens"

type Props = Omit<
  ComponentProps<typeof ApiTokensSection>,
  "pending" | "onCreate" | "onUpdate" | "onDelete"
> & { passwordPending: boolean }

export default function ApiTokensTab({ passwordPending, ...props }: Props) {
  const qc = useQueryClient()
  // 写入结果先合并到已有列表。回查失败也不能把已禁用或撤销的 Token 显示为可用。
  // 只接收元数据，创建响应中的一次性明文不得进入查询快照。
  function reconcileToken(id: string, item?: APIToken) {
    const key = ["api-tokens"]
    void qc.cancelQueries({ queryKey: key })
    qc.setQueryData<ListResponse<APIToken>>(key, (current) => {
      if (!current) return undefined
      const items = current.items.filter((token) => token.id !== id)
      if (!item) return { ...current, items }
      if (items.length === current.items.length) return { ...current, items: [item, ...items] }
      return { ...current, items: current.items.map((token) => (token.id === id ? item : token)) }
    })
    void qc.invalidateQueries({ queryKey: key })
  }
  // 写请求可能已经落库。回执不明时只回查列表，不重发写入，也不清空用户输入。
  function handleTokenError(error: Error, title: string, generation?: number) {
    if (generation !== authSessionGeneration()) return
    const status = error instanceof ApiError ? error.status : 0
    const uncertain = status === 0 || status >= 500
    toast({
      title: uiText(uncertain ? "无法确认 Token 操作结果" : title),
      description: uncertain
        ? uiText("请核对最新列表。若新建的 Token 未显示明文，请先撤销再重新创建。")
        : errorMessage(error),
      variant: "destructive",
    })
    if (uncertain || status === 404 || status === 409) return refreshAfterWrite(qc, ["api-tokens"])
  }
  const tokenWriteKey = [...CREDENTIAL_WRITE_KEY, "api-tokens"]
  const tokenPending = useIsMutating({ mutationKey: tokenWriteKey }) > 0
  const createApiToken = useMutation({
    mutationKey: tokenWriteKey,
    onMutate: authSessionGeneration,
    ...credentialMutationOptions,
    mutationFn: api.createApiToken,
    onSuccess: ({ item }, _input, generation) => {
      if (generation !== authSessionGeneration()) return
      reconcileToken(item.id, item)
      toast({ title: uiText("API Token 已创建") })
    },
    onError: (error, _, generation) => handleTokenError(error, "创建失败", generation),
  })
  const updateApiToken = useMutation({
    mutationKey: tokenWriteKey,
    onMutate: authSessionGeneration,
    ...credentialMutationOptions,
    mutationFn: ({
      id,
      payload,
    }: {
      id: string
      payload: Parameters<typeof api.updateApiToken>[1]
    }) => api.updateApiToken(id, payload),
    onSuccess: (item, _input, generation) => {
      if (generation !== authSessionGeneration()) return
      reconcileToken(item.id, item)
      toast({ title: uiText("API Token 已更新") })
    },
    onError: (error, _, generation) => handleTokenError(error, "更新失败", generation),
  })
  const deleteApiToken = useMutation({
    ...credentialMutationOptions,
    mutationKey: tokenWriteKey,
    onMutate: authSessionGeneration,
    mutationFn: api.deleteApiToken,
    onSuccess: (_, id, generation) => {
      if (generation !== authSessionGeneration()) return
      reconcileToken(id)
      toast({ title: uiText("API Token 已撤销") })
    },
    onError: (error, _, generation) => handleTokenError(error, "撤销失败", generation),
  })
  return (
    <ApiTokensSection
      {...props}
      pending={passwordPending || tokenPending}
      // 明文仅留在本次展示组件中，解除订阅后 gcTime: 0 才能回收凭据和响应。
      onCreate={(payload) => createApiToken.mutateAsync(payload).finally(createApiToken.reset)}
      onUpdate={(id, payload) =>
        updateApiToken.mutateAsync({ id, payload }).finally(updateApiToken.reset)
      }
      onDelete={deleteApiToken.mutateAsync}
    />
  )
}
