import type { DraftPayload, MailMessage } from "./api-types"
import { matchesDraft, matchesDraftContent, type SavedDraft } from "./compose-receipts"
import { ApiError } from "./ui-errors"

// 冲突时重新读取的版本只授权本次覆盖。收到匹配的保存回执后才能恢复
// 自动保存、发送和草稿清理，否则发送后可能误删另一窗口的版本。
export class DraftRevision {
  private version: number | "conflict" | "scheduled" | "linked" | "unverified" | undefined
  private uncertain = false

  constructor(version?: number) {
    this.version = version
  }

  get conflicted() {
    return this.version === "conflict"
  }

  // 超时、回读失败或回执不匹配时，服务端可能已经写入。即使撤销到旧快照，
  // 也不能直接视为已保存。
  get canReuseSnapshot() {
    return !this.uncertain && !this.conflicted && !this.requiresCopy
  }

  get requiresCopy() {
    return this.scheduleProtected || this.version === "unverified"
  }

  async save<T extends SavedDraft>(
    request: () => Promise<T>,
    payload: DraftPayload,
    draftId: string
  ) {
    const { mailboxId, baseModseq = this.confirmedVersion } = payload
    if (this.requiresCopy) throw new Error("请另存草稿。")
    try {
      const saved = await request()
      if (this.requiresCopy || !mailboxId || !matchesDraft(saved, mailboxId, draftId)) {
        // 创建已返回成功，但拿不到可用于版本校验的身份。复用令牌会无条件更新原行。
        if (!draftId && !this.requiresCopy) this.version = "unverified"
        throw new Error("无法确认草稿版本，请重试。")
      }
      // 写入和回读之间，另一窗口可能又写了一次。不能把对方的版本号当作
      // 自己下一次保存或发送后清理的依据。创建接口复用令牌时会直接更新原行，
      // 若已读到别人的内容，又没有可信 ID 用于版本校验，只能换令牌另存。
      if (!matchesDraftContent(saved, payload)) {
        if (draftId) this.markConflict()
        else this.version = "unverified"
        throw new Error("无法确认草稿内容，请重试。")
      }
      if (!this.confirm(saved, mailboxId, draftId, baseModseq)) {
        throw new Error("无法确认草稿版本，请重试。")
      }
      return saved
    } catch (error) {
      if (error instanceof ApiError && !this.requiresCopy) {
        // 请求层把成功但非 JSON 的回执包装成状态 0。创建可能已经落库，
        // 与 204 一样没有可用于版本校验的 ID，不能再用原令牌盲写。
        if (!draftId && (error.status === 0 || error.status === 409)) this.version = "unverified"
        else if (error.status === 409) this.markConflict()
      }
      if (!(
        error instanceof ApiError && [400, 401, 403, 404, 409, 413, 422, 429].includes(error.status)
      )) {
        this.uncertain = true
      }
      throw error
    }
  }

  // 更新原草稿会改写待发内容，删除则会撤销整批。仅本窗口提交结果未知时
  // 可保留原 ID 供相同请求重试，发现其他窗口的排期后还需阻止投递。
  protectSchedule(reason: "uncertain" | "linked" = "uncertain") {
    this.version = reason === "linked" ? "linked" : "scheduled"
  }

  get linkedSchedule() {
    return this.version === "linked"
  }

  get scheduleProtected() {
    return this.version === "scheduled" || this.linkedSchedule
  }

  get confirmedVersion() {
    return typeof this.version === "number" ? this.version : undefined
  }

  markConflict() {
    this.version = "conflict"
  }

  planSave(overrideVersion?: number) {
    if (this.requiresCopy) return null
    if (!this.conflicted) return { baseModseq: this.confirmedVersion }
    return overrideVersion === undefined ? null : { baseModseq: overrideVersion }
  }

  confirm(
    saved: Pick<MailMessage, "id" | "mailboxId" | "folder" | "imapModseq"> | undefined,
    mailboxId: string,
    draftId: string,
    baseModseq = this.confirmedVersion
  ) {
    if (this.requiresCopy || !saved || !matchesDraft(saved, mailboxId, draftId)) return false
    // 更新会递增文件夹的 MODSEQ。覆盖冲突时用刚读回的版本校验，旧回执不能解除冲突。
    if (baseModseq !== undefined && saved.imapModseq <= baseModseq) return false
    this.version = saved.imapModseq
    this.uncertain = false
    return true
  }
}
