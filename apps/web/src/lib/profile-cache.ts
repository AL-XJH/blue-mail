import type { Query, QueryClient } from "@tanstack/react-query"
import { authSessionGeneration } from "./auth-session"
import type {
  AllowedSender,
  BlockedSender,
  Contact,
  ListResponse,
  Mailbox,
  MailMessage,
} from "./api-types"
import {
  clearQueryCacheSnapshot,
  MESSAGE_DETAIL_QUERY_KEY,
  MESSAGE_THREAD_QUERY_KEY,
  refreshAfterWrite,
} from "./query-cache"

// 改密撤销这三类凭据。跨标签和组件重新挂载时也要等在途写入结束。
export const CREDENTIAL_WRITE_KEY = ["profile-credential"]
export const PASSWORD_WRITE_KEY = [...CREDENTIAL_WRITE_KEY, "password"]
const revokedQueries = new Set(["api-tokens", "linuxdo-identity", "telegram-settings"])

export function resetRevokedCredentials(client: QueryClient, generation: number) {
  if (generation !== authSessionGeneration()) return
  void client.resetQueries({
    predicate: ({ queryKey }) => queryKey.length === 1 && revokedQueries.has(String(queryKey[0])),
  })
  clearQueryCacheSnapshot()
}

// SQLite 默认按 UTF-8 字节排序。用码点比较，避免把补充平面字符排在 BMP 字符前面。
// 内置 LOWER 只转换 ASCII 大写，直接 toLowerCase 会改变非 ASCII 姓名的顺序。
function sqliteLower(code: number) {
  return code >= 65 && code <= 90 ? code + 32 : code
}

function compareLowerText(a: string, b: string) {
  for (let i = 0; i < a.length && i < b.length; i++) {
    const diff = sqliteLower(a.codePointAt(i)!) - sqliteLower(b.codePointAt(i)!)
    if (diff) return diff
  }
  return a.length - b.length
}

// 只把已确认的写入合并到完整、未变化的列表，保留原缓存时间。
// 旧列表只在本次调用期间持有，避免为每次 mutation 缓存一份。
async function writeList<Item, Result>(
  client: QueryClient,
  key: string[],
  write: () => Promise<Result>,
  merge: (items: Item[], change: Result) => Item[] | undefined
) {
  const generation = authSessionGeneration()
  const before = client.getQueryState<ListResponse<Item>>(key)
  const change = await write()
  if (generation !== authSessionGeneration()) return change
  if (
    !before?.data ||
    before.status !== "success" ||
    before.fetchStatus !== "idle" ||
    before.isInvalidated ||
    before.data.nextCursor ||
    before.data.totalCount !== undefined ||
    before !== client.getQueryState(key)
  ) {
    void refreshAfterWrite(client, key)
    return change
  }
  const items = merge(before.data.items, change)
  if (items) {
    client.setQueryData(key, { ...before.data, items }, { updatedAt: before.dataUpdatedAt })
  } else {
    void refreshAfterWrite(client, key)
  }
  return change
}

export async function writeContact(
  client: QueryClient,
  write: () => Promise<Contact | { deletedId: string }>
) {
  await writeList(client, ["contacts"], write, (items: Contact[], change) => {
    let next: Contact[]
    if ("deletedId" in change) {
      next = items.filter((item) => item.id !== change.deletedId)
    } else {
      // POST 按邮箱 upsert。其它客户端可能删除后重建过同一个地址。
      next = items.filter((item) => item.id !== change.id && item.email !== change.email)
      const index = next.findIndex(
        (item) =>
          (compareLowerText(item.name, change.name) ||
            compareLowerText(item.email, change.email) ||
            (item.id > change.id ? 1 : -1)) > 0
      )
      next.splice(index < 0 ? next.length : index, 0, change)
    }
    return next
  })
}

type SenderRule = BlockedSender | AllowedSender

export function writeSenderRule<T extends SenderRule | string>(
  client: QueryClient,
  list: "blocked-senders" | "allowed-senders",
  write: () => Promise<T>
) {
  return writeList(client, [list], write, (items: SenderRule[], change) => {
    if (typeof change === "string") return items.filter((item) => item.id !== change)
    const { id, mailboxId, email, reason, createdAt } = change
    if (typeof createdAt !== "string" || !Number.isFinite(Date.parse(createdAt))) return
    // POST 可能沿用原 ID，也可能是另一端删除后重建的同一地址。
    // 仅保存列表字段，不把 removedOpposite 等单次写入信息带入快照。
    const next = items.filter(
      (item) => item.id !== id && (item.mailboxId !== mailboxId || item.email !== email)
    )
    // 与列表的 created_at DESC 文本排序一致，保留 RFC3339Nano 的亚毫秒精度。
    const index = next.findIndex((item) => item.createdAt < createdAt)
    next.splice(index < 0 ? next.length : index, 0, { id, mailboxId, email, reason, createdAt })
    return next
  })
}

