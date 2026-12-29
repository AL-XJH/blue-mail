import { ApiError } from "./ui-errors"
import type { DraftPayload, SendPayload } from "./api-types"
import { attachmentLimitProblem, MAX_ATTACHMENT_COUNT } from "./mail-size"

// 解码字节上限之外，服务端还会校验整封 MIME 大小。
const MAX_DRAFT_ATTACHMENT_BYTES = 45 * 1024 * 1024

type EncodedAttachment = SendPayload["attachments"][number]
type PreparedDraftAttachments = {
  attachments?: EncodedAttachment[]
  saved: boolean
  overLimit?: boolean
}

export type DeliveryAttachments = {
  files: File[]
  attachments: EncodedAttachment[]
}

// 草稿通过数组身份判断附件是否改动。撤销时复用移除前的快照：保存前无需重新
// 上传，保存后则与新基线不同，下一次保存会把刚恢复的原件重新写回。
export function removeDraftFiles(files: File[], index: number | "all") {
  if (!files.length || (index !== "all" && (!Number.isInteger(index) || !files[index]))) return
  return draftFileChange(files, index, index === "all" ? [] : files.filter((_, i) => i !== index))
}

export function replaceDraftFile(files: File[], index: number, replacement: File) {
  if (!Number.isInteger(index) || !files[index]) return
  const next = files.slice()
  next[index] = replacement
  return draftFileChange(files, index, next, replacement)
}

function draftFileChange(
  files: File[],
  index: number | "all",
  remaining: File[],
  replacement?: File
) {
  return {
    remaining,
    replacement,
    removed: index === "all" ? files : [files[index]],
    undo: (current: File[]) => (current === remaining ? files : undefined),
  }
}

// 另存或 404 重建后，副本没有可保留的原件。仍需上传能读取的文件，
// 但写入副本不能解除原信的缺件提示。后续补存也按当前目标 ID 判断。
export function draftAttachmentTarget(originalId: string | undefined, submittedId: string) {
  return originalId && originalId === submittedId ? originalId : undefined
}

// 原草稿仍保留服务端附件。转发、另存或重建的副本重新打开后无法还原缺件提示。
export function isIncompleteDraftCopy(
  originalId: string | undefined,
  savedId: string,
  incompleteOriginals: boolean | undefined
) {
  return Boolean(incompleteOriginals && savedId && !draftAttachmentTarget(originalId, savedId))
}

export function draftAttachmentsOverLimit(files: File[], maxFileBytes: number) {
  return Boolean(
    attachmentLimitProblem(files, {
      maxCount: MAX_ATTACHMENT_COUNT,
      maxFileBytes,
      maxTotalBytes: MAX_DRAFT_ATTACHMENT_BYTES,
    })
  )
}

// 更新草稿时 attachments 整组替换，省略才会保留服务器上的原件。
// 未能下载全部原件时，不能因为用户另加一个文件就覆盖整组附件。
export async function prepareDraftAttachments(
  files: File[],
  lastSaved: File[] | undefined,
  incompleteOriginals: boolean,
  encode: (file: File) => Promise<EncodedAttachment>,
  maxFileBytes = 0,
  delivery?: DeliveryAttachments
): Promise<PreparedDraftAttachments> {
  if (files === lastSaved) return { saved: true }
  if (incompleteOriginals) return { saved: false }
  // 转发预载和权限变化可能绕过添加附件时的检查。超限时省略整组，
  // 保住正文和服务器原件，用户删减后再提交完整附件。
  if (draftAttachmentsOverLimit(files, maxFileBytes))
    return { saved: false, overLimit: true }
  // 仅复用本次投递失败后立即补存的完整编码。文件名和大小不能证明是同一组文件，
  // 也不能绕过上面的原件保护或当前权限上限。后续重试仍重新读取。
  if (delivery?.files === files && delivery.attachments.length === files.length)
    return { attachments: delivery.attachments, saved: true }
  try {
    return { attachments: await Promise.all(files.map(encode)), saved: true }
  } catch {
    // 读文件失败也要允许保存正文，但仍需提示用户附件未保存。
    return { saved: false }
  }
}

