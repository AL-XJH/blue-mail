import {
  useMutation,
  useMutationState,
  useQueryClient,
  type QueryClient,
} from "@tanstack/react-query"
import { toast } from "@/hooks/use-toast"
import { api, type ListResponse, type MailSignature, type SignaturePayload } from "@/lib/api"
import { authSessionGeneration } from "@/lib/auth-session"
import { uiText } from "@/lib/language"
import { clearQueryCacheSnapshot, refreshAfterWrite } from "@/lib/query-cache"
import { signatureChanges } from "@/lib/signature-copy"
import { ApiError, errorMessage } from "@/lib/ui-errors"

const writes = { mutationKey: ["profile-signature"] }
const messages = {
  create: ["签名已保存", "保存失败"],
  update: ["签名已更新", "保存失败"],
  default: ["默认签名已更新", "设置失败"],
  delete: ["签名已删除", "删除失败"],
} as const

type Change =
  | { action: "create"; form: SignaturePayload }
  | { action: "update"; id: string; changes: Partial<SignaturePayload> }
  | { action: "default" | "delete"; id: string }

type Submission = {
  generation: number
  change: Change
  target?: MailSignature
  scope?: string
  previousDefault?: MailSignature
}

function defaultScope(change: Change, target?: MailSignature) {
  switch (change.action) {
    case "create":
      return change.form.isDefault ? change.form.mailboxId : undefined
    case "default":
      return target?.mailboxId
    case "update":
      return (change.changes.isDefault ?? target?.isDefault)
        ? (change.changes.mailboxId ?? target?.mailboxId)
        : undefined
  }
}

function sameSignature(a?: MailSignature, b?: MailSignature) {
  if (!a || !b) return a === b
  return a.id === b.id && !Object.keys(signatureChanges(a, b)).length
}

function checkSubmission(client: QueryClient, submission: Submission) {
  const { generation, change, target, scope, previousDefault } = submission
  if (generation !== authSessionGeneration()) throw new ApiError(401, "unauthorized")
  // 普通新建不改动其它签名，允许在列表加载失败时独立保存。
  if (change.action === "create" && scope === undefined) return
  const state = client.getQueryState<ListResponse<MailSignature>>(["signatures"])
  const items = state?.data?.items
  if (
    !items ||
    state.status !== "success" ||
    state.fetchStatus !== "idle" ||
    state.isInvalidated ||
    (change.action !== "create" &&
      (!target ||
        !sameSignature(
          target,
          items.find((item) => item.id === change.id)
        ))) ||
    (scope !== undefined &&
      !sameSignature(
        previousDefault,
        items.find((item) => item.mailboxId === scope && item.isDefault)
      ))
  )
    throw new ApiError(409, "签名列表已变化，请核对后重试。")
}

export function useSignatureWrites(items: MailSignature[]) {
  const client = useQueryClient()
  const generation = authSessionGeneration()
  // 切回签名页时仍按共享写入键禁用操作，并恢复目标行的进度。
  const pendingWrites = useMutationState({
    filters: { ...writes, status: "pending" },
    select: (mutation) => {
      const change = (mutation.state.variables as Submission | undefined)?.change
      return change?.action === "default" ? change.id : undefined
    },
  })
  const mutation = useMutation({
    ...writes,
    networkMode: "always",
    retry: false,
    gcTime: 0,
    mutationFn: async (submission: Submission) => {
      checkSubmission(client, submission)
      const { change } = submission
      switch (change.action) {
        case "create":
          return api.createSignature(change.form)
        case "update":
          return api.updateSignature(change.id, change.changes)
        case "default":
          return api.setDefaultSignature(change.id)
        case "delete":
          return api.deleteSignature(change.id)
      }
    },
    onSettled: (_, error, { generation, change }) => {
      if (generation !== authSessionGeneration()) return
      const [success, failure] = messages[change.action]
      if (error) {
        const status = error instanceof ApiError ? error.status : 0
        const uncertain = status === 0 || status === 408 || status >= 500
        toast({
          title: uiText(uncertain ? "无法确认操作结果，请核对最新签名" : failure),
          description: errorMessage(error),
          variant: "destructive",
        })
        if (!uncertain && status !== 404 && status !== 409) return
      } else {
        toast({ title: uiText(success) })
      }
      // 写信时会立即插入缓存的默认签名。全局回退可能影响任意邮箱。
      void client.resetQueries({ queryKey: ["signature", "default"] })
      clearQueryCacheSnapshot()
      return refreshAfterWrite(client, ["signatures"])
    },
  })
  async function submit(change: Change) {
    if (generation !== authSessionGeneration() || client.isMutating(writes)) return false
    const target =
      change.action === "create" ? undefined : items.find((item) => item.id === change.id)
    // 默认签名写入会撤销目标范围内已有的默认项。空字符串表示全局范围。
    const scope = defaultScope(change, target)
    const previousDefault =
      scope === undefined
        ? undefined
        : items.find((item) => item.mailboxId === scope && item.isDefault)
    try {
      await mutation.mutateAsync({ change, generation, target, scope, previousDefault })
      return generation === authSessionGeneration()
    } catch {
      return false
    }
  }
  return {
    pending: pendingWrites.length > 0,
    pendingDefaultId: pendingWrites[0],
    // 新挂载的空表单不显示上一次提交的保存进度。
    creating: mutation.isPending && mutation.variables.change.action === "create",
    submit,
  }
}
