import {
  type UiText,
  uiMessage,
  getInitialLanguage,
  uiText,
  useLanguage as useUiLanguage,
} from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import * as React from "react"
import { flushSync } from "react-dom"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Calendar, PenLine, Send, Undo2 } from "lucide-react"
import {
  api,
  Mailbox,
  MailMessage,
  ScheduleSendPayload,
  SendPayload,
  DraftPayload,
  type PermissionLimits,
} from "@/lib/api"
import { cn, formatBytes } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { RecipientInput } from "@/components/recipient-input"
import { Input } from "@/components/ui/input"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { Label } from "@/components/ui/label"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { ConfirmDialog } from "@/components/confirm-dialog"
import {
  type ComposerValue,
  htmlComposerValue,
  htmlContainsMeaningfulContent,
  plainTextComposerValue,
  plainTextToHtml,
} from "@/components/mail-content"
import { splitQuotedComposerHtml } from "@/lib/composer-helpers"
import { singleLineSubject } from "@/lib/compose-subject"
import { stripHtml } from "@/lib/mail-html-text"
import {
  type DraftPayloadSnapshot,
  draftPayloadKey,
  draftPayloadKeyEquals,
} from "@/lib/draft-payload-key"
import {
  composeDeliveryBlock,
  composeSendSubmission,
  deliverAfterDraftSaves,
  guardComposeDelivery,
  verifyDraftDelivery,
  verifyScheduledDraft,
} from "@/lib/compose-delivery"
import { refreshMailDelivery, refreshSavedDraft } from "@/lib/mail-message-cache"
import { addedDraftFileNames, renameDraftFile } from "@/lib/draft-file-name"
import { DraftRevision, settleDraftBeforeClose } from "@/lib/draft-revision"
import { cleanupSentDraft } from "@/lib/draft-cleanup"
import { checkDraftSchedules, refreshDraftSchedules } from "@/lib/draft-schedule"
import {
  confirmedDraftReplacement,
  draftAttachmentTarget,
  draftPayloadHasContent,
  savePreparedDraft,
  isIncompleteDraftCopy,
  prepareDraftAttachments,
  prepareDraftSave,
  removeDraftFiles,
} from "@/lib/draft-attachments"
import {
  MAX_RECIPIENTS_PER_MESSAGE,
  deduplicateVisibleRecipients,
  groupBccInput,
  keepComposerOnEscape,
  prepareDraftRecipients,
  messageRecipientCount,
  moveReviewedRecipient,
  removeReviewedRecipient,
  MAX_SCHEDULED_BATCH_ROWS,
  normalizeRecipientPaste,
  recipientKey,
  recipientSelectionRange,
  type RecipientRange,
  removeVisibleBccCopies,
  scheduledRecipientPayloads,
  separateRecipientPayloads,
  splitEmails,
  uniqueRecipients,
  visibleBccAddresses,
} from "@/lib/compose-recipients"
import { ComposeField, RecipientReview, ScheduleSendDialog } from "@/components/mail-composer-parts"
import { matchesDraft, matchesSentMessage } from "@/lib/compose-receipts"
import { submitScheduledBatch, ScheduleRollbackError } from "@/lib/compose-schedule"
import { toast } from "@/hooks/use-toast"
import {
  composeSignatureText,
  resolveMissingAttachments,
  type ComposeDraft,
  type ComposeSendIntent,
} from "@/lib/compose-types"
import {
  MAX_ATTACHMENT_COUNT,
  MAX_TOTAL_ATTACHMENT_BYTES,
  attachmentLimitProblem,
  estimatedMIMEBytes,
  planAttachmentAdditions,
  resolveMaxEncodedMessageBytes,
} from "@/lib/mail-size"

const MailBodyComposer = React.lazy(() =>
  import("@/components/mail-body-composer").then((mod) => ({ default: mod.MailBodyComposer }))
)

function newDraftClientToken() {
  return typeof crypto !== "undefined" && "randomUUID" in crypto
    ? crypto.randomUUID()
    : `${Date.now()}-${Math.random().toString(36).slice(2)}`
}

function composeMessageBody(body: ComposerValue, quotedText: string, quotedHtml: string) {
  return {
    text: quotedText ? `${body.text}\n\n${quotedText}` : body.text,
    html: [body.html || plainTextToHtml(body.text), quotedHtml].filter(Boolean).join(""),
  }
}

// 保留 Radix 关闭动画和焦点恢复。弹窗保持关闭时，输入不必重建隐藏的表单。
// 打开期间每次都接收最新回调，避免发送或保存旧的草稿快照。
function remainsClosed(previous: { open: boolean }, next: { open: boolean }) {
  return !previous.open && !next.open
}
const MemoScheduleSendDialog = React.memo(ScheduleSendDialog, remainsClosed)
const MemoConfirmDialog = React.memo(ConfirmDialog, remainsClosed)

const emptyContacts: React.ComponentProps<typeof RecipientInput>["contacts"] = []
const MemoRecipientInput = React.memo(RecipientInput)

