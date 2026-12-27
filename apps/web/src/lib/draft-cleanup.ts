import type { MailMessage, ScheduledSend } from "./api-types"
import { checkDraftSchedules } from "./draft-schedule"
import { matchesDraft } from "./compose-receipts"

type DraftVersion = Pick<MailMessage, "id" | "mailboxId" | "folder" | "imapModseq">

// 删除草稿也会撤销关联排期。DELETE 尚不支持 baseModseq，发送成功后尽量缩短
// 核对与删除的间隔。任何无法确认的情况都保留草稿，不能让清理失败触发重发。
export async function cleanupSentDraft(
  id: string,
  mailboxId: string | undefined,
  version: number | undefined,
  api: {
    message: (id: string, options: { markRead: false }) => Promise<DraftVersion>
    deleteDraft: (id: string) => Promise<{ ok: boolean }>
  },
  loadSchedules?: (
    mailboxId: string
  ) => Promise<{ items: Pick<ScheduledSend, "draftId" | "mailboxId" | "status">[] }>,
  canCleanup: () => boolean = () => true
) {
  if (!id || !mailboxId || version === undefined) return false
  try {
    if (!canCleanup()) return false
    if (loadSchedules) {
      const schedules = await loadSchedules(mailboxId)
      if (!canCleanup() || checkDraftSchedules(schedules?.items, mailboxId, id)) return false
    }
    // 排期查询可能很慢。最后再读版本，避免拿排期查询前的旧快照删除新编辑。
    const latest = await api.message(id, { markRead: false })
    if (!canCleanup()) return false
    if (!matchesDraft(latest, mailboxId, id) || latest.imapModseq !== version) return false
    return (await api.deleteDraft(id))?.ok === true
  } catch {
    return false
  }
}
