import type { QueryClient } from "@tanstack/react-query"
import type { MailLabel } from "./api-types"
import { authSessionGeneration } from "./auth-session"
import { ApiError } from "./ui-errors"

// 标签写入返回操作后的完整列表。移除最后一个标签应收到空数组，空响应不能确认成功。
export function requireMailLabelReceipt(
  receipt: { labels: MailLabel[] } | null | undefined,
  id: string,
  present: boolean,
  mailboxId?: string
) {
  const labels = receipt?.labels
  if (
    !id ||
    !Array.isArray(labels) ||
    labels.some(
      (label) =>
        typeof label?.id !== "string" ||
        !label.id.trim() ||
        (mailboxId !== undefined && label.mailboxId !== mailboxId)
    ) ||
    labels.some((label) => label.id === id) !== present
  )
    throw new Error("无法确认标签操作结果，请刷新后核对。")
}

// 请求层允许空响应。已读和星标接口还会回显服务端实际写入的值。
export function requireMailMutationReceipt(
  receipt: { ok: boolean; read?: boolean; starred?: boolean } | null | undefined,
  ...expected: [] | [field: "read" | "starred", value: boolean]
) {
  if (receipt?.ok !== true || (expected.length && receipt[expected[0]] !== expected[1])) {
    throw new Error("无法确认邮件操作结果，请刷新后核对。")
  }
}

// 页面离开后写请求仍会结算。再次进入时同一会话必须沿用原队列和回滚基准，
// 切换登录身份则不能继续发送旧意图，也不能把旧回执应用到新缓存。
const sessions = new WeakMap<QueryClient, MailMutationRevisions>()

export function mailSessionRevisions(client: QueryClient) {
  let revisions = sessions.get(client)
  if (!revisions?.active) {
    revisions = new MailMutationRevisions()
    sessions.set(client, revisions)
  }
  return revisions
}

// Concurrent optimistic writes to the same message field can finish out of order.
// A failed older write must not roll back a newer user intent.
export class MailMutationRevisions {
  private readonly generation = authSessionGeneration()

  get active() {
    return this.generation === authSessionGeneration()
  }

  private readonly revisions = new Map<string, number>()
  private readonly queues = new Map<string, Promise<void>>()
  private readonly flags = new Map<
    string,
    {
      initial?: boolean
      confirmed?: boolean
      optimistic?: boolean
      snapshots?: WeakMap<object, boolean>
    }
  >()
  private nextRevision = 0
  begin(key: string): number {
    const revision = ++this.nextRevision
    this.revisions.set(key, revision)
    return revision
  }

  isCurrent(key: string, revision: number): boolean {
    return this.active && this.revisions.get(key) === revision
  }

  // 连续点击以最后一次意图为准，行组件可能还没渲染新的缓存值。
  toggleFlag(key: string, current: boolean | undefined) {
    const state = this.flags.get(key) ?? { initial: current, optimistic: current }
    state.optimistic = !(state.optimistic ?? state.confirmed ?? state.initial ?? false)
    this.flags.set(key, state)
    return state.optimistic
  }

  pendingFlag(key: string) {
    return this.active ? this.flags.get(key)?.optimistic : undefined
  }

  get hasPendingFlags() {
    return this.active && this.flags.size > 0
  }

  // 每一串连续点击只取一次初值。后续缓存可能只是乐观值，只有串行写入成功
  // 才能推进回滚基准。旧请求即使成功也不能直接改写较新的界面状态。
  beginFlag(
    key: string,
    initial: boolean | undefined | (() => boolean | undefined),
    target?: boolean
  ) {
    let state = this.flags.get(key)
    if (!state) {
      const value = typeof initial === "function" ? initial() : initial
      state = { initial: value, confirmed: undefined, optimistic: value }
    }
    const revision = this.begin(key)
    // 自动已读直接提交目标值，也必须成为下一次手动切换的起点。
    if (target !== undefined) state.optimistic = target
    this.flags.set(key, state)
    const isCurrent = () => this.isCurrent(key, revision)
    return {
      isCurrent,
      // 同一串点击共享各查询的初值。仅在整串写入都失败时使用。
      snapshots: (state.snapshots ??= new WeakMap<object, boolean>()),
      release: () => {
        if (!isCurrent()) return
        this.flags.delete(key)
        this.revisions.delete(key)
      },
      settle: (confirmed?: boolean) => {
        // A receipt advances the rollback baseline. A later click may already
        // have set a different target, which must survive until that write settles.
        if (confirmed !== undefined) state.confirmed = confirmed
        if (!isCurrent()) return undefined
        // 慢首载尚未校正时，下一次操作即使失败也要接手上次确认值的校正。
        // 回滚之后再点击，应基于已确认的值，而非刚失败的目标。
        if (state.confirmed === undefined) this.flags.delete(key)
        else state.optimistic = state.confirmed
        return { value: state.confirmed ?? state.initial, confirmed: state.confirmed !== undefined }
      },
    }
  }

  run<T>(key: string, operation: () => Promise<T>): Promise<T> {
    const previous = this.queues.get(key) || Promise.resolve()
    const result = previous.then(() => {
      if (!this.active) throw new ApiError(401, "unauthorized")
      return operation()
    })
    const tail = result.then(
      () => undefined,
      () => undefined
    )
    this.queues.set(key, tail)
    void tail.then(() => {
      if (this.queues.get(key) === tail) this.queues.delete(key)
    })
    return result
  }
}

// 自动已读只属于当前阅读会话。其他行的手动操作不能替换它，离开后再打开则可重试。
export class MailAutoRead {
  private reader = ""
  private suppressed = false
  private readonly paused = new Map<string, number>()

  select(key: string) {
    if (key === this.reader) return
    this.reader = key
    this.suppressed = false
  }

  suppress(key: string) {
    if (key === this.reader) this.suppressed = true
  }

  // 暂停跟随邮件身份，覆盖批量请求期间新打开的阅读器；失败不消耗阅读机会。
  pause(keys: readonly string[]) {
    const pending = new Set(keys)
    for (const key of pending) this.paused.set(key, (this.paused.get(key) || 0) + 1)
    let settled = false
    return (completed?: ReadonlySet<string>) => {
      if (settled) return
      settled = true
      for (const key of pending) {
        const count = this.paused.get(key) || 0
        if (count > 1) this.paused.set(key, count - 1)
        else this.paused.delete(key)
        if (completed?.has(key)) this.suppress(key)
      }
    }
  }

  claim(key: string) {
    if (!key || key !== this.reader || this.suppressed || this.paused.has(key)) return false
    this.suppressed = true
    return true
  }
}

export { mailSessionRevisions as mailMutationRevisions }