// 413 在落库前返回。省略 attachments 保留原件，不能用 [] 清除；两次提交
// 都经过相同的权限、排期和版本检查，结果不明时不重试。
export async function savePreparedDraft<T>(
  base: DraftPayload,
  prepared: PreparedDraftAttachments,
  submit: (payload: DraftPayload) => Promise<T>,
  checks?: {
    beforeSubmit: (replacesAttachments: boolean) => Promise<void>
    attachmentsOverLimit: () => boolean
  }
) {
  function withinCurrentLimit(candidate: PreparedDraftAttachments): PreparedDraftAttachments {
    return candidate.attachments?.length && checks?.attachmentsOverLimit()
      ? { saved: false, overLimit: true }
      : candidate
  }
  let current = withinCurrentLimit(prepared)
  if (checks) await checks.beforeSubmit(current.attachments !== undefined)
  // 权限组可能在读取附件或排期预检期间更新。最终提交时仍可保留服务器原件。
  current = withinCurrentLimit(current)
  const { attachments } = current
  try {
    const saved = await submit(attachments ? { ...base, attachments } : base)
    return { saved, prepared: current }
  } catch (error) {
    if (!(error instanceof ApiError && error.status === 413 && attachments?.length)) throw error
    if (checks) await checks.beforeSubmit(false)
    const saved = await submit(base)
    return { saved, prepared: { saved: false, overLimit: true } }
  }
}

// 只在现有草稿的整组附件替换已经被服务端确认后解除缺件保护。
// 正文单独保存、附件编码失败或转发另存草稿都不会补齐原件。
export function confirmedDraftReplacement(
  originalDraftId: string | undefined,
  prepared: PreparedDraftAttachments
) {
  return Boolean(originalDraftId && prepared.saved && prepared.attachments !== undefined)
}

type DraftSaveContext = {
  open: boolean
  canManageDrafts: boolean
  senderId: string | undefined
  session: number
}

// Attachment encoding can take long enough for the composer to close or change
// mailboxes. Discard the prepared payload if its original context is no longer active.
export async function prepareDraftSave<T>(
  getContext: () => DraftSaveContext,
  session: number,
  senderId: string | undefined,
  prepare: () => Promise<T>
): Promise<T | undefined> {
  const before = getContext()
  if (
    !before.open ||
    !before.canManageDrafts ||
    before.senderId !== senderId ||
    before.session !== session
  ) {
    return undefined
  }
  const prepared = await prepare()
  const after = getContext()
  if (
    !after.open ||
    !after.canManageDrafts ||
    after.senderId !== senderId ||
    after.session !== session
  ) {
    return undefined
  }
  return prepared
}

export function draftPayloadHasContent(payload: DraftPayload) {
  return (
    payload.to.length > 0 ||
    payload.cc.length > 0 ||
    payload.bcc.length > 0 ||
    !!payload.subject.trim() ||
    !!payload.text.trim() ||
    !!payload.html.trim() ||
    (payload.attachments?.length || 0) > 0
  )
}

// 只有明确拒绝上传的 413 才可补存一次。省略整个字段保留服务端原件，
// 沿用创建令牌或更新版本，每次请求都经过调用者的权限、排期和回执检查。
export async function savePreparedDraft<T>(
  base: DraftPayload,
  prepared: Awaited<ReturnType<typeof prepareDraftAttachments>>,
  save: (payload: DraftPayload) => Promise<T>
) {
  const { attachments } = prepared
  if (base.attachments !== undefined) throw new Error("草稿正文中不应包含附件。")
  try {
    const saved = await save(attachments ? { ...base, attachments } : base)
    return { saved, prepared }
  } catch (error) {
    if (
      !(error instanceof ApiError) ||
      error.status !== 413 ||
      !attachments?.length ||
      !draftPayloadHasContent(base)
    )
      throw error
    const saved = await save(base)
    return { saved, prepared: { saved: false, overLimit: true } }
  }
}
