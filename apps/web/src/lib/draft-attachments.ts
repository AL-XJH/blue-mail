import type { SendPayload } from "./api-types"

type EncodedAttachment = SendPayload["attachments"][number]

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

// 更新草稿时 attachments 整组替换，省略才会保留服务器上的原件。
// 未能下载全部原件时，不能因为用户另加一个文件就覆盖整组附件。
export async function prepareDraftAttachments(
  files: File[],
  lastSaved: File[] | undefined,
  incompleteOriginals: boolean,
  encode: (file: File) => Promise<EncodedAttachment>
): Promise<{ attachments?: EncodedAttachment[]; saved: boolean }> {
  if (files === lastSaved) return { saved: true }
  if (incompleteOriginals) return { saved: false }
  try {
    return { attachments: await Promise.all(files.map(encode)), saved: true }
  } catch {
    // 读文件失败也要允许保存正文，但仍需提示用户附件未保存。
    return { saved: false }
  }
}

// 只在现有草稿的整组附件替换已经被服务端确认后解除缺件保护。
// 正文单独保存、附件编码失败或转发另存草稿都不会补齐原件。
export function confirmedDraftReplacement(
  originalDraftId: string | undefined,
  prepared: Awaited<ReturnType<typeof prepareDraftAttachments>>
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
