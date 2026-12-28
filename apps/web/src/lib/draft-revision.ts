import type { DraftPayload, MailMessage } from "./api-types"
import {
  draftAttachmentIds,
  matchesDraft,
  matchesDraftContent,
  type SavedDraft,
} from "./compose-receipts"
import { ApiError } from "./ui-errors"

// 关闭时等待在途请求及其补存。若提交被明确拒绝，但后续编辑已撤销回已保存的
// 基线，补存会直接清除 dirty，无需提示用户放弃修改。
export async function settleDraftBeforeClose(
  current: () => boolean,
  dirty: () => boolean,
  pending: () => Promise<boolean> | null,
  save: () => Promise<boolean>
) {
  for (let attempt = 0; attempt < 3; attempt++) {
    if (!current()) return "canceled"
    const inFlight = pending()
    if (!inFlight && !dirty()) return "saved"
    const saved = await (inFlight ?? save())
    if (!current()) return "canceled"
    if (!pending() && !saved && dirty()) return "failed"
  }
  // 连续输入时保留编辑器，不能在新请求仍在写入时询问是否放弃。
  return pending() || dirty() ? "editing" : "saved"
}

// 冲突时重新读取的版本只授权本次覆盖。收到匹配的保存回执后才能恢复
// 自动保存、发送和草稿清理，否则发送后可能误删另一窗口的版本。
export class DraftRevision {
  private version: number | "conflict" | "scheduled" | "linked" | "unverified" | undefined
  private uncertain = false
  private scheduledVersion?: number
  private readonly originals = new Set<string>()

  // 另存后即使收到内容相同的旧回执，也不能重新绑定原草稿并在发送后删除它。
  forCopy(id: string) {
    const copy = new DraftRevision()
    for (const original of this.originals) copy.originals.add(original)
    if (id) copy.originals.add(id)
    return copy
  }

  constructor(
    version?: number,
    private attachmentIds: string[] | null = []
  ) {
    this.version = version
  }

  // 不能把其他窗口刚替换的附件记为自己的版本，随后继续覆盖或发送后删除。
  verifyPreservedAttachments(draft: SavedDraft) {
    const expected = this.attachmentIds
    if (expected === null) return true
    const current = draftAttachmentIds(draft)
    if (
      current &&
      current.length === expected.length &&
      current.every((id, i) => id === expected[i])
    ) {
      return true
    }
    this.version = "unverified"
    return false
  }

  get unverified() {
    return this.version === "unverified"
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
    return this.scheduleProtected || this.unverified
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
      if (
        this.requiresCopy ||
        !mailboxId ||
        !matchesDraft(saved, mailboxId, draftId) ||
        this.originals.has(saved.id)
      ) {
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
      // 整组替换会删除原行并给每个文件分配新 ID。即便名称和长度一致，
      // 仍含旧 ID 的明细也不能证明替换成功，更不能据此清理原件。
      const uploaded = payload.attachments ? draftAttachmentIds(saved) : undefined
      if (uploaded === null || uploaded?.some((id) => this.attachmentIds?.includes(id))) {
        this.version = "unverified"
        throw new Error("无法确认草稿附件，请另存草稿。")
      }
      if (!uploaded && !this.verifyPreservedAttachments(saved)) {
        throw new Error("无法确认草稿附件，请另存草稿。")
      }
      if (!this.confirm(saved, mailboxId, draftId, baseModseq)) {
        throw new Error("无法确认草稿版本，请重试。")
      }
      if (uploaded) this.attachmentIds = uploaded
      return saved
    } catch (error) {
      const status = error instanceof ApiError ? error.status : undefined
      const rejected =
        status !== undefined && [400, 401, 403, 404, 409, 413, 422, 429].includes(status)
      if (!rejected) this.uncertain = true
      if (!this.requiresCopy) {
        // 超时、断网或落库后回读失败都可能留下已绑定令牌的草稿。创建接口复用
        // 令牌会无条件更新它，只有已知 ID 的更新才能带原版本安全重试。
        if (!draftId && (status === 0 || status === 409 || (!rejected && payload.clientToken))) {
          this.version = "unverified"
        } else if (status === 409) this.markConflict()
      }
      throw error
    }
  }

  // 更新原草稿会改写待发内容，删除则会撤销整批。仅本窗口提交结果未知时
  // 可保留原 ID 供相同请求重试，发现其他窗口的排期后还需阻止投递。
  protectSchedule(reason: "uncertain" | "linked" = "uncertain") {
    if (!this.scheduleProtected) this.scheduledVersion = this.confirmedVersion
    this.version = reason === "linked" ? "linked" : "scheduled"
  }

  // 回执不明时仅允许用原版本核对重试，不能让它重新授权保存或清理。
  get scheduleBaseVersion() {
    return this.version === "scheduled" ? this.scheduledVersion : this.confirmedVersion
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
