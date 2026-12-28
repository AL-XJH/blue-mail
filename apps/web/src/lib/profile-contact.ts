import type { QueryClient } from "@tanstack/react-query"
import { api, type Contact, type ListResponse } from "./api"
import { authSessionGeneration } from "./auth-session"
import { writeContact } from "./profile-cache"
import { ApiError } from "./ui-errors"

export function sameContact(current: Contact | undefined, reviewed: Contact) {
  return (
    current?.id === reviewed.id &&
    current.email === reviewed.email &&
    current.name === reviewed.name &&
    current.note === reviewed.note &&
    current.createdAt === reviewed.createdAt
  )
}

export type ContactChange =
  | { action: "save"; previous: Contact | null; draft: Pick<Contact, "name" | "email" | "note"> }
  | { action: "delete"; previous: Contact }

// 渲染后到 mutation 真正执行之间，另一个观察者也可能更新共享通讯录。
export function applyContactChange(client: QueryClient, change: ContactChange, generation: number) {
  if (authSessionGeneration() !== generation) throw new ApiError(401, "登录会话已失效")
  const state = client.getQueryState<ListResponse<Contact>>(["contacts"])
  const email = (change.action === "save" ? change.draft.email : change.previous.email)
    .trim()
    .toLowerCase()
  const current = state?.data?.items.find((item) => item.email.toLowerCase() === email)
  if (
    !state?.data ||
    state.status !== "success" ||
    state.fetchStatus !== "idle" ||
    state.isInvalidated ||
    (change.previous ? !sameContact(current, change.previous) : !!current)
  )
    throw new ApiError(409, "联系人列表已变化，请核对后重试")
  return writeContact(client, async () => {
    if (change.action === "save") return api.createContact(change.draft, change.previous?.id)
    await api.deleteContact(change.previous.id)
    return { deletedId: change.previous.id }
  })
}