// Radix Select 即使收起仍会挂载所有邮箱选项。输入收件人时复用整个发件栏。
const SenderField = React.memo(function SenderField({
  composeMailboxes,
  selectedMailbox,
  senderLocked,
  changeSenderMailbox,
}: {
  composeMailboxes: Mailbox[]
  selectedMailbox?: Mailbox
  senderLocked: boolean
  changeSenderMailbox: (id: string) => void
}) {
  useUiLanguage()
  return (
    <ComposeField label={uiText("发件邮箱")}>
      {(composeMailboxes.length > 1 || (!selectedMailbox && composeMailboxes.length > 0)) &&
      !senderLocked ? (
        <Select value={selectedMailbox?.id || ""} onValueChange={changeSenderMailbox}>
          <SelectTrigger
            className="h-9 min-w-0 flex-none rounded-md border border-border/50 bg-muted/70 px-2 shadow-none focus-visible:ring-1 focus-visible:ring-brand/20 sm:flex-1"
            aria-label={uiText("发件邮箱")}
          >
            <SelectValue placeholder={uiText("选择发件邮箱")} />
          </SelectTrigger>
          <SelectContent>
            {composeMailboxes.map((item) => (
              <SelectItem key={item.id} value={item.id}>
                {item.address}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      ) : (
        <Input
          value={selectedMailbox?.address || uiText("未选择")}
          readOnly
          className="h-9 min-w-0 flex-none rounded-md border border-border/50 bg-muted/70 px-2 shadow-none focus-visible:ring-1 focus-visible:ring-brand/20 sm:flex-1"
        />
      )}
    </ComposeField>
  )
})

export function ComposeDialog({
  mailbox,
  mailboxes,
  open,
  draft,
  limits,
  canSend,
  canManageDrafts,
  canSchedule,
  canManageSignatures,
  canUseContacts,
  onOpenChange,
  onSent,
}: {
  mailbox?: Mailbox
  // 可在「发件邮箱」下拉里选择的邮箱（只应传可发送的自有邮箱）。
  mailboxes?: Mailbox[]
  open: boolean
  draft?: ComposeDraft
  limits?: PermissionLimits
  canSend: boolean
  canManageDrafts: boolean
  canSchedule: boolean
  canManageSignatures: boolean
  canUseContacts: boolean
  onOpenChange: (v: boolean) => void
  onSent: (result: "sent" | "scheduled", mailboxId?: string) => void
}) {
  const composeMailboxes = React.useMemo(() => {
    if (mailboxes) return mailboxes
    return mailbox ? [mailbox] : []
  }, [mailboxes, mailbox])
  const [selectedMailboxId, setSelectedMailboxId] = React.useState(
    draft?.mailboxId || mailbox?.id || composeMailboxes[0]?.id || ""
  )
  // 列表刷新可能移除正在使用的发件邮箱。保留内容，等待用户显式改选。
  const selectedMailbox = React.useMemo(
    () => composeMailboxes.find((item) => item.id === selectedMailboxId),
    [composeMailboxes, selectedMailboxId]
  )
  const senderLocked = Boolean(draft?.id)
  useUiLanguage()

  const qc = useQueryClient()
  const initialFiles = React.useMemo(() => draft?.files || [], [draft?.files])
  const [files, setFiles] = React.useState<File[]>(initialFiles)
  // Keep consecutive file intake events on the latest snapshot before React renders.
  const filesRef = React.useRef(files)
  const [fileRemoval, setFileRemoval] = React.useState<ReturnType<typeof removeDraftFiles>>()
  const formRef = React.useRef<HTMLFormElement>(null)
  // 草稿/原邮件里成功下载的附件与用户后来新增的文件要分开：同名附件里坏了一个时，
  // 已成功下载的另一个同名文件不能把缺件告警清掉。新增文件按个数逐个抵消同名缺件。
  const originalFiles = React.useMemo(() => new Set(initialFiles), [initialFiles])
  const [originalsReplaced, setOriginalsReplaced] = React.useState(false)
  const missingAttachments = React.useMemo(() => {
    if (originalsReplaced) return []
    return resolveMissingAttachments(
      draft?.missingAttachments || [],
      addedDraftFileNames(files, originalFiles)
    )
  }, [draft?.missingAttachments, files, originalFiles, originalsReplaced])
  const attachmentsDetailUnavailable = Boolean(draft?.attachmentsDetailUnavailable)
  const [draftId, setDraftId] = React.useState(draft?.id || "")
  const [toValue, setToValue] = React.useState(draft?.to || "")
  const [ccValue, setCcValue] = React.useState(draft?.cc || "")
  const [bccValue, setBccValue] = React.useState(draft?.bcc || "")
  const undoRecipientsRef = React.useRef<HTMLButtonElement>(null)
  const [previousRecipients, setPreviousRecipients] = React.useState<{
    to: string
    cc: string
    bcc: string
    showCc: boolean
    showBcc: boolean
  }>()
  const [subjectValue, setSubjectValue] = React.useState(() =>
    singleLineSubject(draft?.subject || "")
  )
  const [draftStatus, setDraftStatus] = React.useState<
    "idle" | "saving" | "saved" | "partial" | "error" | "conflict" | "protected"
  >("idle")
  const [lastSavedAt, setLastSavedAt] = React.useState<Date | null>(null)
  const [scheduleDialogOpen, setScheduleDialogOpen] = React.useState(false)
  const [sendIntent, setSendIntent] = React.useState<ComposeSendIntent | null>(null)
  const [fileDragActive, setFileDragActive] = React.useState(false)
  const fileDragDepthRef = React.useRef(0)
  const sendStartedRef = React.useRef(false)
  const preparingRef = React.useRef(false)
  const [preparing, setPreparing] = React.useState(false)
  function setPreparingSend(value: boolean) {
    preparingRef.current = value
    setPreparing(value)
  }
  const prepareSeqRef = React.useRef(0)
  const sentRecipientsRef = React.useRef<Set<string>>(new Set())
  const lastSavedPayloadRef = React.useRef<DraftPayloadSnapshot | null>(null)
  const draftIdRef = React.useRef(draft?.id || "")
  const draftRevisionRef = React.useRef(new DraftRevision(draft?.imapModseq, draft?.attachmentIds))
  const overrideRequestRef = React.useRef<AbortController | null>(null)
  React.useLayoutEffect(() => {
    return () => {
      overrideRequestRef.current?.abort()
      overrideRequestRef.current = null
    }
  }, [open, draft?.key, selectedMailboxId, canManageDrafts])
  const latestDraftRef = React.useRef<{
    payload: DraftPayload
    recipients: ReturnType<typeof prepareDraftRecipients>
    hasContent: boolean
    incompleteOriginals: boolean
    files: File[]
  } | null>(null)
  // 保留完整文件快照。只有更新同一份草稿时，未修改的附件才可以省略。
  const lastSavedFilesRef = React.useRef<File[] | undefined>(draft?.id ? files : undefined)
  const savePromiseRef = React.useRef<Promise<boolean> | null>(null)
  const pendingSaveRef = React.useRef(false)
  // 草稿在另一端被删除后，自动保存会 404。只自动重建一次，避免权限/邮箱
  // 真的不存在时无限重试。
  const draftRecreateTriedRef = React.useRef(false)
  const attachmentFailureToastRef = React.useRef(false)
  // 编辑器切到另一封草稿/回信后，上一封的保存响应不能再改当前会话的
  // draftId 与状态（否则会把新草稿的 id 换成旧的，或触发错误的补存）。
  const composeSessionRef = React.useRef(0)
  const maxWaitTimerRef = React.useRef<number | null>(null)
  const dirtyRef = React.useRef(false)
  // 打开草稿/回信时编辑器会把 HTML 规范化（例如丢掉空的 <p><br></p>），这不
  // 是用户编辑。只有用户真的改过输入后，payload 差异才应该触发自动保存。
  const userEditedRef = React.useRef(false)
  // 等待关闭前的保存时仍可编辑。新操作只撤销关闭意图，不中断在途写入和补存。
  const interactionSeqRef = React.useRef(0)
  const markEdited = React.useCallback(() => {
    interactionSeqRef.current += 1
    userEditedRef.current = true
  }, [])
  const [showCc, setShowCc] = React.useState(Boolean(draft?.cc))
  const [showBcc, setShowBcc] = React.useState(Boolean(draft?.bcc))
  const recipientFieldToFocusRef = React.useRef<"cc" | "bcc" | null>(null)
  React.useLayoutEffect(() => {
    const field = recipientFieldToFocusRef.current
    if (!field) return
    recipientFieldToFocusRef.current = null
    formRef.current?.querySelector<HTMLInputElement>(`input[name="${field}"]`)?.focus()
  }, [showCc, showBcc])
  const [sendSeparately, setSendSeparately] = React.useState(false)
  const defaultSignature = useQuery({
    queryKey: ["signature", "default", selectedMailbox?.id],
    queryFn: () => api.defaultSignature(selectedMailbox?.id),
    enabled: open && !!selectedMailbox?.id && canManageSignatures,
    staleTime: 60_000,
  })
  // 服务端上限随部署配置变化；公开设置取不到或尚未加载时回退到默认值。
  const publicSettings = useQuery({
    queryKey: ["public-settings"],
    queryFn: api.publicSettings,
    staleTime: 5 * 60_000,
  })
  const maxEncodedMessageBytes = resolveMaxEncodedMessageBytes(
    publicSettings.data?.maxOutboundMessageBytes
  )
  // 只在实际编辑地址时读取通讯录。权限撤回后也不能继续展示已有缓存。
  const [editingRecipients, setEditingRecipients] = React.useState(false)
  const contactsQuery = useQuery({
    queryKey: ["contacts"],
    queryFn: api.contacts,
    enabled: open && canUseContacts && editingRecipients,
    retry: false,
    staleTime: 60_000,
  })
  const contactList = canUseContacts ? (contactsQuery.data?.items ?? emptyContacts) : emptyContacts
  const signatureText = composeSignatureText(
    selectedMailbox?.id,
    open && canManageSignatures && defaultSignature.isSuccess,
    defaultSignature.data?.signature
  )
  const composerText = draft?.text ?? (signatureText ? `\n\n-- \n${signatureText}` : "")
  const draftSplit = React.useMemo(() => splitQuotedComposerHtml(draft?.html || ""), [draft?.html])
  const draftBody = React.useMemo(
    () =>
      draft?.html ? htmlComposerValue(draftSplit.html) : plainTextComposerValue(draft?.text ?? ""),
    [draft?.html, draft?.text, draftSplit.html]
  )
  const [quotedHtml, setQuotedHtml] = React.useState(draftSplit.quotedHtml)
  const [quotedText, setQuotedText] = React.useState(draftSplit.quotedText)
  const [body, setBody] = React.useState<ComposerValue>(() =>
    draft?.html || draft?.text !== undefined ? draftBody : plainTextComposerValue(composerText)
  )
  const activeMailboxId = selectedMailbox?.id
  const senderIdRef = React.useRef(activeMailboxId)
  const draftSaveAccessRef = React.useRef({ open, canManageDrafts, senderId: activeMailboxId })
  const deliveryAccessRef = React.useRef({ open, canSend, canSchedule })
  React.useLayoutEffect(() => {
    senderIdRef.current = activeMailboxId
    draftSaveAccessRef.current = { open, canManageDrafts, senderId: activeMailboxId }
    deliveryAccessRef.current = { open, canSend, canSchedule }
    return () => {
      draftSaveAccessRef.current = { ...draftSaveAccessRef.current, open: false }
      deliveryAccessRef.current = { open: false, canSend: false, canSchedule: false }
    }
  }, [activeMailboxId, open, canSend, canSchedule, canManageDrafts])
  const maxAttachmentBytes = attachmentLimitBytes(limits)
  const maxAttachmentText = maxAttachmentBytes > 0 ? formatBytes(maxAttachmentBytes) : "不限"
  const [initialClientToken] = React.useState(newDraftClientToken)
  const draftClientTokenRef = React.useRef(initialClientToken)
  // 另存草稿会换创建令牌。发送重试仍需沿用同一个幂等键。
  const sendClientTokenRef = React.useRef(draftClientTokenRef.current)
  const scheduleTokenRef = React.useRef(initialClientToken)
  const scheduleUncertainRef = React.useRef(false)
  const composed = React.useMemo(
    () => composeMessageBody(body, quotedText, quotedHtml),
    [body, quotedText, quotedHtml]
  )
  const to = React.useMemo(() => splitEmails(toValue), [toValue])
  const cc = React.useMemo(() => splitEmails(ccValue), [ccValue])
  const bcc = React.useMemo(() => splitEmails(bccValue), [bccValue])
  const ccCount = React.useMemo(() => new Set(cc.map(recipientKey)).size, [cc])
  const bccCount = React.useMemo(() => new Set(bcc.map(recipientKey)).size, [bcc])
  const draftRecipients = React.useMemo(
    () => prepareDraftRecipients({ to, cc, bcc }),
    [to, cc, bcc]
  )
  const exposedBcc = React.useMemo(
    () => (sendSeparately ? [] : visibleBccAddresses(draftRecipients.fields)),
    [sendSeparately, draftRecipients]
  )
  const groupBcc = React.useMemo(
    () => (sendSeparately ? null : groupBccInput(draftRecipients)),
    [sendSeparately, draftRecipients]
  )
  const deduplicated = React.useMemo(
    () => (sendSeparately || exposedBcc.length ? null : deduplicateVisibleRecipients({ to, cc })),
    [sendSeparately, exposedBcc.length, to, cc]
  )
  const bccWarning = exposedBcc.length
    ? uiText("有 {0} 个密送地址也在收件人或抄送栏中，其他收件人可以看到这些地址。", [
        exposedBcc.length,
      ])
    : ""
  const composePayload = React.useMemo<DraftPayload>(() => {
    return {
      mailboxId: activeMailboxId,
      to,
      // 折叠只是隐藏输入框，不是清空收件人。按显示状态决定 payload 会把
      // 已经填好的抄送/密送静默丢掉（发送、定时、自动保存三条路都一样）。
      cc,
      bcc,
      subject: subjectValue,
      text: composed.text,
      html: composed.html,
      clientToken: draftClientTokenRef.current,
      inReplyTo: draft?.inReplyTo,
      references: draft?.references,
    }
  }, [activeMailboxId, to, cc, bcc, subjectValue, composed, draft?.inReplyTo, draft?.references])
  const markDraftClean = React.useCallback(() => {
    dirtyRef.current = false
    if (maxWaitTimerRef.current !== null) {
      window.clearTimeout(maxWaitTimerRef.current)
      maxWaitTimerRef.current = null
    }
  }, [])
  // 所有自动保存都走这一个串行入口：
  // - 两次保存不会并发 POST 出两份草稿（第二次拿到第一次的 draftId）；
  // - 保存期间又有新输入时，等当前请求结束再补一次；
  // - 关闭对话框时同步发起最后一次保存，未落盘的正文不会丢。
  const flushDraft = React.useCallback(
    (overrideVersion?: number): Promise<boolean> => {
      if (!open || !canManageDrafts || sendStartedRef.current) return Promise.resolve(true)
      const latest = latestDraftRef.current
      if (!latest) return Promise.resolve(true)
      if (!latest.payload.mailboxId || latest.payload.mailboxId !== senderIdRef.current)
        return Promise.resolve(false)
      if (savePromiseRef.current) {
        // 在途请求可能即将改写基线，即使已撤销到旧值也必须等待它结束。
        pendingSaveRef.current = true
        return savePromiseRef.current
      }
      const revision = draftRevisionRef.current
      const plan = revision.planSave(overrideVersion)
      if (!plan) return Promise.resolve(false)
      const key = draftPayloadKey(latest.payload, draftIdRef.current)
      if (
        revision.canReuseSnapshot &&
        ((!latest.hasContent && !draftIdRef.current) ||
          (draftPayloadKeyEquals(key, lastSavedPayloadRef.current) &&
            latest.files === lastSavedFilesRef.current))
      ) {
        markDraftClean()
        return Promise.resolve(true)
      }
      const session = composeSessionRef.current
      const task = (async (): Promise<boolean> => {
        try {
          setDraftStatus("saving")
          // 关闭窗口也必须等这份文件快照编码完成，不能先把空附件数组存下去。
          // 既有草稿未动附件时继续省略字段，让服务端保留原附件。
          // 草稿允许收件人还没填完：格式明显不对的地址不提交（否则后端 400，正文也存不下），
          // 只把合法地址存进草稿；发送路径仍由 recipientsValid 拦截并提示。
          const basePayload: DraftPayload = {
            ...latest.payload,
            ...latest.recipients.fields,
            // 草稿被另一端删除时会在 404 分支换掉幂等键；latest.payload 是
            // 上一次渲染的快照，发送这一刻必须带当前 token，否则重建草稿会
            // 撞上已删除行的旧 token。
            clientToken: draftClientTokenRef.current,
          }
          if (draftIdRef.current && plan.baseModseq !== undefined) {
            basePayload.baseModseq = plan.baseModseq
          }
          const submittedId = draftIdRef.current
          const originalTarget = draftAttachmentTarget(draft?.id, submittedId)
          const preserveOriginals = !!originalTarget && latest.incompleteOriginals
          const preparedAttachments = await prepareDraftSave(
            () => ({ ...draftSaveAccessRef.current, session: composeSessionRef.current }),
            session,
            basePayload.mailboxId,
            () =>
              prepareDraftAttachments(
                latest.files,
                lastSavedFilesRef.current,
                preserveOriginals,
                fileToAttachment,
                maxAttachmentBytes
              )
          )
          if (!preparedAttachments) {
            if (composeSessionRef.current !== session) return true
            setDraftStatus(revision.conflicted ? "conflict" : "error")
            return false
          }
          const mailboxId = basePayload.mailboxId
          if (!mailboxId) throw new Error(uiText("请选择发件邮箱"))
          const checkSchedules = deliveryAccessRef.current.canSchedule
          const { saved, prepared } = await savePreparedDraft(
            basePayload,
            preparedAttachments,
            async (payload) => {
              function checkAccess() {
                const access = draftSaveAccessRef.current
                if (
                  composeSessionRef.current !== session ||
                  !access.open ||
                  !access.canManageDrafts ||
                  access.senderId !== mailboxId ||
                  (checkSchedules && !deliveryAccessRef.current.canSchedule) ||
                  draftIdRef.current !== submittedId
                )
                  throw new Error("写信窗口、发件邮箱或权限已变化，已停止保存。")
              }
              checkAccess()
              if (submittedId && deliveryAccessRef.current.canSchedule) {
                // 另一窗口创建排期不会递增草稿版本，补存前也必须重新查询。
                // 查询 404 不能当作草稿被删除。
                const schedules = await api.scheduledSends(mailboxId).catch(() => undefined)
                checkAccess()
                if (!deliveryAccessRef.current.canSchedule) throw new Error("定时发送权限已变化。")
                if (checkDraftSchedules(schedules?.items, mailboxId, submittedId)) {
                  revision.protectSchedule("linked")
                  throw new Error("原草稿已关联定时发送。")
                }
              }
              return revision.save(
                () => api.saveDraft(payload, submittedId || undefined),
                payload,
                submittedId
              )
            }
          )
          void refreshSavedDraft(qc, mailboxId, saved.id, {
            id: saved.threadId,
            newReply: !submittedId && Boolean(basePayload.inReplyTo || basePayload.references),
          })
          if (composeSessionRef.current !== session) return true
          const attachmentFilesSaved = prepared.saved
          if (!attachmentFilesSaved && !attachmentFailureToastRef.current) {
            attachmentFailureToastRef.current = true
            toast({
              title: uiText("草稿已保存，附件修改未保存"),
              description: prepared.overLimit
                ? uiText("附件数量或邮件大小超限，请删减附件后再保存。")
                : preserveOriginals
                  ? uiText("原附件未完整加载，请补齐缺失的附件后再保存。")
                  : uiText("无法读取附件，请重新添加附件后再保存。"),
            })
          }
          draftIdRef.current = saved.id
          setDraftId(saved.id)
          draftRecreateTriedRef.current = false
          lastSavedPayloadRef.current = draftPayloadKey(latest.payload, saved.id)
          // 正文可能在编码期间发生了变化，文件没有变化时无需再上传一次。
          if (attachmentFilesSaved) {
            lastSavedFilesRef.current = latest.files
            attachmentFailureToastRef.current = false
          }
          const current = latestDraftRef.current
          if (
            draft?.missingAttachments?.length &&
            confirmedDraftReplacement(originalTarget, prepared)
          ) {
            setOriginalsReplaced(true)
            // 用户可能在请求期间又删除了替补文件。finally 的补存先于下一次渲染，
            // 也必须按刚确认的完整附件组处理这次删除。
            if (current) current.incompleteOriginals = false
          }
          if (
            current &&
            current.files === latest.files &&
            (current.payload === latest.payload ||
              draftPayloadKeyEquals(
                draftPayloadKey(current.payload, saved.id),
                lastSavedPayloadRef.current
              ))
          ) {
            if (attachmentFilesSaved) {
              setLastSavedAt(new Date())
              setDraftStatus("saved")
              markDraftClean()
            } else {
              // 只保存了正文，关闭和离开页面仍需提示，不可丢掉未保存的附件。
              setDraftStatus("partial")
            }
          } else {
            // 保存期间用户还在输入：这次存的是旧快照，不能报「已保存」；
            // 保持 dirty 并补一次保存（由 finally 触发）。
            pendingSaveRef.current = true
          }
          return attachmentFilesSaved
        } catch (error) {
          if (composeSessionRef.current !== session) return true
          if (revision.requiresCopy) {
            setDraftStatus("protected")
            return false
          }
          if (
            error instanceof ApiError &&
            error.status === 404 &&
            draftIdRef.current &&
            !draftRecreateTriedRef.current
          ) {
            // 草稿被另一端删除（或定时发送到点删掉）。换一个幂等键、清掉
            // 死 id，下一次保存走创建接口，当前正文不会跟着消失。
            draftRecreateTriedRef.current = true
            // 若最后一个字段也已清空，补存会跳过创建，没有后续回执来结束「正在保存」。
            setDraftStatus("idle")
            setLastSavedAt(null)
            lastSavedPayloadRef.current = null
            lastSavedFilesRef.current = undefined
            draftIdRef.current = ""
            setDraftId("")
            draftRevisionRef.current = new DraftRevision()
            draftClientTokenRef.current = newDraftClientToken()
            pendingSaveRef.current = true
            return true
          }
          if (revision.conflicted) {
            setDraftStatus("conflict")
            if (overrideVersion !== undefined) {
              toast({ title: uiText("覆盖保存失败"), description: errorMessage(error) })
            }
          } else {
            setDraftStatus("error")
          }
          return false
        }
      })()
      savePromiseRef.current = task
      void task.finally(() => {
        if (savePromiseRef.current === task) savePromiseRef.current = null
        if (pendingSaveRef.current && composeSessionRef.current === session) {
          pendingSaveRef.current = false
          void flushDraft()
        }
      })
      return task
    },
    [
      open,
      canManageDrafts,
      qc,
      markDraftClean,
      draft?.id,
      draft?.missingAttachments?.length,
      maxAttachmentBytes,
    ]
  )

  function saveDraftNow() {
    if (preparingRef.current || sendStartedRef.current || savePromiseRef.current) return
    if (!canManageDrafts) {
      toast({ title: uiText("当前账号没有保存草稿的权限。") })
      return
    }
    if (!selectedMailbox) {
      toast({ title: uiText("请选择发件邮箱") })
      return
    }
    if (draftRevisionRef.current.conflicted) {
      toast({ title: uiText("草稿已在其他窗口修改") })
      return
    }
    if (!draftIdRef.current || draftRevisionRef.current.requiresCopy) {
      if (!latestDraftRef.current?.hasContent) {
        if (draftRecipients.invalid !== undefined) recipientsValid()
        else toast({ title: uiText("请先填写邮件内容") })
        return
      }
      if (draftRevisionRef.current.requiresCopy) {
        // 旧令牌在创建接口也会命中原草稿。新副本必须重新上传附件，并隔离后续排期批次。
        draftIdRef.current = ""
        setDraftId("")
        draftRevisionRef.current = new DraftRevision()
        draftClientTokenRef.current = newDraftClientToken()
        scheduleTokenRef.current = newDraftClientToken()
        lastSavedFilesRef.current = undefined
        setLastSavedAt(null)
      }
      // 预填的回信和转发内容也是可手动保存的。仅新建时解除初始化基线，
      // 已有草稿保持原版本和附件策略，避免仅因编辑器格式化而重写。
      markEdited()
      dirtyRef.current = true
      lastSavedPayloadRef.current = null
    } else if (!dirtyRef.current) {
      toast({
        title: uiText(
          draftRecipients.invalid === undefined ? "草稿没有新修改" : "部分收件人未保存"
        ),
      })
      return
    }
    void flushDraft()
  }

  function closeWithoutSaving() {
    setSendIntent({
      title: uiText("草稿未保存"),
      description: {
        key: "",
        lines: [
          draftRevisionRef.current.linkedSchedule
            ? "原草稿已关联定时发送。请返回另存草稿，仍然关闭会丢失这次修改。"
            : draftRevisionRef.current.scheduleProtected
              ? "定时发送结果尚未确认，自动保存已暂停。可返回另存草稿，仍然关闭会丢失这次修改。"
              : "自动保存没有成功。仍然关闭会丢失这次修改。",
        ],
      },
      confirmText: "仍然关闭",
      onConfirm: () => onOpenChange(false),
    })
  }

  async function requestClose() {
    if (sendStartedRef.current) return
    // 关闭确认期间不能让迟到的版本查询触发覆盖。取消关闭后仍可再次选择覆盖。
    overrideRequestRef.current?.abort()
    overrideRequestRef.current = null
    if (preparingRef.current) {
      // 准备/编码附件期间点取消或关窗：递增代次作废在途准备，完成时不会
      // 再落入确认框或发出这封邮件。
      prepareSeqRef.current += 1
      setPreparingSend(false)
    }
    if (!canManageDrafts && dirtyRef.current) {
      setSendIntent({
        title: uiText("草稿未保存"),
        description: { key: "", lines: ["当前账号没有保存草稿的权限。仍然关闭会丢失这次修改。"] },
        confirmText: "仍然关闭",
        onConfirm: () => onOpenChange(false),
      })
      return
    }
    const closeSeq = ++prepareSeqRef.current
    const interaction = interactionSeqRef.current
    const current = () =>
      closeSeq === prepareSeqRef.current &&
      interaction === interactionSeqRef.current &&
      draftSaveAccessRef.current.open
    const result = await settleDraftBeforeClose(
      current,
      () => dirtyRef.current,
      () => savePromiseRef.current,
      flushDraft
    )
    if (!current() || result === "canceled") return
    if (result === "editing") {
      toast({ title: uiText("草稿仍在修改，请稍后再关闭。") })
      return
    }
    if (result === "failed") {
      if (draftRevisionRef.current.conflicted) {
        setSendIntent({
          title: uiText("草稿已在其他窗口修改"),
          description: {
            key: "",
            lines: ["继续关闭会丢失当前编辑器里的修改。可先点「覆盖保存」保留本次内容。"],
          },
          confirmText: "仍然关闭",
          onConfirm: () => onOpenChange(false),
        })
      } else closeWithoutSaving()
      return
    }
    // 副本重新打开时无法从服务端还原缺件提示，关闭前明确提示用户。
    const latest = latestDraftRef.current
    const incompleteCopy = isIncompleteDraftCopy(
      draft?.id,
      draftIdRef.current,
      latest?.incompleteOriginals
    )
    const invalidRecipients = latest?.recipients.invalid !== undefined
    if (incompleteCopy || invalidRecipients) {
      setSendIntent({
        title: uiText(incompleteCopy ? "附件保存失败" : "部分收件人未保存"),
        description: {
          key: "",
          lines: [
            ...(incompleteCopy
              ? ["草稿副本只保存了已加载的附件，缺失的原附件不会随副本保存。"]
              : []),
            ...(invalidRecipients
              ? ["关闭后会丢失格式不完整的收件人地址。可以返回写信窗口补全地址。"]
              : []),
          ],
        },
        confirmText: "仍然关闭",
        onConfirm: () => onOpenChange(false),
      })
      return
    }
    onOpenChange(false)
  }

  async function overrideDraftConflict() {
    const id = draftIdRef.current
    const session = composeSessionRef.current
    if (
      !id ||
      !draftRevisionRef.current.conflicted ||
      overrideRequestRef.current ||
      !canManageDrafts
    )
      return
    const controller = new AbortController()
    overrideRequestRef.current = controller
    try {
      const latest = await api.message(id, { markRead: false, signal: controller.signal })
      if (
        controller.signal.aborted ||
        session !== composeSessionRef.current ||
        id !== draftIdRef.current ||
        !draftRevisionRef.current.conflicted
      )
        return
      if (!matchesDraft(latest, senderIdRef.current, id)) {
        throw new Error(uiText("无法确认草稿版本，请重试。"))
      }
      if (!draftRevisionRef.current.verifyPreservedAttachments(latest)) {
        setDraftStatus("protected")
        return
      }
      // 冲突说明服务器已偏离旧快照，撤销到旧内容也必须写回。未改动的附件仍由服务器保留。
      lastSavedPayloadRef.current = null
      await flushDraft(latest.imapModseq)
    } catch (error) {
      if (!controller.signal.aborted) {
        toast({ title: uiText("覆盖保存失败"), description: errorMessage(error) })
      }
    } finally {
      if (overrideRequestRef.current === controller) overrideRequestRef.current = null
    }
  }

  function currentDeliveryState() {
    const access = deliveryAccessRef.current
    return {
      active: access.open,
      canSend: access.canSend,
      canSchedule: access.canSchedule,
      senderId: senderIdRef.current,
      draftConflict:
        draftRevisionRef.current.conflicted ||
        (!!draftIdRef.current && draftRevisionRef.current.unverified),
      linkedSchedule: draftRevisionRef.current.linkedSchedule,
    }
  }

  function verifyDelivery(mailboxId: string | undefined, scheduled: boolean) {
    return verifyDraftDelivery(
      currentDeliveryState,
      mailboxId,
      draftIdRef.current,
      scheduled,
      api.scheduledSends,
      () => {
        draftRevisionRef.current.protectSchedule("linked")
        setDraftStatus("protected")
      }
    )
  }

  const send = useMutation({
    mutationFn: async ({ payloads, separate }: { payloads: SendPayload[]; separate: boolean }) => {
      await verifyDelivery(payloads[0]?.mailboxId, false)
      const submit = guardComposeDelivery(currentDeliveryState, false, api.send)
      const sent: MailMessage[] = []
      const confirmedIds = new Set<string>()
      for (const payload of payloads) {
        // 「分别发送」逐个发，第 3 个失败时前 2 个已经发出。重试时跳过
        // 已成功的收件人，否则他们会收到第二封。
        const message = await submit(payload)
        if (!matchesSentMessage(message, payload) || confirmedIds.has(message.id)) {
          throw new Error(uiText("无法确认发送结果，请先检查已发送邮件。"))
        }
        confirmedIds.add(message.id)
        sent.push(message)
        if (separate) sentRecipientsRef.current.add(recipientKey(payload.to[0]))
      }
      return sent
    },
    onSuccess: async (sent, { separate }) => {
      const id = draftIdRef.current
      const mailboxId = sent[0]?.mailboxId
      const cleaned =
        !id ||
        (await cleanupSentDraft(
          id,
          mailboxId,
          draftRevisionRef.current.confirmedVersion,
          api,
          canSchedule ? api.scheduledSends : undefined,
          () => {
            const access = draftSaveAccessRef.current
            return (
              access.open &&
              access.canManageDrafts &&
              access.senderId === mailboxId &&
              deliveryAccessRef.current.canSchedule === canSchedule &&
              draftIdRef.current === id
            )
          }
        ))
      draftIdRef.current = ""
      toast({
        title: separate ? uiMessage("已分别发送 {0} 封邮件", [sent.length]) : uiText("发送成功"),
        description: cleaned
          ? undefined
          : uiText("未能确认原草稿可安全清理，请检查草稿箱和定时发送，无需重新发送。"),
      })
      sentRecipientsRef.current.clear()
      setFileRemoval(undefined)
      filesRef.current = []
      setFiles([])
      setDraftId("")
      dirtyRef.current = false
      onSent("sent", mailboxId)
    },
    onError: (e, { separate }) => {
      void refreshMailDelivery(qc)
      // 发信失败后必须解掉这个闸门，否则接下来的编辑再也不会自动存草稿。
      sendStartedRef.current = false
      setPreparingSend(false)
      void flushDraft()
      toast({
        title:
          separate && sentRecipientsRef.current.size
            ? uiMessage("部分发送失败，已有 {0} 个收件人发送成功", [sentRecipientsRef.current.size])
            : uiText("发送失败"),
        description: errorMessage(e),
      })
    },
  })
  const scheduleSend = useMutation({
    // 顺序提交，不是 Promise.all：分别定时发送时只有第一条排期挂 draftId，
    // 并发提交下第一条可能因草稿已被另一端删掉而 404，其余收件人的行照样落库；
    // 前端弹出「定时发送失败」，那些行却无人知道、到点会发出去。顺序提交后
    // 遇到失败就中止，并尝试撤回已创建的任务。
    mutationFn: async (payloads: ScheduleSendPayload[]) => {
      // 本窗口上次排期回执不明时，允许用户确认后按原批次幂等重试。
      const revision = draftRevisionRef.current
      // 另存或切换发件人会开始新批次，旧批次的不确定告警不能免除新草稿的排期检查。
      if (!scheduleUncertainRef.current || !revision.scheduleProtected) {
        await verifyDelivery(payloads[0]?.mailboxId, true)
      }
      await verifyScheduledDraft(currentDeliveryState, payloads[0], revision, api.message)
      return submitScheduledBatch(
        payloads,
        guardComposeDelivery(currentDeliveryState, true, api.scheduleSend),
        api.cancelScheduledSend,
        () => {
          scheduleTokenRef.current = newDraftClientToken()
        }
      )
    },
    onSuccess: (scheduled) => {
      sendStartedRef.current = true
      toast({
        title:
          scheduled.length > 1
            ? uiMessage("已分别定时发送 {0} 封（{1}）", [
                scheduled.length,
                { date: scheduled[0].sendAt },
              ])
            : uiMessage("已定时发送 {0}", [{ date: scheduled[0].sendAt }]),
      })
      setScheduleDialogOpen(false)
      setFileRemoval(undefined)
      filesRef.current = []
      setFiles([])
      // 新建排期只写 scheduled_sends。幂等重试可能已经在投递，沿用完整刷新。
      onSent(
        scheduled.every((item) => item.status === "pending") ? "scheduled" : "sent",
        scheduled[0]?.mailboxId
      )
    },
    onError: (e, payloads) => {
      sendStartedRef.current = false
      setPreparingSend(false)
      if (e instanceof ScheduleRollbackError) {
        scheduleUncertainRef.current = true
        draftRevisionRef.current.protectSchedule()
        setDraftStatus("protected")
        setScheduleDialogOpen(false)
        void refreshMailDelivery(qc)
      } else if (draftRevisionRef.current.conflicted || draftRevisionRef.current.requiresCopy) {
        setDraftStatus(draftRevisionRef.current.conflicted ? "conflict" : "protected")
        setScheduleDialogOpen(false)
      } else {
        void flushDraft()
      }
      void refreshDraftSchedules(qc, payloads[0]?.mailboxId)
      toast({
        title: uiText("定时发送失败"),
        description:
          e instanceof ScheduleRollbackError
            ? uiMessage(
                "有 {0} 个任务未能确认撤销，重试前请检查「定时发送」，以免重复发送。定时提交失败的原因是「{1}」。",
                [e.unconfirmed, e.message]
              )
            : errorMessage(e),
      })
    },
  })

  React.useEffect(() => {
    if (!open) return
    sendStartedRef.current = false
    setPreparingSend(false)
    prepareSeqRef.current += 1
    // 「分别发送」中途失败后这批收件人键会留在 ref 里，用来在同一个对话框内
    // 重试时跳过已发出的。换了新对话框（重新打开）就是新一次发送，必须清空，
    // 否则前几个收件人会被当成「已发送」静默跳过。
    sentRecipientsRef.current.clear()
    scheduleUncertainRef.current = false
    const nextShowCc = Boolean(draft?.cc)
    const nextShowBcc = Boolean(draft?.bcc)
    const nextSplit = draftSplit
    // 这里只用草稿本身初始化。默认签名是异步查回来的，以前把它拼进 composerText 又放进
    // 依赖数组 —— 签名一到就重跑这个 effect，把用户已经敲好的收件人/主题/正文清空。
    const nextBody = draftBody
    const nextQuotedHtml = nextSplit.quotedHtml
    const nextQuotedText = nextSplit.quotedText
    composeSessionRef.current += 1
    draftRecreateTriedRef.current = false
    attachmentFailureToastRef.current = false
    draftIdRef.current = draft?.id || ""
    draftRevisionRef.current = new DraftRevision(draft?.imapModseq, draft?.attachmentIds)
    latestDraftRef.current = null
    lastSavedFilesRef.current = draft?.id || !initialFiles.length ? initialFiles : undefined
    dirtyRef.current = false
    if (maxWaitTimerRef.current) {
      window.clearTimeout(maxWaitTimerRef.current)
      maxWaitTimerRef.current = null
    }
    lastSavedPayloadRef.current = null
    userEditedRef.current = false
    setDraftId(draft?.id || "")
    setSelectedMailboxId(draft?.mailboxId || mailbox?.id || composeMailboxes[0]?.id || "")
    setToValue(draft?.to || "")
    setCcValue(draft?.cc || "")
    setBccValue(draft?.bcc || "")
    setPreviousRecipients(undefined)
    setSubjectValue(singleLineSubject(draft?.subject || ""))
    setQuotedHtml(nextQuotedHtml)
    setQuotedText(nextQuotedText)
    setBody(nextBody)
    setDraftStatus("idle")
    setLastSavedAt(null)
    setShowCc(nextShowCc)
    setShowBcc(nextShowBcc)
    setSendSeparately(false)
    setOriginalsReplaced(false)
    setFileRemoval(undefined)
    filesRef.current = initialFiles
    setFiles(initialFiles)
    // 只按草稿身份重置编辑器；正文/主题是用户输入，故意不放进依赖数组。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [
    open,
    draft?.key,
    draft?.id,
    draft?.mailboxId,
    draft?.to,
    draft?.cc,
    draft?.bcc,
    draft?.subject,
    draft?.html,
    draft?.files,
  ])

  React.useEffect(() => {
    if (!open) return
    latestDraftRef.current = {
      payload: composePayload,
      recipients: draftRecipients,
      // 未填完的地址不会提交，不能单独触发空白草稿的创建。
      hasContent:
        files.length > 0 ||
        draftPayloadHasContent({ ...composePayload, ...draftRecipients.fields }),
      incompleteOriginals: missingAttachments.length > 0 || attachmentsDetailUnavailable,
      files,
    }
    if (!canManageDrafts && maxWaitTimerRef.current !== null) {
      window.clearTimeout(maxWaitTimerRef.current)
      maxWaitTimerRef.current = null
    }
    if (sendStartedRef.current) return
    const payloadKey = draftPayloadKey(composePayload, draftIdRef.current)
    const attachmentsUnchanged = files === lastSavedFilesRef.current
    if (!userEditedRef.current) {
      // 转发预载的附件和编辑器规范化的正文都不是用户修改。预载附件仍未上传，
      // 保持 lastSavedFilesRef 为 undefined，首次手动保存或实际编辑时要带上它们。
      lastSavedPayloadRef.current = payloadKey
      return
    }
    // 已保存的草稿清空最后一个字段也要写回。只有全新的空白信可以跳过。
    if (
      !savePromiseRef.current &&
      draftRevisionRef.current.canReuseSnapshot &&
      ((!draftIdRef.current && !latestDraftRef.current.hasContent) ||
        (draftPayloadKeyEquals(payloadKey, lastSavedPayloadRef.current) && attachmentsUnchanged))
    ) {
      markDraftClean()
      setDraftStatus((status) => (status === "error" || status === "partial" ? "idle" : status))
      return
    }
    dirtyRef.current = true
    setDraftStatus((status) => (status === "saved" || status === "partial" ? "idle" : status))
    if (!canManageDrafts || draftRevisionRef.current.requiresCopy) return
    // 连续打字会不断重置 5 秒防抖，以前可以一整天不落盘；这里加一条
    // 从第一次未保存改动起算的硬上限，最多 15 秒一定存一次。
    if (!maxWaitTimerRef.current) {
      maxWaitTimerRef.current = window.setTimeout(() => {
        maxWaitTimerRef.current = null
        void flushDraft()
      }, 15000)
    }
    const timer = window.setTimeout(() => void flushDraft(), 5000)
    return () => window.clearTimeout(timer)
  }, [
    open,
    markDraftClean,
    composePayload,
    draftRecipients,
    canManageDrafts,
    flushDraft,
    files,
    draft?.id,
    missingAttachments.length,
    attachmentsDetailUnavailable,
  ])

  // 有未保存内容时关标签页要拦一下，别让浏览器静默丢掉整封信。
  React.useEffect(() => {
    if (!open) return
    const handler = (event: BeforeUnloadEvent) => {
      if (sendStartedRef.current) return
      const latest = latestDraftRef.current
      if (
        !dirtyRef.current &&
        latest?.recipients.invalid === undefined &&
        !isIncompleteDraftCopy(draft?.id, draftIdRef.current, latest?.incompleteOriginals)
      )
        return
      event.preventDefault()
      event.returnValue = ""
    }
    window.addEventListener("beforeunload", handler)
    return () => window.removeEventListener("beforeunload", handler)
  }, [open, draft?.id])

  React.useEffect(
    () => () => {
      prepareSeqRef.current += 1
      if (maxWaitTimerRef.current) window.clearTimeout(maxWaitTimerRef.current)
    },
    []
  )

  function buildSendWarnings(attachmentsCount: number) {
    const warnings: string[] = []
    if (scheduleUncertainRef.current) {
      warnings.push(
        uiText("上次定时发送的结果尚未确认，请先检查定时发送列表。继续可能导致重复发送。")
      )
    }
    if (!showCc && ccCount) {
      warnings.push(uiText("抄送栏已折叠，仍会发给其中的 {0} 个地址。", [ccCount]))
    }
    if (!showBcc && bccCount) {
      warnings.push(uiText("密送栏已折叠，仍会发给其中的 {0} 个地址。", [bccCount]))
    }
    if (bccWarning) warnings.push(bccWarning)
    if (!subjectValue.trim()) warnings.push("这封邮件还没有主题。")
    if (!body.text.trim() && !htmlContainsMeaningfulContent(body.html))
      warnings.push("正文还是空的。")
    if (attachmentsCount === 0) {
      const mentionsAttachment = /附件|附上|attached|attachment/i
      if (mentionsAttachment.test(body.text) || mentionsAttachment.test(stripHtml(body.html)))
        warnings.push("正文提到了附件，但还没有添加附件。")
    }
    // 打开草稿/转发时下载失败的附件不在 files 里，发送出去就是缺件；确认框必须说出来。
    if (missingAttachments.length > 0)
      warnings.push(
        `${missingAttachments.length} 个附件无法加载，发送时不会包含：${missingAttachments.join("、")}。`
      )
    if (attachmentsDetailUnavailable)
      warnings.push("原邮件有附件，但附件明细尚未加载，发送时不会包含这些附件。")
    return warnings
  }

  function confirmOrRun(
    intent: Omit<ComposeSendIntent, "description"> & {
      warnings: string[]
      defaultDescription?: UiText
    }
  ) {
    if (intent.warnings.length === 0) {
      intent.onConfirm()
      return
    }
    setSendIntent({
      title: intent.title,
      description: {
        key: "",
        lines: [
          ...(intent.defaultDescription ? [intent.defaultDescription] : []),
          ...intent.warnings,
        ],
      },
      confirmText: intent.confirmText,
      onConfirm: intent.onConfirm,
    })
  }

  const editRecipients = React.useCallback(() => {
    markEdited()
    setPreviousRecipients(undefined)
    setEditingRecipients(true)
  }, [markEdited])
  // 仅保留最近一次批量改写前的原始输入。正文、主题和附件独立编辑，不参与撤销。
  const rememberRecipients = React.useCallback(() => {
    markEdited()
    setPreviousRecipients({ to: toValue, cc: ccValue, bcc: bccValue, showCc, showBcc })
  }, [markEdited, toValue, ccValue, bccValue, showCc, showBcc])
  function undoRecipientChange() {
    if (!previousRecipients || preparingRef.current || sendStartedRef.current) return
    markEdited()
    setToValue(previousRecipients.to)
    setCcValue(previousRecipients.cc)
    setBccValue(previousRecipients.bcc)
    setShowCc(previousRecipients.showCc)
    setShowBcc(previousRecipients.showBcc)
    setPreviousRecipients(undefined)
    formRef.current?.querySelector<HTMLInputElement>('input[name="to"]')?.focus()
  }
  function removeDuplicateRecipients() {
    if (preparingRef.current || sendStartedRef.current || !deduplicated) return
    rememberRecipients()
    const changedTo = deduplicated.to.length !== to.length
    if (changedTo) setToValue(deduplicated.to.join(", "))
    if (deduplicated.cc.length !== cc.length) setCcValue(deduplicated.cc.join(", "))
    if (changedTo) formRef.current?.querySelector<HTMLInputElement>('input[name="to"]')?.focus()
    else if (showCc) formRef.current?.querySelector<HTMLInputElement>('input[name="cc"]')?.focus()
    else {
      recipientFieldToFocusRef.current = "cc"
      setShowCc(true)
    }
  }
  function keepOnlyBcc() {
    if (preparingRef.current || sendStartedRef.current || !exposedBcc.length) return
    rememberRecipients()
    setToValue(removeVisibleBccCopies(toValue, exposedBcc))
    setCcValue(removeVisibleBccCopies(ccValue, exposedBcc))
    focusBcc()
  }
  function moveGroupToBcc() {
    if (preparingRef.current || sendStartedRef.current || !groupBcc) return
    rememberRecipients()
    setToValue("")
    setCcValue("")
    setBccValue(groupBcc.value)
    focusBcc()
  }
  function focusBcc() {
    if (showBcc) formRef.current?.querySelector<HTMLInputElement>('input[name="bcc"]')?.focus()
    else {
      recipientFieldToFocusRef.current = "bcc"
      setShowBcc(true)
    }
  }
  const removeQuote = React.useCallback(() => {
    markEdited()
    setQuotedHtml("")
    setQuotedText("")
  }, [markEdited])
  const removeFile = React.useCallback(
    (index: number | "all") => {
      if (preparingRef.current || sendStartedRef.current || filesRef.current !== files) return
      const change = removeDraftFiles(files, index)
      if (!change) return
      markEdited()
      setFileRemoval(change)
      filesRef.current = change.remaining
      setFiles(change.remaining)
    },
    [files, markEdited]
  )
  const renameFile = React.useCallback(
    (index: number, file: File, name: string) => {
      if (preparingRef.current || sendStartedRef.current || filesRef.current !== files) return false
      const next = renameDraftFile(files, index, file, name)
      if (!next) return false
      if (next !== files) {
        markEdited()
        setFileRemoval(undefined)
        filesRef.current = next
        setFiles(next)
      }
      return true
    },
    [files, markEdited]
  )
  const undoFileRemoval = React.useCallback(() => {
    if (preparingRef.current || sendStartedRef.current) return
    const restored = fileRemoval?.undo(filesRef.current)
    if (!restored) return
    markEdited()
    setFileRemoval(undefined)
    filesRef.current = restored
    setFiles(restored)
  }, [fileRemoval, markEdited])
  const addFiles = React.useCallback(
    (nextFiles: File[]) => {
      if (!nextFiles.length || preparingRef.current || sendStartedRef.current) return
      const currentFiles = filesRef.current
      const plan = planAttachmentAdditions(currentFiles, nextFiles, {
        maxCount: MAX_ATTACHMENT_COUNT,
        maxFileBytes: maxAttachmentBytes,
        maxTotalBytes: MAX_TOTAL_ATTACHMENT_BYTES,
      })
      if (plan.blockedBySize > 0) {
        toast({
          title: uiText("附件超过权限组上限"),
          description: uiMessage("当前单个附件上限 {0}", [maxAttachmentText]),
        })
      }
      if (plan.blockedByTotal > 0) {
        toast({
          title: uiText("附件总大小超限"),
          description: uiMessage("每封邮件附件合计最多 {0}，超出的文件未添加。", [
            formatBytes(MAX_TOTAL_ATTACHMENT_BYTES),
          ]),
        })
      }
      if (plan.blockedByCount > 0) {
        toast({
          title: uiText("附件数量已达上限"),
          description: uiMessage("每封邮件最多 {0} 个附件，多出的文件未添加。", [
            MAX_ATTACHMENT_COUNT,
          ]),
        })
      }
      if (plan.files.length > currentFiles.length) {
        markEdited()
        setFileRemoval(undefined)
        filesRef.current = plan.files
        setFiles(plan.files)
      }
    },
    [markEdited, maxAttachmentBytes, maxAttachmentText]
  )

  function attachmentsWithinLimit() {
    const problem = attachmentLimitProblem(files, {
      maxCount: MAX_ATTACHMENT_COUNT,
      maxFileBytes: maxAttachmentBytes,
      maxTotalBytes: MAX_TOTAL_ATTACHMENT_BYTES,
    })
    if (problem === "count") {
      toast({
        title: uiText("附件数量已达上限"),
        description: uiMessage("每封邮件最多 {0} 个附件，请先删掉多余的附件。", [
          MAX_ATTACHMENT_COUNT,
        ]),
      })
      return false
    }
    if (problem === "file-size") {
      toast({
        title: uiText("附件超过权限组上限"),
        description: uiMessage("当前单个附件上限 {0}", [maxAttachmentText]),
      })
      return false
    }
    if (problem === "total-size") {
      toast({
        title: uiText("附件总大小超限"),
        description: uiMessage("每封邮件附件合计最多 {0}，请删减后再发送。", [
          formatBytes(MAX_TOTAL_ATTACHMENT_BYTES),
        ]),
      })
      return false
    }
    const { text, html } = composed
    if (estimatedMIMEBytes(files, text, html) > maxEncodedMessageBytes) {
      toast({
        title: uiText("整封邮件大小超限"),
        description: uiMessage(
          "正文和附件编码后预计超过 {0}，请删减内容；确切大小以服务器校验为准。",
          [formatBytes(maxEncodedMessageBytes)]
        ),
      })
      return false
    }
    return true
  }

  const locateRecipient = React.useCallback(
    (range: RecipientRange) => {
      // 在当前用户操作内挂载折叠字段并聚焦，触屏设备也能直接唤起键盘。
      if (range.name === "cc" && !showCc) flushSync(() => setShowCc(true))
      if (range.name === "bcc" && !showBcc) flushSync(() => setShowBcc(true))
      const input = formRef.current?.elements.namedItem(range.name)
      if (input instanceof HTMLInputElement) {
        input.focus()
        input.setSelectionRange(range.start, range.end)
      }
    },
    [showCc, showBcc]
  )

  function recipientsValid() {
    if (!to.length && !cc.length && !bcc.length) {
      toast({ title: uiText("请至少填写一个收件人") })
      formRef.current?.querySelector<HTMLInputElement>('input[name="to"]')?.focus()
      return false
    }
    const { invalid } = draftRecipients
    if (invalid === undefined) return true
    toast({ title: uiText("收件人地址无效"), description: invalid })
    const range = recipientSelectionRange({ to: toValue, cc: ccValue, bcc: bccValue }, invalid)
    if (range) locateRecipient(range)
    return false
  }

  function prepareSend(sendAt?: string) {
    if (preparingRef.current || sendStartedRef.current) return
    if (!canSend || (sendAt && !canSchedule)) {
      reportDeliveryBlock("permission")
      return
    }
    if (!selectedMailbox) {
      toast({ title: uiText("请选择发件邮箱") })
      return
    }
    if (!recipientsValid() || !attachmentsWithinLimit()) return
    if (!sendSeparately && messageRecipientCount(composePayload) > MAX_RECIPIENTS_PER_MESSAGE) {
      toast({
        title: uiText("单封邮件最多可发送给 {0} 个收件人，请分批发送。", [
          MAX_RECIPIENTS_PER_MESSAGE,
        ]),
      })
      return
    }
    const recipients = uniqueRecipients(composePayload)
    const alreadySent = recipients.filter((address) =>
      sentRecipientsRef.current.has(recipientKey(address))
    ).length
    const retrySeparately = sendSeparately && !sendAt
    if (retrySeparately && alreadySent === recipients.length) {
      toast({ title: uiText("没有需要重新发送的收件人") })
      return
    }
    const deliveryCount = sendSeparately ? recipients.length : 1
    if (sendAt && deliveryCount > MAX_SCHEDULED_BATCH_ROWS) {
      toast({
        title: uiText("分别定时发送的收件人过多"),
        description: uiMessage("单批最多 {0} 个收件人，当前有 {1} 个，请分批定时发送。", [
          MAX_SCHEDULED_BATCH_ROWS,
          deliveryCount,
        ]),
      })
      return
    }
    // 告警只需要文件数量。用户确认前不读取附件，也不在确认框中保留整份 Base64。
    const multiple = deliveryCount > 1
    const warnings = buildSendWarnings(files.length)
    const mailboxId = selectedMailbox.id
    const seq = ++prepareSeqRef.current
    setPreparingSend(true)
    if (alreadySent && !retrySeparately) {
      warnings.push(
        uiText("其中 {0} 个收件人已分别发送成功，继续操作可能导致重复发送。", [alreadySent])
      )
    }
    confirmOrRun({
      title: sendAt
        ? multiple
          ? "确认分别定时发送？"
          : "确认定时发送？"
        : uiText("确认发送这封邮件？"),
      confirmText: sendAt
        ? multiple
          ? "继续分别定时发送"
          : "继续定时发送"
        : multiple
          ? "继续分别发送"
          : "继续发送",
      defaultDescription: sendAt ? uiMessage("发送时间：{0}", [{ date: sendAt }]) : undefined,
      warnings,
      onConfirm: () => void encodeAndSend(seq, mailboxId, sendAt),
    })
  }

  async function encodeAndSend(intent: number, mailboxId: string, sendAt?: string) {
    if (intent !== prepareSeqRef.current || !preparingRef.current || sendStartedRef.current) return
    const seq = ++prepareSeqRef.current
    setSendIntent(null)
    try {
      if (reportDeliveryBlock(deliveryBlock(seq, mailboxId, sendAt))) return
      const attachments = await Promise.all(files.map(fileToAttachment))
      if (seq !== prepareSeqRef.current) return
      await startDelivery(seq, { ...composePayload, mailboxId, attachments }, sendAt)
    } catch (error) {
      if (seq === prepareSeqRef.current && deliveryAccessRef.current.open) {
        setPreparingSend(false)
        toast({
          title: uiText(sendAt ? "定时发送失败" : "发送失败"),
          description: errorMessage(error),
        })
        void flushDraft()
      }
    }
  }

  function deliveryBlock(seq: number, mailboxId?: string, sendAt?: string) {
    const state = currentDeliveryState()
    return composeDeliveryBlock(
      {
        ...state,
        active: state.active && seq === prepareSeqRef.current && !sendStartedRef.current,
      },
      mailboxId,
      Boolean(sendAt)
    )
  }

  function reportDeliveryBlock(block: ReturnType<typeof deliveryBlock>) {
    if (!block) return false
    if (block === "inactive") return true
    setScheduleDialogOpen(false)
    setPreparingSend(false)
    if (block === "permission") {
      toast({ title: uiText("当前权限不允许发送，请检查权限后重试。") })
    } else if (block === "sender") {
      toast({ title: uiText("请选择发件邮箱") })
    } else if (block === "draft-scheduled") {
      toast({ title: uiText("原草稿已关联定时发送，请先核对排期并另存草稿。") })
    } else {
      toast({
        title: uiText("草稿已在其他窗口修改"),
        description: uiText("请先处理草稿冲突，再发送。"),
      })
    }
    return true
  }

  async function startDelivery(seq: number, payload: SendPayload, sendAt?: string) {
    // 等待在途保存确定最终草稿 ID。提交前再次核对权限、发件邮箱和草稿冲突。
    const block = await deliverAfterDraftSaves(
      () => deliveryBlock(seq, payload.mailboxId, sendAt),
      () => savePromiseRef.current,
      () => submitDelivery(payload, sendAt)
    )
    if (seq === prepareSeqRef.current && deliveryAccessRef.current.open) reportDeliveryBlock(block)
  }

  function submitDelivery(payload: SendPayload, sendAt?: string) {
    sendStartedRef.current = true
    setPreviousRecipients(undefined)
    const token = sendClientTokenRef.current
    const current = { ...payload, clientToken: token }
    if (sendAt) {
      scheduleSend.mutate(
        scheduledRecipientPayloads(
          current,
          sendSeparately,
          scheduleTokenRef.current,
          draftIdRef.current,
          sendAt
        )
      )
    } else {
      send.mutate(
        composeSendSubmission(
          separateRecipientPayloads(current, sendSeparately, token, sentRecipientsRef.current),
          sendSeparately
        )
      )
    }
  }

  const changeSenderMailbox = React.useCallback(
    (nextId: string) => {
      if (!nextId || nextId === selectedMailboxId || preparingRef.current || senderLocked) return
      // 即使首次创建还没有返回 ID，也必须隔离旧请求及其补存和版本号。
      composeSessionRef.current += 1
      prepareSeqRef.current += 1
      savePromiseRef.current = null
      pendingSaveRef.current = false
      draftIdRef.current = ""
      draftRevisionRef.current = new DraftRevision()
      draftRecreateTriedRef.current = false
      draftClientTokenRef.current = newDraftClientToken()
      scheduleTokenRef.current = newDraftClientToken()
      lastSavedPayloadRef.current = null
      latestDraftRef.current = null
      lastSavedFilesRef.current = files.length ? undefined : files
      setDraftId("")
      setLastSavedAt(null)
      setDraftStatus("idle")
      setSelectedMailboxId(nextId)
    },
    [files, selectedMailboxId, senderLocked]
  )
  // 地址联想与分别发送选项不依赖主题、正文或自动保存状态。
  const recipientTotal = to.length + cc.length + bcc.length
  const addressReview = React.useMemo(() => {
    if (recipientTotal < 2) return null
    const fields = draftRecipients.fields
    const valid = fields.to.length + fields.cc.length + fields.bcc.length
    const distinct = uniqueRecipients(fields).length
    return (
      <RecipientReview
        to={toValue}
        cc={ccValue}
        bcc={bccValue}
        count={distinct}
        invalid={recipientTotal - valid}
        duplicates={valid - distinct}
        onLocate={locateRecipient}
        onRemove={(item) => {
          if (preparingRef.current || sendStartedRef.current) return
          const next = removeReviewedRecipient({ to: toValue, cc: ccValue, bcc: bccValue }, item)
          if (!next) {
            toast({ title: uiText("移除失败，请重新核对收件人") })
            return
          }
          // 剩下一项时核对面板会卸载，把键盘焦点交给撤销按钮。
          flushSync(() => {
            rememberRecipients()
            setToValue(next.to)
            setCcValue(next.cc)
            setBccValue(next.bcc)
          })
          undoRecipientsRef.current?.focus({ preventScroll: true })
        }}
        onMove={(item, target) => {
          if (preparingRef.current || sendStartedRef.current) return
          const moved = moveReviewedRecipient(
            { to: toValue, cc: ccValue, bcc: bccValue },
            item,
            target
          )
          if (!moved) {
            toast({ title: uiText("移动失败，请重新核对收件人") })
            return
          }
          rememberRecipients()
          // 先提交新值，再按新偏移选中目标，避免浏览器把选区截到旧输入末尾。
          flushSync(() => {
            setToValue(moved.fields.to)
            setCcValue(moved.fields.cc)
            setBccValue(moved.fields.bcc)
          })
          locateRecipient(moved.range)
        }}
      />
    )
  }, [
    recipientTotal,
    draftRecipients,
    toValue,
    ccValue,
    bccValue,
    locateRecipient,
    rememberRecipients,
  ])

  const addressFields = React.useMemo(
    () => (
      <>
        <ComposeField
          label={uiText("收件人")}
          action={
            <div className="flex shrink-0 flex-wrap items-center justify-start gap-1 text-sm sm:justify-end sm:gap-2">
              <Button
                type="button"
                variant="ghost"
                size="sm"
                aria-pressed={showCc}
                className={cn(
                  "h-8 px-2 font-normal",
                  showCc &&
                    "bg-brand-soft text-brand ring-1 ring-inset ring-brand/30 hover:text-brand"
                )}
                onClick={() => {
                  const next = !showCc
                  recipientFieldToFocusRef.current = next ? "cc" : null
                  setShowCc(next)
                }}
              >
                {ccCount ? uiText("抄送 ({0})", [ccCount]) : uiText("抄送")}
              </Button>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                aria-pressed={showBcc}
                className={cn(
                  "h-8 px-2 font-normal",
                  showBcc &&
                    "bg-brand-soft text-brand ring-1 ring-inset ring-brand/30 hover:text-brand"
                )}
                onClick={() => {
                  const next = !showBcc
                  recipientFieldToFocusRef.current = next ? "bcc" : null
                  setShowBcc(next)
                }}
              >
                {bccCount ? uiText("密送 ({0})", [bccCount]) : uiText("密送")}
              </Button>
              <span className="mx-0.5 h-4 w-px bg-border" aria-hidden="true" />
              <div className="flex items-center gap-2 px-1 py-1">
                <Checkbox
                  id="compose-send-separately"
                  checked={sendSeparately}
                  onCheckedChange={(value) => {
                    interactionSeqRef.current += 1
                    setSendSeparately(value === true)
                  }}
                />
                <Label
                  htmlFor="compose-send-separately"
                  className="cursor-pointer text-sm font-normal"
                >
                  {uiText("分别发送")}
                </Label>
              </div>
            </div>
          }
        >
          <MemoRecipientInput
            name="to"
            placeholder={uiText("邮箱地址，多个用逗号分隔")}
            ariaLabel={uiText("收件人")}
            value={toValue}
            onChange={setToValue}
            onEdited={editRecipients}
            contacts={contactList}
          />
        </ComposeField>
        {showCc && (
          <ComposeField label={uiText("抄送")}>
            <MemoRecipientInput
              name="cc"
              ariaLabel={uiText("抄送")}
              placeholder="cc@example.com"
              value={ccValue}
              onChange={setCcValue}
              onEdited={editRecipients}
              contacts={contactList}
            />
          </ComposeField>
        )}
        {showBcc && (
          <ComposeField label={uiText("密送")}>
            <MemoRecipientInput
              name="bcc"
              ariaLabel={uiText("密送")}
              placeholder="bcc@example.com"
              value={bccValue}
              onChange={setBccValue}
              onEdited={editRecipients}
              contacts={contactList}
            />
          </ComposeField>
        )}
      </>
    ),
    [
      bccCount,
      bccValue,
      ccCount,
      ccValue,
      contactList,
      editRecipients,
      sendSeparately,
      showBcc,
      showCc,
      toValue,
    ]
  )

  function handleComposeShortcut(event: React.KeyboardEvent<HTMLFormElement>) {
    const target = event.target
    if (
      event.defaultPrevented ||
      !(event.ctrlKey || event.metaKey) ||
      event.altKey ||
      event.shiftKey ||
      !(target instanceof HTMLElement) ||
      !event.currentTarget.contains(target)
    )
      return
    if (event.key.toLowerCase() === "s") {
      if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
      event.preventDefault()
      event.stopPropagation()
      if (!event.repeat) saveDraftNow()
      return
    }
    // ProseMirror 会把 Mod+Enter 解释为硬换行。只在正文里提前接管，
    // 收件框的 Enter 仍要先让联系人联想处理，Shift+Enter 保持换行。
    if (event.key === "Enter" && target.closest('.ProseMirror[contenteditable="true"]')) {
      event.stopPropagation()
      if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
      event.preventDefault()
      if (!event.repeat) prepareSend()
    }
  }

  function handleHeaderKeyDown(event: React.KeyboardEvent<HTMLFormElement>) {
    // 先让联系人联想消费 Enter。Portal 里的插入表单有自己的提交行为。
    if (
      event.defaultPrevented ||
      event.key !== "Enter" ||
      event.nativeEvent.isComposing ||
      event.nativeEvent.keyCode === 229
    )
      return
    if (
      (event.ctrlKey || event.metaKey) &&
      !event.altKey &&
      !event.shiftKey &&
      event.target instanceof HTMLElement &&
      event.currentTarget.contains(event.target)
    ) {
      event.preventDefault()
      if (!event.repeat) prepareSend()
      return
    }
    const input = event.target
    if (
      !(input instanceof HTMLInputElement) ||
      input.form !== event.currentTarget ||
      input.type === "file"
    )
      return
    event.preventDefault()
    if (event.repeat || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return
    const fields = Array.from(
      event.currentTarget.querySelectorAll<HTMLElement>(
        'input[name], .ProseMirror[contenteditable="true"]'
      )
    )
    fields[fields.indexOf(input) + 1]?.focus()
  }

  function handleHeaderPaste(event: React.ClipboardEvent<HTMLFormElement>) {
    const input = event.target
    if (!(input instanceof HTMLInputElement) || input.form !== event.currentTarget) return
    if (event.defaultPrevented) return
    const update =
      input.name === "to"
        ? setToValue
        : input.name === "cc"
          ? setCcValue
          : input.name === "bcc"
            ? setBccValue
            : null
    if (!update && input.name !== "subject") return
    const text = event.clipboardData.getData("text/plain")
    const start = input.selectionStart ?? input.value.length
    const end = input.selectionEnd ?? input.value.length
    if (!update) {
      const subject = singleLineSubject(text)
      if (subject === text) return
      event.preventDefault()
      input.setRangeText(subject, start, end, "end")
      markEdited()
      setSubjectValue(input.value)
      return
    }
    const addresses = normalizeRecipientPaste(
      text,
      input.value.slice(0, start),
      input.value.slice(end)
    )
    if (addresses === text) return
    event.preventDefault()
    if (!addresses) return
    input.setRangeText(addresses, start, end, "end")
    editRecipients()
    update(input.value)
  }

  function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault()
    // 插入链接、图片和日程的表单通过 Portal 渲染，提交仍会沿 React 树冒泡。
    if (e.target !== e.currentTarget) return
    void prepareSend()
  }
  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (next) onOpenChange(true)
        else requestClose()
      }}
    >
      <DialogContent
        className="flex h-dvh max-h-dvh w-screen max-w-none overflow-hidden rounded-none border-0 bg-background p-0 sm:h-auto sm:max-h-[92dvh] sm:w-[min(96vw,64rem)] sm:rounded-lg sm:border"
        aria-describedby={undefined}
        onEscapeKeyDown={(event) => {
          const input = event.target instanceof HTMLInputElement ? event.target : undefined
          if (keepComposerOnEscape(event, input)) event.preventDefault()
        }}
        onOpenAutoFocus={(event) => {
          if (!draft?.focusSubject) return
          const input = formRef.current?.elements.namedItem("subject")
          if (input instanceof HTMLInputElement) {
            event.preventDefault()
            input.focus()
          }
        }}
        onInteractOutside={(event) => event.preventDefault()}
        onPointerDownOutside={(event) => event.preventDefault()}
      >
        <form
          ref={formRef}
          key={draft?.key || "new"}
          className="relative flex min-h-0 min-w-0 flex-1 flex-col sm:max-h-[90dvh]"
          onSubmit={submit}
          onKeyDownCapture={handleComposeShortcut}
          onKeyDown={handleHeaderKeyDown}
          onPaste={handleHeaderPaste}
          onDragEnter={(event) => {
            if (
              !event.dataTransfer.types.includes("Files") ||
              preparingRef.current ||
              sendStartedRef.current ||
              !event.currentTarget.contains(event.target as Node)
            )
              return
            event.preventDefault()
            fileDragDepthRef.current += 1
            setFileDragActive(true)
          }}
          onDragOver={(event) => {
            if (
              !event.dataTransfer.types.includes("Files") ||
              preparingRef.current ||
              sendStartedRef.current
            )
              return
            event.preventDefault()
            event.dataTransfer.dropEffect = "copy"
          }}
          onDragLeave={(event) => {
            if (!event.dataTransfer.types.includes("Files")) return
            event.preventDefault()
            fileDragDepthRef.current = Math.max(0, fileDragDepthRef.current - 1)
            if (fileDragDepthRef.current === 0) setFileDragActive(false)
          }}
          onDropCapture={(event) => {
            // 在正文编辑器解析拖入的 HTML 前接管文件，防止同时插入正文和附件。
            if (!event.dataTransfer.types.includes("Files")) return
            event.preventDefault()
            event.stopPropagation()
            fileDragDepthRef.current = 0
            setFileDragActive(false)
            if (
              preparingRef.current ||
              sendStartedRef.current ||
              !event.currentTarget.contains(event.target as Node)
            )
              return
            addFiles(Array.from(event.dataTransfer.files))
          }}
        >
          {fileDragActive && (
            <div className="pointer-events-none absolute inset-2 z-50 flex items-center justify-center rounded-lg border-2 border-dashed border-brand bg-background/90 text-sm font-medium text-foreground">
              {uiText("拖放附件到此处")}
            </div>
          )}
          <DialogHeader className="shrink-0 border-b border-border/80 bg-muted/35 py-3 pr-12 pl-4 text-left sm:py-4 sm:pr-14 sm:pl-6">
            <DialogTitle className="flex min-w-0 flex-col gap-1 pr-0 sm:flex-row sm:items-center sm:justify-between sm:gap-4 sm:pr-0">
              <span className="flex shrink-0 items-center gap-2.5">
                <span
                  aria-hidden="true"
                  className="grid size-7 place-items-center rounded-md border border-brand/20 bg-brand-soft text-brand"
                >
                  <PenLine className="size-3.5" />
                </span>
                {draftId ? uiText("编辑草稿") : uiText("写信")}
              </span>
              <span
                role="status"
                className={cn(
                  "min-w-0 text-xs leading-5 font-normal",
                  draftStatus === "error" ||
                    draftStatus === "partial" ||
                    draftStatus === "conflict" ||
                    draftStatus === "protected"
                    ? "text-destructive"
                    : "text-muted-foreground"
                )}
              >
                {draftStatus === "protected" ? (
                  uiText(
                    draftRevisionRef.current.linkedSchedule
                      ? "原草稿已关联定时发送，已暂停自动保存，请另存草稿"
                      : draftRevisionRef.current.scheduleProtected
                        ? "定时发送结果未确认，已暂停自动保存"
                        : "草稿内容未确认，已暂停自动保存，请另存草稿"
                  )
                ) : draftStatus === "saving" ? (
                  uiText("正在保存草稿...")
                ) : draftStatus === "saved" && lastSavedAt ? (
                  draftRecipients.invalid !== undefined ? (
                    uiText("草稿已保存，格式不完整的收件人未保存")
                  ) : (
                    uiText("草稿已保存 {0}", [
                      lastSavedAt.toLocaleTimeString(getInitialLanguage(), {
                        hour: "2-digit",
                        minute: "2-digit",
                      }),
                    ])
                  )
                ) : draftStatus === "partial" ? (
                  uiText(
                    draftRecipients.invalid !== undefined
                      ? "附件修改和格式不完整的收件人未保存"
                      : "草稿已保存，附件修改未保存"
                  )
                ) : draftStatus === "error" ? (
                  uiText("草稿保存失败")
                ) : draftStatus === "conflict" ? (
                  <span className="inline-flex items-center gap-2">
                    {uiText("草稿已在其他窗口修改")}
                    <Button
                      type="button"
                      variant="link"
                      size="sm"
                      className="h-auto p-0 text-xs"
                      onClick={() => void overrideDraftConflict()}
                    >
                      {uiText("覆盖保存")}
                    </Button>
                  </span>
                ) : (
                  ""
                )}
              </span>
            </DialogTitle>
          </DialogHeader>
          <div inert={preparing} className="flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto">
            <SenderField
              composeMailboxes={composeMailboxes}
              selectedMailbox={selectedMailbox}
              senderLocked={senderLocked}
              changeSenderMailbox={changeSenderMailbox}
            />
            {addressFields}
            {previousRecipients && (
              <div className="flex shrink-0 items-center justify-between gap-2 border-b border-border/70 px-4 py-1 text-xs sm:px-6">
                <span role="status" className="text-muted-foreground">
                  {uiText("已调整收件人")}
                </span>
                <Button
                  ref={undoRecipientsRef}
                  type="button"
                  variant="link"
                  size="sm"
                  onClick={undoRecipientChange}
                >
                  <Undo2 />
                  {uiText("撤销收件人调整")}
                </Button>
              </div>
            )}
            {addressReview}
            {(bccWarning || deduplicated || groupBcc) && (
              <div
                className={cn(
                  "flex shrink-0 flex-wrap items-center gap-x-3 border-b border-border/70 px-4 py-1.5 text-xs sm:px-6",
                  bccWarning ? "bg-amber-500/10" : "bg-muted/40"
                )}
              >
                <span role="status" className="min-w-0 flex-1 basis-56">
                  {bccWarning ||
                    (deduplicated
                      ? uiText("收件人和抄送中有 {0} 项重复，去重时优先保留收件人栏中的地址。", [
                          deduplicated.removed,
                        ])
                      : uiText("所有收件人都能看到收件人和抄送栏中的 {0} 个地址。", [
                          groupBcc?.visibleCount,
                        ]))}
                </span>
                {(bccWarning || deduplicated) && (
                  <Button
                    type="button"
                    variant="link"
                    size="sm"
                    className="h-7 px-0 text-xs"
                    onClick={bccWarning ? keepOnlyBcc : removeDuplicateRecipients}
                  >
                    {uiText(bccWarning ? "重复地址仅保留密送" : "移除重复地址")}
                  </Button>
                )}
                {groupBcc && (
                  <Button
                    type="button"
                    variant="link"
                    size="sm"
                    className="h-7 px-0 text-xs"
                    onClick={moveGroupToBcc}
                  >
                    {uiText("全部移至密送并去重")}
                  </Button>
                )}
              </div>
            )}
            <ComposeField label={uiText("主题")}>
              <Input
                name="subject"
                aria-label={uiText("主题")}
                placeholder={uiText("输入主题")}
                value={subjectValue}
                onChange={(event) => {
                  markEdited()
                  setSubjectValue(singleLineSubject(event.target.value))
                }}
                className="h-9 min-w-0 flex-none rounded-md border border-border/50 bg-muted/70 px-2 shadow-none focus-visible:ring-1 focus-visible:ring-brand/20 sm:flex-1"
              />
            </ComposeField>
            <React.Suspense
              fallback={
                <div className="min-h-[330px] flex-auto shrink-0 bg-background sm:min-h-[420px]" />
              }
            >
              <MailBodyComposer
                defaultValue={composerText}
                initialDraftBody={draft?.html !== undefined ? draftBody : undefined}
                quotedHtml={quotedHtml}
                quotedText={quotedText}
                onRemoveQuote={removeQuote}
                files={files}
                missingAttachments={missingAttachments}
                attachmentsDetailUnavailable={attachmentsDetailUnavailable}
                signatureText={signatureText}
                maxAttachmentText={maxAttachmentText}
                onChange={setBody}
                onUserEdit={markEdited}
                onPickFiles={addFiles}
                onRemoveFile={removeFile}
                onRenameFile={renameFile}
                removedFiles={fileRemoval?.removed}
                onUndoFileRemoval={undoFileRemoval}
              />
            </React.Suspense>
          </div>
          <DialogFooter className="flex shrink-0 flex-row flex-wrap items-center justify-end gap-2 border-t border-border/80 bg-muted/35 px-4 pt-3 pb-[max(0.75rem,env(safe-area-inset-bottom))] sm:space-x-0 sm:px-6 sm:pt-4 sm:pb-4">
            {canManageDrafts && (
              <Button
                type="button"
                variant="ghost"
                className="mr-auto min-h-10 px-2"
                aria-keyshortcuts="Control+S Meta+S"
                title={uiText("保存草稿 (Ctrl/⌘ + S)")}
                disabled={
                  preparing ||
                  !selectedMailbox ||
                  draftStatus === "saving" ||
                  draftStatus === "conflict"
                }
                onClick={saveDraftNow}
              >
                {uiText(
                  draftStatus === "protected"
                    ? "另存草稿"
                    : draftStatus === "error" || draftStatus === "partial"
                      ? "重试保存"
                      : "存草稿"
                )}
              </Button>
            )}
            <Button
              type="button"
              variant="outline"
              className="min-h-10 px-3"
              disabled={send.isPending || scheduleSend.isPending}
              onClick={requestClose}
            >
              {uiText("取消")}
            </Button>
            {canSend && canSchedule && (
              <Button
                type="button"
                variant="outline"
                className="min-h-10 px-3"
                disabled={preparing || !selectedMailbox}
                onClick={() => {
                  // 定时弹窗会锁住焦点，先让用户就地修正地址。
                  if (recipientsValid()) {
                    interactionSeqRef.current += 1
                    setScheduleDialogOpen(true)
                  }
                }}
              >
                <Calendar className="h-4 w-4" />
                {uiText("定时")}
              </Button>
            )}
            {canSend && (
              <Button
                type="submit"
                className="min-h-10 px-4"
                disabled={preparing || !selectedMailbox}
                aria-keyshortcuts="Control+Enter Meta+Enter"
                title={uiText("发送 (Ctrl/⌘ + Enter)")}
              >
                <Send className="h-4 w-4" />
                {send.isPending ? uiText("发送中...") : uiText("发送")}
              </Button>
            )}
          </DialogFooter>
        </form>
        <MemoScheduleSendDialog
          open={scheduleDialogOpen}
          pending={preparing}
          onOpenChange={(next) => {
            if (sendStartedRef.current) return
            if (!next && preparingRef.current) {
              prepareSeqRef.current += 1
              setPreparingSend(false)
              setSendIntent(null)
            }
            setScheduleDialogOpen(next)
          }}
          onConfirm={prepareSend}
        />
        <MemoConfirmDialog
          open={!!sendIntent}
          title={sendIntent?.title || ""}
          description={sendIntent?.description}
          confirmText={sendIntent?.confirmText || uiText("继续")}
          pending={send.isPending || scheduleSend.isPending}
          onOpenChange={(nextOpen) => {
            if (!nextOpen) {
              setSendIntent(null)
              if (!sendStartedRef.current) setPreparingSend(false)
            }
          }}
          onConfirm={() => sendIntent?.onConfirm()}
        />
      </DialogContent>
    </Dialog>
  )
}

function attachmentLimitBytes(limits?: PermissionLimits) {
  const mb = limits?.maxAttachmentMb || 0
  return mb > 0 ? mb * 1024 * 1024 : 0
}
async function fileToAttachment(file: File) {
  const contentBase64 = await new Promise<string>((resolve, reject) => {
    const reader = new FileReader()
    reader.onerror = () => reject(reader.error || new Error("read failed"))
    reader.onload = () => {
      const result = typeof reader.result === "string" ? reader.result : ""
      const comma = result.indexOf(",")
      if (comma < 0) {
        reject(new Error("read failed"))
        return
      }
      resolve(result.slice(comma + 1))
    }
    reader.readAsDataURL(file)
  })
  return {
    filename: file.name,
    contentType: file.type || "application/octet-stream",
    contentBase64,
  }
}
