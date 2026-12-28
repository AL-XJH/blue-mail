import type { QueryClient } from "@tanstack/react-query"
import type { ExternalImapAccount, ExternalImapAccountPayload, ListResponse } from "./api-types"

export const externalAccountWriteKey = ["profile-external-account"]
export const externalFolderWriteKey = ["external-imap-folder-settings"]

// 同步轮询只更新时间或状态时，保留表单。连接和授权身份变化后必须重新确认。
export function externalConfig(mailboxId: string, account?: ExternalImapAccount) {
  return JSON.stringify([
    mailboxId,
    account?.id,
    account?.authMode,
    account?.oauthProvider,
    account?.oauthEmail,
    account && externalPayloadFromAccount(account),
  ])
}

export function currentExternalTarget(
  target: ExternalImapAccount | null,
  accounts: ExternalImapAccount[]
) {
  if (!target) return
  const current = accounts.find((item) => item.id === target.id)
  if (
    current &&
    externalConfig(current.mailboxId, current) === externalConfig(target.mailboxId, target)
  )
    return current
}

export function externalPayloadFromAccount(
  account: ExternalImapAccount
): ExternalImapAccountPayload {
  return {
    mailboxId: account.mailboxId,
    name: account.name,
    host: account.host,
    port: account.port,
    tlsMode: account.tlsMode,
    username: account.username,
    password: "",
    storageMode: account.storageMode,
    syncReadState: account.syncReadState,
    enabled: account.enabled,
  }
}

// 与服务端清理 UID 映射的条件共用一份前端判断，供二次确认和回执处理使用。
export function externalConnectionChanged(
  account: ExternalImapAccount,
  payload: ExternalImapAccountPayload
) {
  return (
    payload.host !== account.host ||
    payload.port !== account.port ||
    payload.tlsMode !== account.tlsMode ||
    payload.username !== account.username ||
    payload.storageMode !== account.storageMode ||
    payload.mailboxId !== account.mailboxId
  )
}

// 查询缓存会先于 React 的渲染更新。操作发出前核对当前连接，尤其是两次写入之间。
export function externalTargetReady(client: QueryClient, account: ExternalImapAccount) {
  const state = client.getQueryState<ListResponse<ExternalImapAccount>>(["external-imap-accounts"])
  return (
    state?.status === "success" &&
    !state.isInvalidated &&
    state.fetchStatus === "idle" &&
    !!currentExternalTarget(account, state.data?.items || [])
  )
}