const mailboxQueries = new Set([
  "messages",
  "mail-notifications",
  "folders",
  "labels",
  "mail-stats",
  "mail-stats-full",
])

// 详情和会话的 key 不带邮箱 ID，首读期间也要取消。空邮箱 ID 表示全局规则。
function matchesMailbox({ queryKey: [key, id], state }: Query, mailboxId: string) {
  if (key === MESSAGE_DETAIL_QUERY_KEY) {
    const message = state.data as MailMessage | undefined
    return !mailboxId || !message?.mailboxId || message.mailboxId === mailboxId
  }
  if (key === MESSAGE_THREAD_QUERY_KEY) {
    const thread = state.data as ListResponse<MailMessage> | undefined
    return (
      !mailboxId ||
      !thread ||
      thread.items.some((item) => !item.mailboxId || item.mailboxId === mailboxId)
    )
  }
  return (!mailboxId || id === mailboxId) && mailboxQueries.has(String(key))
}

// 批量清理和套用规则不返回变更的邮件 ID。撤掉旧内容并重新读取活跃视图，
// 包括所有邮箱的聚合列表。外部账号的远端详情不受本地操作影响。
export function resetMailAfterBulkWrite(client: QueryClient, mailboxId: string) {
  void client.resetQueries({
    predicate: (query) => {
      const [key, id, view] = query.queryKey
      if (key === MESSAGE_DETAIL_QUERY_KEY && view === "external") return false
      if (key === "folders-all" || key === "labels-all") return true
      if (key === "messages" && id === "__all_mailboxes__") return true
      return matchesMailbox(query, mailboxId)
    },
  })
  clearQueryCacheSnapshot()
}

// 退出共享后，失效标记仍允许旧数据在重新请求时显示。先同步撤掉列表项和
// 邮件内容，再核对邮箱列表。
export function clearLeftMailbox(client: QueryClient, mailboxId: string, generation: number) {
  // 退出请求可能在切换账号后才完成，旧邮箱 ID 此时可能属于新账号。
  // 旧会话的回调不能清理新账号的缓存。
  if (generation !== authSessionGeneration()) return
  const queryKey = ["mailboxes", "mine"]
  void client.cancelQueries({ queryKey })
  client.setQueryData<ListResponse<Mailbox>>(queryKey, (current) => {
    if (!current) return
    const items = current.items.filter((item) => item.id !== mailboxId || item.access === "owner")
    if (items.length === current.items.length) return
    return { ...current, items }
  })
  void client.resetQueries({ predicate: (query) => matchesMailbox(query, mailboxId) })
  clearQueryCacheSnapshot()
  void client.invalidateQueries({ queryKey })
}

// 外部 IMAP 账号同时被账号页和邮箱页使用，两个缓存键必须一起失效，
// 抽出来避免新增调用点时漏掉其中一个。
export function invalidateExternalImapAccounts(qc: QueryClient) {
  refreshAfterWrite(qc, ["external-imap-accounts"])
  refreshAfterWrite(qc, ["mail-external-accounts"])
}

// 外部邮箱页和邮件页分别缓存账号、远端目录和本地镜像。重连可能更换绑定邮箱、
// 清空本地导入件，并让相同的远端 UID 指向另一封信，必须丢弃旧内容。
export function refreshExternalImap(
  client: QueryClient,
  accountId: string,
  operation: "test" | "visibility" | "sync" | "replace",
  mailboxId?: string
) {
  invalidateExternalImapAccounts(client)
  if (operation === "replace") {
    void client.resetQueries({
      predicate: ({ queryKey: [key, id, view, externalId] }) =>
        (id === accountId &&
          (key === "mail-external-folders" ||
            key === "external-messages" ||
            key === "external-imap-folder-settings")) ||
        (key === MESSAGE_DETAIL_QUERY_KEY && view === "external" && externalId === accountId),
    })
    if (mailboxId) {
      // 服务端还会清空原邮箱中的独占副本，并取消关联草稿的整批排期。
      // 仅标记失效仍会把已删除的摘要写回下一次 sessionStorage 快照。
      void client.resetQueries({ queryKey: ["scheduled-sends", mailboxId] })
      resetMailAfterBulkWrite(client, mailboxId)
      return
    }
    clearQueryCacheSnapshot()
  } else {
    void refreshAfterWrite(client, ["mail-external-folders", accountId])
    if (operation === "test") return
    void refreshAfterWrite(client, ["external-messages", accountId])
  }
  void refreshAfterWrite(client, mailboxId ? ["folders", mailboxId] : ["folders"])
  void refreshAfterWrite(client, ["folders-all"])
  if (operation === "visibility") return
  for (const key of ["messages", "mail-stats", "mail-stats-full", "labels", "labels-all"]) {
    void refreshAfterWrite(client, [key])
  }
}
