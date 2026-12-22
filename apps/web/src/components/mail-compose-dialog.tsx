import {
  type Language,
  type UiText,
  uiMessage,
  getInitialLanguage,
  uiText,
  useLanguage as useUiLanguage,
} from "@/lib/language"
import { ApiError, errorMessage } from "@/lib/ui-errors"
import * as React from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Node } from "@tiptap/core"
import { DOMParser as ProseMirrorDOMParser } from "@tiptap/pm/model"
import { EditorContent, useEditor } from "@tiptap/react"
import StarterKit from "@tiptap/starter-kit"
import LinkExtension from "@tiptap/extension-link"
import ImageExtension from "@tiptap/extension-image"
import TextAlign from "@tiptap/extension-text-align"
import Placeholder from "@tiptap/extension-placeholder"
import {
  BackgroundColor,
  Color,
  FontFamily,
  FontSize,
  TextStyle,
} from "@tiptap/extension-text-style"
import {
  AlignCenter,
  AlignLeft,
  AlignRight,
  Bold,
  Calendar,
  Check,
  ChevronDown,
  Code2,
  Eraser,
  Eye,
  Highlighter,
  Image,
  IndentDecrease,
  IndentIncrease,
  Italic,
  Link,
  List,
  ListOrdered,
  Minus,
  Paperclip,
  Plus,
  Quote,
  Redo2,
  Send,
  Signature,
  Smile,
  Strikethrough,
  Type,
  Underline,
  Undo2,
  X,
} from "lucide-react"
import {
  api,
  Mailbox,
  MailMessage,
  ScheduledSend,
  SendPayload,
  DraftPayload,
  type PermissionLimits,
} from "@/lib/api"
import { cn, formatBytes } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { RecipientInput } from "@/components/recipient-input"
import { Input } from "@/components/ui/input"
import { Badge } from "@/components/ui/badge"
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
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Separator } from "@/components/ui/separator"
import { ConfirmDialog } from "@/components/confirm-dialog"
import {
  type ComposerValue,
  escapeHtml,
  htmlComposerValue,
  htmlContainsMeaningfulContent,
  plainTextComposerValue,
  plainTextToHtml,
  plainTextToHtmlFragment,
  sanitizeComposerHtml,
} from "@/components/mail-content"
import {
  type ScheduleDraft,
  defaultScheduleStartValue,
  durationLabel,
  normalizeSchedule,
  reminderLabel,
  repeatLabel,
  scheduleToFile,
  scheduleTimeLabel,
} from "@/components/mail-schedule-utils"
import { MailHtmlFrame } from "@/components/mail-html-frame"
import { stripHtml } from "@/lib/mail-format"
import {
  composerFontOptions,
  composerFontSizeOptions,
  composerFontSizeValueByKey,
  composerEmojiOptions,
  composerMenuItemClass,
  composerHighlightColors,
  composerInitialHtml,
  composerTextColors,
  composerValueFromEditor,
  editorTextSelection,
  fontLabel,
  fontSizeLabel,
  normalizeFontName,
  normalizeFontSize,
  normalizeInsertUrl,
  selectedImageAttributes,
  splitQuotedComposerHtml,
} from "@/lib/composer-helpers"
import {
  draftPayloadKey,
  draftPayloadKeyEquals,
  type DraftPayloadSnapshot,
} from "@/lib/draft-payload-key"
import {
  scheduledRecipientPayloads,
  separateRecipientPayloads,
  splitEmails,
} from "@/lib/compose-recipients"
import {
  type InsertDialogState,
  type InsertDialogValue,
  ComposeField,
  InsertContentDialog,
  ScheduleSendDialog,
  ToolbarTextButton,
} from "@/components/mail-composer-parts"
import { useToast } from "@/hooks/use-toast"
import {
  resolveMissingAttachments,
  type ComposeDraft,
  type ComposeSendIntent,
} from "@/lib/compose-types"
import {
  MAX_ATTACHMENT_COUNT,
  MAX_TOTAL_ATTACHMENT_BYTES,
  attachmentLimitProblem,
  estimatedMIMEBytes,
  resolveMaxEncodedMessageBytes,
} from "@/lib/mail-size"

// 收件人基础格式校验（支持 `Name <addr>`），发送拦截与草稿过滤共用同一套规则；
// 完整校验仍以后端为准。
function isPlausibleRecipient(raw: string): boolean {
  const open = raw.lastIndexOf("<")
  const close = raw.lastIndexOf(">")
  const addr = (open >= 0 && close > open ? raw.slice(open + 1, close) : raw).trim()
  return /^[^\s@<>]+@[^\s@<>.]+(?:\.[^\s@<>.]+)+$/.test(addr)
}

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
  onOpenChange: (v: boolean) => void
  onSent: () => void
}) {
  const composeMailboxes = React.useMemo(() => {
    if (mailboxes && mailboxes.length > 0) return mailboxes
    return mailbox ? [mailbox] : []
  }, [mailboxes, mailbox])
  const [selectedMailboxId, setSelectedMailboxId] = React.useState(
    draft?.mailboxId || mailbox?.id || composeMailboxes[0]?.id || ""
  )
  const selectedMailbox = composeMailboxes.find((item) => item.id === selectedMailboxId) || mailbox
  const senderLocked = Boolean(draft?.id)
  useUiLanguage()

  const { toast } = useToast()
  const qc = useQueryClient()
  const [files, setFiles] = React.useState<File[]>(draft?.files || [])
  // 草稿/原邮件里成功下载的附件与用户后来新增的文件要分开：同名附件里坏了一个时，
  // 已成功下载的另一个同名文件不能把缺件告警清掉。新增文件按个数逐个抵消同名缺件。
  const originalFiles = React.useMemo(() => new Set(draft?.files || []), [draft?.files])
  const missingAttachments = React.useMemo(() => {
    const addedFileNames = files.filter((file) => !originalFiles.has(file)).map((file) => file.name)
    return resolveMissingAttachments(draft?.missingAttachments || [], addedFileNames)
  }, [draft?.missingAttachments, files, originalFiles])
  const attachmentsDetailUnavailable = Boolean(draft?.attachmentsDetailUnavailable)
  const [attachmentsTouched, setAttachmentsTouched] = React.useState(
    !draft?.id && Boolean(draft?.files?.length)
  )
  const [draftId, setDraftId] = React.useState(draft?.id || "")
  const [toValue, setToValue] = React.useState(draft?.to || "")
  const [ccValue, setCcValue] = React.useState(draft?.cc || "")
  const [bccValue, setBccValue] = React.useState(draft?.bcc || "")
  const [subjectValue, setSubjectValue] = React.useState(draft?.subject || "")
  const [draftStatus, setDraftStatus] = React.useState<
    "idle" | "saving" | "saved" | "error" | "conflict"
  >("idle")
  const [lastSavedAt, setLastSavedAt] = React.useState<Date | null>(null)
  // 自动保存过滤掉了格式不完整的收件人时提示用户，避免静默丢失。
  const [draftDroppedRecipients, setDraftDroppedRecipients] = React.useState(false)
  const [scheduleDialogOpen, setScheduleDialogOpen] = React.useState(false)
  const [sendIntent, setSendIntent] = React.useState<ComposeSendIntent | null>(null)
  const sendStartedRef = React.useRef(false)
  const preparingRef = React.useRef(false)
  const prepareSeqRef = React.useRef(0)
  const sentRecipientsRef = React.useRef<Set<string>>(new Set())
  const lastSavedPayloadRef = React.useRef<DraftPayloadSnapshot | null>(null)
  const draftIdRef = React.useRef(draft?.id || "")
  // 草稿 CAS 基线：打开草稿时来自服务端，之后每次保存成功用响应里的
  // imapModseq 更新。另一个标签页先保存过 → 服务端 409，停止自动保存并
  // 让用户显式选择覆盖，而不是后写整封覆盖先写。
  const draftBaseModSeqRef = React.useRef<number | undefined>(draft?.imapModseq)
  const draftConflictRef = React.useRef(false)
  const latestDraftRef = React.useRef<{
    payload: DraftPayload
    hasContent: boolean
    attachmentFiles?: File[]
  } | null>(null)
  const lastSavedFilesRef = React.useRef<File[] | undefined>(undefined)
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
  const [showCc, setShowCc] = React.useState(Boolean(draft?.cc))
  const [showBcc, setShowBcc] = React.useState(Boolean(draft?.bcc))
  const [sendSeparately, setSendSeparately] = React.useState(false)
  const defaultSignature = useQuery({
    queryKey: ["signature", "default", selectedMailbox?.id],
    queryFn: () => api.defaultSignature(selectedMailbox?.id),
    enabled: open && !!selectedMailbox?.id && canManageSignatures,
  })
  // 服务端上限随部署配置变化；公开设置取不到或尚未加载时回退到默认值。
  const publicSettings = useQuery({
    queryKey: ["public-settings"],
    queryFn: api.publicSettings,
  })
  const maxEncodedMessageBytes = resolveMaxEncodedMessageBytes(
    publicSettings.data?.maxOutboundMessageBytes
  )
  // 联系人联想：没有联系人权限的账号会 403，这里不该重试刷屏，直接空建议。
  const contactsQuery = useQuery({
    queryKey: ["contacts"],
    queryFn: api.contacts,
    enabled: open,
    retry: false,
    staleTime: 60_000,
  })
  const contactList = contactsQuery.data?.items || []
  const signatureText = defaultSignature.data?.signature?.content || ""
  const composerText =
    draft?.html ||
    (draft?.text !== undefined ? draft.text : signatureText ? `\n\n-- \n${signatureText}` : "")
  const draftSplit = React.useMemo(() => splitQuotedComposerHtml(draft?.html || ""), [draft?.html])
  const [quotedHtml, setQuotedHtml] = React.useState(draftSplit.quotedHtml)
  const [quotedText, setQuotedText] = React.useState(draftSplit.quotedText)
  const [body, setBody] = React.useState<ComposerValue>(() =>
    draft?.html ? htmlComposerValue(draftSplit.html) : plainTextComposerValue(composerText)
  )
  const activeMailboxId = selectedMailboxId || draft?.mailboxId || mailbox?.id || ""
  const maxAttachmentBytes = attachmentLimitBytes(limits)
  const maxAttachmentText = maxAttachmentBytes > 0 ? formatBytes(maxAttachmentBytes) : "不限"
  const draftClientTokenRef = React.useRef(newDraftClientToken())
  const composePayload = React.useMemo<DraftPayload>(() => {
    const composed = composeMessageBody(body, quotedText, quotedHtml)
    return {
      mailboxId: activeMailboxId,
      to: splitEmails(toValue),
      // 折叠只是隐藏输入框，不是清空收件人。按显示状态决定 payload 会把
      // 已经填好的抄送/密送静默丢掉（发送、定时、自动保存三条路都一样）。
      cc: splitEmails(ccValue),
      bcc: splitEmails(bccValue),
      subject: subjectValue,
      text: composed.text,
      html: composed.html,
      clientToken: draftClientTokenRef.current,
      inReplyTo: draft?.inReplyTo,
      references: draft?.references,
    }
  }, [
    activeMailboxId,
    toValue,
    ccValue,
    bccValue,
    subjectValue,
    body,
    quotedHtml,
    quotedText,
    draft?.inReplyTo,
    draft?.references,
  ])
  const hasDraftContent =
    open &&
    !!activeMailboxId &&
    (toValue.trim() ||
      ccValue.trim() ||
      bccValue.trim() ||
      subjectValue.trim() ||
      body.text.trim() ||
      body.html.trim() ||
      files.length > 0)
  function draftPayloadHasContent(payload: DraftPayload) {
    return (
      !!payload.mailboxId &&
      (payload.to.length > 0 ||
        payload.cc.length > 0 ||
        payload.bcc.length > 0 ||
        !!payload.subject.trim() ||
        !!payload.text.trim() ||
        !!payload.html.trim() ||
        (payload.attachments?.length || 0) > 0)
    )
  }

  // 所有自动保存都走这一个串行入口：
  // - 两次保存不会并发 POST 出两份草稿（第二次拿到第一次的 draftId）；
  // - 保存期间又有新输入时，等当前请求结束再补一次；
  // - 关闭对话框时同步发起最后一次保存，未落盘的正文不会丢。
  const flushDraft = React.useCallback((): Promise<boolean> => {
    if (!open || !canManageDrafts || sendStartedRef.current) return Promise.resolve(true)
    // 另一窗口已经保存过：在用户显式选择「覆盖保存」之前，自动保存一律停手。
    if (draftConflictRef.current) return Promise.resolve(false)
    const latest = latestDraftRef.current
    if (!latest || !latest.hasContent) return Promise.resolve(true)
    const key = draftPayloadKey(latest.payload, draftIdRef.current)
    if (
      draftPayloadKeyEquals(key, lastSavedPayloadRef.current) &&
      (!latest.attachmentFiles || latest.attachmentFiles === lastSavedFilesRef.current)
    )
      return Promise.resolve(true)
    if (savePromiseRef.current) {
      // 同一窗口的保存仍然串行：等这次请求结束再补一次，不并发 POST。
      pendingSaveRef.current = true
      return savePromiseRef.current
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
          to: (latest.payload.to || []).filter(isPlausibleRecipient),
          cc: (latest.payload.cc || []).filter(isPlausibleRecipient),
          bcc: (latest.payload.bcc || []).filter(isPlausibleRecipient),
          // 草稿被另一端删除时会在 404 分支换掉幂等键；latest.payload 是
          // 上一次渲染的快照，发送这一刻必须带当前 token，否则重建草稿会
          // 撞上已删除行的旧 token。
          clientToken: draftClientTokenRef.current,
        }
        if (draftIdRef.current && draftBaseModSeqRef.current !== undefined) {
          basePayload.baseModseq = draftBaseModSeqRef.current
        }
        const recipientCount = (list?: string[]) => (list || []).length
        setDraftDroppedRecipients(
          recipientCount(basePayload.to) +
            recipientCount(basePayload.cc) +
            recipientCount(basePayload.bcc) <
            recipientCount(latest.payload.to) +
              recipientCount(latest.payload.cc) +
              recipientCount(latest.payload.bcc)
        )
        let payload = basePayload
        let attachmentFilesSaved = true
        if (latest.attachmentFiles) {
          try {
            payload = {
              ...basePayload,
              attachments: await Promise.all(latest.attachmentFiles.map(fileToAttachment)),
            }
          } catch {
            attachmentFilesSaved = false
            // 附件读不出来（文件被移动、权限变化）不能连正文一起丢：这次只
            // 保存正文，服务端保留旧附件；下一次自动保存再重试附件。
            if (!attachmentFailureToastRef.current) {
              attachmentFailureToastRef.current = true
              toast({
                title: uiText("附件保存失败"),
                description: uiText("草稿只保存了正文，请重新添加附件后再发送。"),
              })
            }
            payload = basePayload
          }
        }
        if (sendStartedRef.current) return true
        const saved = await api.saveDraft(payload, draftIdRef.current || undefined)
        if (composeSessionRef.current !== session) return true
        if (sendStartedRef.current) {
          // 保存和发送撞在一起：这次写出来的是「正在发送的那封」的副本，删掉。
          await api.deleteDraft(saved.id).catch(() => {})
          return true
        }
        draftIdRef.current = saved.id
        setDraftId(saved.id)
        if (typeof saved.imapModseq === "number") draftBaseModSeqRef.current = saved.imapModseq
        draftRecreateTriedRef.current = false
        lastSavedPayloadRef.current = draftPayloadKey(latest.payload, saved.id)
        const current = latestDraftRef.current
        const stillCurrent =
          !!current &&
          current.payload === latest.payload &&
          current.attachmentFiles === latest.attachmentFiles
        if (stillCurrent) {
          // 附件这一刻已经随着草稿落到服务端了：把「动过附件」的标记清掉，之后只改
          // 正文的保存就省略 attachments 字段（服务端保留原附件）。不清的话每敲几个
          // 字都会把整份附件重新 base64 编码再 POST 一遍——10 MB 附件就是每次十几 MB。
          if (attachmentFilesSaved) {
            if (latest.attachmentFiles) {
              setAttachmentsTouched(false)
            }
            lastSavedFilesRef.current = latest.attachmentFiles
          }
          setLastSavedAt(new Date())
          setDraftStatus("saved")
          dirtyRef.current = false
          if (maxWaitTimerRef.current) {
            window.clearTimeout(maxWaitTimerRef.current)
            maxWaitTimerRef.current = null
          }
        } else {
          // 保存期间用户还在输入：这次存的是旧快照，不能报「已保存」；
          // 保持 dirty 并补一次保存（由 finally 触发）。
          pendingSaveRef.current = true
        }
        await Promise.all([
          qc.invalidateQueries({ queryKey: ["messages"] }),
          qc.invalidateQueries({ queryKey: ["folders"] }),
          qc.invalidateQueries({ queryKey: ["mail-stats"] }),
        ])
        return true
      } catch (error) {
        if (composeSessionRef.current !== session) return true
        if (error instanceof ApiError && error.status === 409) {
          // 另一个标签页/客户端先保存过。不能把当前内容标成已保存，也不能
          // 继续自动重试把对方的内容覆盖掉——等用户显式选择。
          draftConflictRef.current = true
          setDraftStatus("conflict")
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
          draftIdRef.current = ""
          setDraftId("")
          draftBaseModSeqRef.current = undefined
          draftClientTokenRef.current = newDraftClientToken()
          pendingSaveRef.current = true
          return true
        }
        setDraftStatus("error")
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
  }, [open, canManageDrafts, qc, toast])

  function closeWithoutSaving() {
    setSendIntent({
      title: uiText("草稿未保存"),
      description: {
        key: "",
        lines: ["自动保存没有成功。仍然关闭会丢失这次修改。"],
      },
      confirmText: "仍然关闭",
      onConfirm: () => onOpenChange(false),
    })
  }

  async function requestClose() {
    if (sendStartedRef.current) {
      onOpenChange(false)
      return
    }
    if (preparingRef.current) {
      // 准备/编码附件期间点取消或关窗：递增代次作废在途准备，完成时不会
      // 再落入确认框或发出这封邮件。
      prepareSeqRef.current += 1
      preparingRef.current = false
    }
    // 关闭前把所有未落盘内容写掉。第一次 await 可能只是正在进行中的旧请求；
    // 用户在这期间继续输入会保持 dirty，再补一次。任何一次失败都保持窗口
    // 打开并明确询问，不能像以前那样 fire-and-forget 关掉、失败无提示。
    for (let attempt = 0; attempt < 3; attempt++) {
      if (!dirtyRef.current || !latestDraftRef.current?.hasContent) break
      const saved = await flushDraft()
      if (!saved) {
        if (draftConflictRef.current) {
          setSendIntent({
            title: uiText("草稿已在其他窗口修改"),
            description: {
              key: "",
              lines: ["继续关闭会丢失当前编辑器里的修改。可先点「覆盖保存」保留本次内容。"],
            },
            confirmText: "仍然关闭",
            onConfirm: () => onOpenChange(false),
          })
          return
        }
        closeWithoutSaving()
        return
      }
    }
    if (dirtyRef.current && latestDraftRef.current?.hasContent) {
      closeWithoutSaving()
      return
    }
    onOpenChange(false)
  }

  async function overrideDraftConflict() {
    const id = draftIdRef.current
    if (!id) return
    try {
      // 取服务端当前版本作为新的 CAS 基线，再用当前编辑器内容覆盖保存。
      // 这是用户显式选择：先前的冲突提示已经说明另一个窗口改过这封草稿。
      const latest = await api.message(id, { markRead: false })
      draftBaseModSeqRef.current = latest.imapModseq
      draftConflictRef.current = false
      setDraftStatus("idle")
      void flushDraft()
    } catch (error) {
      toast({ title: uiText("覆盖保存失败"), description: errorMessage(error) })
    }
  }

  const send = useMutation({
    mutationFn: async (payloads: SendPayload[]) => {
      const sent: MailMessage[] = []
      for (const payload of payloads) {
        // 「分别发送」逐个发，第 3 个失败时前 2 个已经发出。重试时跳过
        // 已成功的收件人，否则他们会收到第二封。
        const key = payload.to.join(",")
        if (sentRecipientsRef.current.has(key)) continue
        sent.push(await api.send(payload))
        sentRecipientsRef.current.add(key)
      }
      return sent
    },
    onSuccess: async (sent, payloads) => {
      // 用 ref 而不是渲染时的 draftId：发送期间可能有一次自动保存刚把 id 换掉。
      if (draftIdRef.current) {
        try {
          await api.deleteDraft(draftIdRef.current)
        } catch {
          // The draft may already have been removed by another client.
        }
        draftIdRef.current = ""
      }
      toast({
        title:
          payloads.length > 1
            ? sent.length > 0
              ? uiMessage("已分别发送 {0} 封邮件", [sent.length])
              : uiText("没有需要重新发送的收件人")
            : uiText("发送成功"),
      })
      sentRecipientsRef.current.clear()
      setFiles([])
      setDraftId("")
      dirtyRef.current = false
      onSent()
    },
    onError: (e) => {
      // 发信失败后必须解掉这个闸门，否则接下来的编辑再也不会自动存草稿。
      sendStartedRef.current = false
      preparingRef.current = false
      void flushDraft()
      toast({ title: uiText("发送失败"), description: errorMessage(e) })
    },
  })
  const scheduleSend = useMutation({
    // 顺序提交，不是 Promise.all：分别定时发送时只有第一条排期挂 draftId，
    // 并发提交下第一条可能因草稿已被另一端删掉而 404，其余收件人的行照样落库；
    // 前端弹出「定时发送失败」，那些行却无人知道、到点会发出去。顺序提交后
    // 第一封失败就中止，并把已排上的撤回（撤销失败只记日志，不吞掉主错误）。
    mutationFn: async (payloads: (SendPayload & { draftId?: string; sendAt: string })[]) => {
      const scheduled: ScheduledSend[] = []
      try {
        for (const payload of payloads) {
          scheduled.push(await api.scheduleSend(payload))
        }
        return scheduled
      } catch (error) {
        await Promise.allSettled(scheduled.map((item) => api.cancelScheduledSend(item.id)))
        throw error
      }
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
      setFiles([])
      void Promise.all([
        qc.invalidateQueries({ queryKey: ["messages"] }),
        qc.invalidateQueries({ queryKey: ["folders"] }),
        qc.invalidateQueries({ queryKey: ["mail-stats"] }),
        qc.invalidateQueries({ queryKey: ["scheduled-sends"] }),
      ])
      onSent()
    },
    onError: (e) => {
      sendStartedRef.current = false
      preparingRef.current = false
      void flushDraft()
      // 顺序提交失败时 mutationFn 已把前面排上的撤回，这里刷新一次列表，
      // 别让「定时发送」页挂着已经不存在的排期。
      void qc.invalidateQueries({ queryKey: ["scheduled-sends"] })
      toast({ title: uiText("定时发送失败"), description: errorMessage(e) })
    },
  })

  React.useEffect(() => {
    if (!open) return
    sendStartedRef.current = false
    preparingRef.current = false
    // 「分别发送」中途失败后这批收件人键会留在 ref 里，用来在同一个对话框内
    // 重试时跳过已发出的。换了新对话框（重新打开）就是新一次发送，必须清空，
    // 否则前几个收件人会被当成「已发送」静默跳过。
    sentRecipientsRef.current.clear()
    const nextShowCc = Boolean(draft?.cc)
    const nextShowBcc = Boolean(draft?.bcc)
    const nextSplit = splitQuotedComposerHtml(draft?.html || "")
    // 这里只用草稿本身初始化。默认签名是异步查回来的，以前把它拼进 composerText 又放进
    // 依赖数组 —— 签名一到就重跑这个 effect，把用户已经敲好的收件人/主题/正文清空。
    const nextBody = draft?.html
      ? htmlComposerValue(nextSplit.html)
      : plainTextComposerValue(draft?.text ?? "")
    const nextQuotedHtml = nextSplit.quotedHtml
    const nextQuotedText = nextSplit.quotedText
    composeSessionRef.current += 1
    draftRecreateTriedRef.current = false
    attachmentFailureToastRef.current = false
    draftIdRef.current = draft?.id || ""
    draftBaseModSeqRef.current = draft?.imapModseq
    draftConflictRef.current = false
    latestDraftRef.current = null
    lastSavedFilesRef.current = undefined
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
    setSubjectValue(draft?.subject || "")
    setQuotedHtml(nextQuotedHtml)
    setQuotedText(nextQuotedText)
    setBody(nextBody)
    setDraftStatus("idle")
    setLastSavedAt(null)
    setShowCc(nextShowCc)
    setShowBcc(nextShowBcc)
    setSendSeparately(false)
    setFiles(draft?.files || [])
    setAttachmentsTouched(!draft?.id && Boolean(draft?.files?.length))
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
    mailbox?.id,
  ])

  React.useEffect(() => {
    if (!open) return
    latestDraftRef.current = {
      payload: composePayload,
      hasContent: draftPayloadHasContent(composePayload) || files.length > 0,
      attachmentFiles: attachmentsTouched ? files : undefined,
    }
    if (!hasDraftContent || !canManageDrafts || sendStartedRef.current) return
    const payloadKey = draftPayloadKey(composePayload, draftIdRef.current)
    const attachmentsUnchanged = !attachmentsTouched || files === lastSavedFilesRef.current
    if (!userEditedRef.current && attachmentsUnchanged) {
      // 还没动过任何输入：这一步只可能是编辑器对 draft HTML 的规范化
      // （空段落、引用块往返）。把它当成新基线，不触发保存。
      lastSavedPayloadRef.current = payloadKey
      return
    }
    if (draftPayloadKeyEquals(payloadKey, lastSavedPayloadRef.current) && attachmentsUnchanged)
      return
    dirtyRef.current = true
    setDraftStatus((status) => (status === "saved" ? "idle" : status))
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
    hasDraftContent,
    composePayload,
    canManageDrafts,
    flushDraft,
    files,
    attachmentsTouched,
  ])

  // 有未保存内容时关标签页要拦一下，别让浏览器静默丢掉整封信。
  React.useEffect(() => {
    if (!open) return
    const handler = (event: BeforeUnloadEvent) => {
      if (!dirtyRef.current || sendStartedRef.current) return
      event.preventDefault()
      event.returnValue = ""
    }
    window.addEventListener("beforeunload", handler)
    return () => window.removeEventListener("beforeunload", handler)
  }, [open])

  React.useEffect(
    () => () => {
      if (maxWaitTimerRef.current) window.clearTimeout(maxWaitTimerRef.current)
    },
    []
  )

  function buildSendWarnings(attachmentsCount: number) {
    const warnings: string[] = []
    const normalizedBody = `${body.text}\n${stripHtml(body.html)}`.toLowerCase()
    if (!subjectValue.trim()) warnings.push("这封邮件还没有主题。")
    if (!body.text.trim() && !htmlContainsMeaningfulContent(body.html))
      warnings.push("正文还是空的。")
    if (/(附件|附上|见附件|attached|attachment)/i.test(normalizedBody) && attachmentsCount === 0)
      warnings.push("正文提到了附件，但还没有添加附件。")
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

  function addFiles(nextFiles: File[]) {
    if (nextFiles.length === 0) return
    let totalBytes = files.reduce((sum, file) => sum + file.size, 0)
    let blockedBySize = 0
    let blockedByTotal = 0
    const allowed: File[] = []
    for (const file of nextFiles) {
      if (maxAttachmentBytes > 0 && file.size > maxAttachmentBytes) {
        blockedBySize++
        continue
      }
      if (totalBytes + file.size > MAX_TOTAL_ATTACHMENT_BYTES) {
        blockedByTotal++
        continue
      }
      allowed.push(file)
      totalBytes += file.size
    }
    if (blockedBySize > 0) {
      toast({
        title: uiText("附件超过权限组上限"),
        description: uiMessage("当前单个附件上限 {0}", [maxAttachmentText]),
      })
    }
    if (blockedByTotal > 0) {
      toast({
        title: uiText("附件总大小超限"),
        description: uiMessage("每封邮件附件合计最多 {0}，超出的文件未添加。", [
          formatBytes(MAX_TOTAL_ATTACHMENT_BYTES),
        ]),
      })
    }
    if (allowed.length > 0) {
      setAttachmentsTouched(true)
      const room = Math.max(0, MAX_ATTACHMENT_COUNT - files.length)
      if (allowed.length > room) {
        toast({
          title: uiText("附件数量已达上限"),
          description: uiMessage("每封邮件最多 {0} 个附件，多出的文件未添加。", [
            MAX_ATTACHMENT_COUNT,
          ]),
        })
      }
      setFiles((current) => {
        return [...current, ...allowed.slice(0, Math.max(0, MAX_ATTACHMENT_COUNT - current.length))]
      })
    }
  }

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
    const { text, html } = composeMessageBody(body, quotedText, quotedHtml)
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

  // 发送前逐个做基础格式校验（支持 `Name <addr>`），定位具体哪一个地址有问题（r03 BUG-008）。
  // 完整校验仍以后端为准，这里只拦截明显非法的输入。
  function firstInvalidRecipient(): string | null {
    const all = [...splitEmails(toValue), ...splitEmails(ccValue), ...splitEmails(bccValue)]
    for (const raw of all) {
      if (!isPlausibleRecipient(raw)) return raw
    }
    return null
  }

  function recipientsValid() {
    const invalid = firstInvalidRecipient()
    if (invalid === null) return true
    toast({ title: uiText("收件人地址无效"), description: invalid })
    return false
  }

  function hasAnyRecipient() {
    return (
      splitEmails(toValue).length + splitEmails(ccValue).length + splitEmails(bccValue).length > 0
    )
  }

  async function prepareSend() {
    if (!canSend) return
    if (!selectedMailbox) return
    // To 不再是 HTML required：只填抄送/密送也是合法邮件（后端与定时发送都支持）。
    // 改为业务校验，至少有一个收件人。
    if (!hasAnyRecipient()) {
      toast({ title: uiText("请至少填写一个收件人") })
      return
    }
    if (!recipientsValid()) return
    // 普通/定时共用同步锁，覆盖编码、确认和请求；失败或取消确认才释放。
    if (preparingRef.current || sendStartedRef.current) return
    if (!attachmentsWithinLimit()) return
    const seq = ++prepareSeqRef.current
    preparingRef.current = true
    try {
      await prepareSendPrepared(seq)
    } catch (error) {
      if (seq === prepareSeqRef.current) {
        preparingRef.current = false
        toast({ title: uiText("发送失败"), description: errorMessage(error) })
        void flushDraft()
      }
    }
  }

  async function prepareSendPrepared(seq: number) {
    if (!selectedMailbox) return
    const attachments = await Promise.all(files.map(fileToAttachment))
    if (seq !== prepareSeqRef.current) return
    // 收件人、主题、正文与幂等键统一取自 composePayload，避免与草稿保存路径漂移。
    const payload: SendPayload = { ...composePayload, mailboxId: selectedMailbox.id, attachments }
    const payloads = separateRecipientPayloads(payload, sendSeparately, draftClientTokenRef.current)
    confirmOrRun({
      title: uiText("确认发送这封邮件？"),
      confirmText: sendSeparately && payloads.length > 1 ? "继续分别发送" : "继续发送",
      warnings: buildSendWarnings(attachments.length),
      onConfirm: () => {
        if (sendStartedRef.current || seq !== prepareSeqRef.current) return
        sendStartedRef.current = true
        setSendIntent(null)
        send.mutate(payloads)
      },
    })
  }

  function changeSenderMailbox(nextId: string) {
    if (!nextId || nextId === selectedMailboxId) return
    setSelectedMailboxId(nextId)
    // 已经自动保存成草稿后换发件人：在旧邮箱留下旧草稿，本窗口按新邮箱另存，
    // 不能继续用旧草稿 ID 去更新另一个邮箱里的记录。
    if (draftIdRef.current) {
      draftIdRef.current = ""
      setDraftId("")
      draftBaseModSeqRef.current = undefined
      draftConflictRef.current = false
      latestDraftRef.current = null
    }
  }
  async function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (!selectedMailbox) {
      toast({ title: uiText("请选择发件邮箱") })
      return
    }
    await prepareSend()
  }
  async function scheduleAt(sendAt: string) {
    if (!canSchedule) return
    if (!selectedMailbox) {
      toast({ title: uiText("请选择发件邮箱") })
      return
    }
    if (!hasAnyRecipient()) {
      toast({ title: uiText("请至少填写一个收件人") })
      return
    }
    if (!recipientsValid()) return
    if (preparingRef.current || sendStartedRef.current) return
    if (!attachmentsWithinLimit()) return
    const seq = ++prepareSeqRef.current
    preparingRef.current = true
    try {
      await scheduleAtPrepared(sendAt, seq)
    } catch (error) {
      if (seq === prepareSeqRef.current) {
        preparingRef.current = false
        toast({ title: uiText("定时发送失败"), description: errorMessage(error) })
        void flushDraft()
      }
    }
  }

  async function scheduleAtPrepared(sendAt: string, seq: number) {
    if (!selectedMailbox) return
    const attachments = await Promise.all(files.map(fileToAttachment))
    if (seq !== prepareSeqRef.current) return
    // 收件人、主题、正文与幂等键统一取自 composePayload，避免与草稿保存路径漂移。
    const payload: SendPayload = { ...composePayload, mailboxId: selectedMailbox.id, attachments }
    // 分别发送 + 定时：每个收件人排一条，整批共享 batchId；draftId 只挂第一
    // 条（第一条发送后会移走草稿），其余排期靠 batchId 与草稿关联。
    const payloads = scheduledRecipientPayloads(
      payload,
      sendSeparately,
      draftClientTokenRef.current,
      draftIdRef.current || undefined,
      sendAt
    )
    confirmOrRun({
      title: payloads.length > 1 ? "确认分别定时发送？" : "确认定时发送？",
      confirmText: payloads.length > 1 ? "继续分别定时发送" : "继续定时发送",
      defaultDescription: uiMessage("发送时间：{0}", [{ date: sendAt }]),
      warnings: buildSendWarnings(attachments.length),
      onConfirm: () => {
        if (sendStartedRef.current || seq !== prepareSeqRef.current) return
        sendStartedRef.current = true
        setSendIntent(null)
        scheduleSend.mutate(payloads)
      },
    })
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
        className="flex h-dvh w-screen max-w-none overflow-hidden p-0 sm:h-auto sm:max-h-[92dvh] sm:w-[min(96vw,64rem)]"
        aria-describedby={undefined}
        onInteractOutside={(event) => event.preventDefault()}
        onPointerDownOutside={(event) => event.preventDefault()}
      >
        <form
          key={draft?.key || "new"}
          className="flex min-h-0 min-w-0 flex-1 flex-col sm:max-h-[90dvh]"
          onSubmit={submit}
        >
          <DialogHeader className="shrink-0 border-b border-border/70 px-4 py-3 text-left sm:px-6 sm:py-4">
            <DialogTitle className="flex min-w-0 flex-col gap-1 pr-8 sm:flex-row sm:items-center sm:justify-between sm:gap-4 sm:pr-6">
              <span>{draftId ? uiText("编辑草稿") : uiText("写信")}</span>
              <span
                className={cn(
                  "text-xs font-normal",
                  draftStatus === "error" || draftStatus === "conflict"
                    ? "text-destructive"
                    : "text-muted-foreground"
                )}
              >
                {draftStatus === "saving" ? (
                  uiText("正在保存草稿...")
                ) : draftStatus === "saved" && lastSavedAt ? (
                  draftDroppedRecipients ? (
                    uiText("草稿已保存，格式不完整的收件人未保存")
                  ) : (
                    uiText("草稿已保存 {0}", [
                      lastSavedAt.toLocaleTimeString(getInitialLanguage(), {
                        hour: "2-digit",
                        minute: "2-digit",
                      }),
                    ])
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
          <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto">
            <ComposeField label={uiText("发件邮箱")}>
              {composeMailboxes.length > 1 && !senderLocked ? (
                <Select value={selectedMailboxId} onValueChange={changeSenderMailbox}>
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
                      showCc && "bg-foreground/15 text-foreground ring-1 ring-inset ring-border"
                    )}
                    onClick={() => setShowCc((value) => !value)}
                  >
                    {uiText("抄送")}
                  </Button>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    aria-pressed={showBcc}
                    className={cn(
                      "h-8 px-2 font-normal",
                      showBcc && "bg-foreground/15 text-foreground ring-1 ring-inset ring-border"
                    )}
                    onClick={() => setShowBcc((value) => !value)}
                  >
                    {uiText("密送")}
                  </Button>
                  <span className="mx-0.5 h-4 w-px bg-border" aria-hidden="true" />
                  <div className="flex items-center gap-2 px-1 py-1">
                    <Checkbox
                      id="compose-send-separately"
                      checked={sendSeparately}
                      onCheckedChange={(value) => setSendSeparately(value === true)}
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
              <RecipientInput
                name="to"
                placeholder={uiText("邮箱地址，多个用逗号分隔")}
                ariaLabel={uiText("收件人")}
                value={toValue}
                onChange={setToValue}
                onEdited={() => {
                  userEditedRef.current = true
                }}
                contacts={contactList}
              />
            </ComposeField>
            {showCc && (
              <ComposeField label={uiText("抄送")}>
                <RecipientInput
                  name="cc"
                  placeholder="cc@example.com"
                  value={ccValue}
                  onChange={setCcValue}
                  onEdited={() => {
                    userEditedRef.current = true
                  }}
                  contacts={contactList}
                />
              </ComposeField>
            )}
            {showBcc && (
              <ComposeField label={uiText("密送")}>
                <RecipientInput
                  name="bcc"
                  placeholder="bcc@example.com"
                  value={bccValue}
                  onChange={setBccValue}
                  onEdited={() => {
                    userEditedRef.current = true
                  }}
                  contacts={contactList}
                />
              </ComposeField>
            )}
            <ComposeField label={uiText("主　题")}>
              <Input
                name="subject"
                placeholder={uiText("输入主题")}
                value={subjectValue}
                onChange={(event) => {
                  userEditedRef.current = true
                  // 主题是单行头字段：粘贴进来的换行统一替换为空格。
                  setSubjectValue(event.target.value.replace(/[\r\n]+/g, " "))
                }}
                className="h-9 min-w-0 flex-none rounded-md border border-border/50 bg-muted/70 px-2 shadow-none focus-visible:ring-1 focus-visible:ring-brand/20 sm:flex-1"
              />
            </ComposeField>
            <MailBodyComposer
              defaultValue={composerText}
              defaultHtml={draft?.html !== undefined ? draftSplit.html : undefined}
              quotedHtml={quotedHtml}
              quotedText={quotedText}
              onRemoveQuote={() => {
                userEditedRef.current = true
                setQuotedHtml("")
                setQuotedText("")
              }}
              files={files}
              missingAttachments={missingAttachments}
              attachmentsDetailUnavailable={attachmentsDetailUnavailable}
              signatureText={signatureText}
              maxAttachmentText={maxAttachmentText}
              onChange={setBody}
              onUserEdit={() => {
                userEditedRef.current = true
              }}
              onPickFiles={addFiles}
              onRemoveFile={(index) => {
                setAttachmentsTouched(true)
                setFiles((current) => current.filter((_, itemIndex) => itemIndex !== index))
              }}
            />
          </div>
          <DialogFooter className="flex shrink-0 flex-row flex-wrap justify-end gap-2 border-t border-border/70 bg-muted/20 px-4 pt-3 pb-[max(0.75rem,env(safe-area-inset-bottom))] sm:space-x-0 sm:px-6 sm:pt-4 sm:pb-4">
            <Button
              type="button"
              variant="outline"
              className="min-h-10 px-3"
              onClick={requestClose}
            >
              {uiText("取消")}
            </Button>
            {canSchedule && (
              <Button
                type="button"
                variant="outline"
                className="min-h-10 px-3"
                disabled={send.isPending || scheduleSend.isPending || !selectedMailbox}
                onClick={() => setScheduleDialogOpen(true)}
              >
                <Calendar className="h-4 w-4" />
                {uiText("定时")}
              </Button>
            )}
            {canSend && (
              <Button
                className="min-h-10 px-4"
                disabled={send.isPending || scheduleSend.isPending || !selectedMailbox}
              >
                <Send className="h-4 w-4" />
                {send.isPending ? uiText("发送中...") : uiText("发送")}
              </Button>
            )}
          </DialogFooter>
        </form>
        <ScheduleSendDialog
          open={scheduleDialogOpen}
          pending={scheduleSend.isPending}
          onOpenChange={setScheduleDialogOpen}
          onConfirm={scheduleAt}
        />
        <ConfirmDialog
          open={!!sendIntent}
          title={sendIntent?.title || ""}
          description={sendIntent?.description}
          confirmText={sendIntent?.confirmText || uiText("继续")}
          pending={send.isPending || scheduleSend.isPending}
          onOpenChange={(nextOpen) => {
            if (!nextOpen) {
              setSendIntent(null)
              if (!sendStartedRef.current) preparingRef.current = false
            }
          }}
          onConfirm={() => sendIntent?.onConfirm()}
        />
      </DialogContent>
    </Dialog>
  )
}

const ScheduleCardNode = Node.create({
  name: "scheduleCard",
  group: "block",
  atom: true,
  selectable: true,
  draggable: false,
  addAttributes() {
    return {
      title: { default: "" },
      time: { default: "" },
      duration: { default: "" },
      reminder: { default: "" },
      repeat: { default: "" },
      location: { default: "" },
      description: { default: "" },
    }
  },
  parseHTML() {
    return [{ tag: "div[data-schedule-card]" }]
  },
  renderHTML({ HTMLAttributes }) {
    const { title, time, duration, reminder, repeat, location, description } = HTMLAttributes
    const rows = [
      [uiText("时间"), time],
      [uiText("持续"), duration],
      [uiText("提醒"), reminder],
      [uiText("重复"), repeat],
      location ? [uiText("位置"), location] : undefined,
      description ? [uiText("描述"), description] : undefined,
    ].filter(Boolean) as string[][]
    return [
      "div",
      {
        "data-schedule-card": "true",
        style:
          "border:1px solid #d4d4d8;border-radius:8px;padding:14px 16px;margin:16px 0;background:#fafafa;",
      },
      [
        "div",
        { style: "font-weight:600;font-size:16px;margin-bottom:10px;" },
        title || uiText("日程"),
      ],
      ...rows.map(([label, value]) => [
        "div",
        { style: "margin:6px 0;" },
        ["span", { style: "color:#71717a;" }, `${label}：`],
        value,
      ]),
    ]
  },
})

function scheduleToNodeAttributes(schedule: ScheduleDraft, language: Language) {
  return {
    title: schedule.title,
    time: scheduleTimeLabel(schedule, language),
    duration: schedule.allDay
      ? uiText("全天", undefined, language)
      : uiText(durationLabel(schedule.durationMinutes), undefined, language),
    reminder: uiText(reminderLabel(schedule.reminderMinutes), undefined, language),
    repeat: uiText(repeatLabel(schedule.repeat), undefined, language),
    location: schedule.location,
    description: schedule.description,
  }
}

function MailBodyComposer({
  defaultValue,
  defaultHtml,
  quotedHtml,
  quotedText,
  onRemoveQuote,
  files,
  missingAttachments,
  attachmentsDetailUnavailable,
  signatureText,
  maxAttachmentText,
  onChange,
  onUserEdit,
  onPickFiles,
  onRemoveFile,
}: {
  defaultValue: string
  defaultHtml?: string
  quotedHtml?: string
  quotedText?: string
  onRemoveQuote?: () => void
  files: File[]
  missingAttachments: string[]
  attachmentsDetailUnavailable?: boolean
  signatureText: string
  maxAttachmentText: string
  onChange: (value: ComposerValue) => void
  onUserEdit?: () => void
  onPickFiles: (files: File[]) => void
  onRemoveFile: (index: number) => void
}) {
  const [composerLanguage] = useUiLanguage()

  const fileInputRef = React.useRef<HTMLInputElement>(null)
  const dirtyRef = React.useRef(false)
  const lastDefaultRef = React.useRef(`${defaultValue}\n${defaultHtml || ""}`)
  // 格式面板按需展开：默认收起，让写作面先于工具存在。
  const [formatOpen, setFormatOpen] = React.useState(false)
  const [scheduleOpen, setScheduleOpen] = React.useState(false)
  const [emojiOpen, setEmojiOpen] = React.useState(false)
  const [insertDialog, setInsertDialog] = React.useState<InsertDialogState | null>(null)
  const [previewOpen, setPreviewOpen] = React.useState(false)
  const [empty, setEmpty] = React.useState(!defaultValue.trim())
  const [selectionVersion, setSelectionVersion] = React.useState(0)
  const toolbarStateRef = React.useRef("")

  const editor = useEditor({
    extensions: [
      StarterKit.configure({ link: false }),
      TextStyle,
      Color,
      BackgroundColor,
      FontFamily,
      FontSize,
      LinkExtension.configure({
        openOnClick: false,
        enableClickSelection: true,
        HTMLAttributes: { target: "_blank", rel: "noopener noreferrer" },
      }),
      ImageExtension.configure({
        allowBase64: true,
        HTMLAttributes: { style: "max-width:100%;height:auto;border-radius:8px;margin:12px 0;" },
      }),
      TextAlign.configure({ types: ["heading", "paragraph", "bulletList", "orderedList"] }),
      Placeholder.configure({ placeholder: () => uiText("输入正文") }),
      ScheduleCardNode,
    ],
    content: composerInitialHtml(defaultValue, defaultHtml),
    editorProps: {
      attributes: {
        class:
          "mail-html min-h-[240px] min-w-0 flex-1 overflow-y-auto px-4 py-4 text-base leading-7 outline-none sm:min-h-[280px] sm:px-6 sm:py-5",
        "aria-label": uiText("正文"),
      },
      handlePaste(view, event) {
        const clipboard = event.clipboardData
        if (!clipboard) return false
        const html = clipboard.getData("text/html")
        const text = clipboard.getData("text/plain")
        if (!html && !text) return false
        event.preventDefault()
        const content = html ? sanitizeComposerHtml(html) : plainTextToHtml(text)
        // 用惰性 DOMParser 文档代替游离 div：后者在 Chrome 中会立即加载 img。
        // 同时去掉远程图片，避免编辑器在应用同源页面里请求追踪像素。
        const container = new DOMParser().parseFromString(
          content || plainTextToHtml(text),
          "text/html"
        ).body
        container.querySelectorAll("img").forEach((img) => {
          const src = (img.getAttribute("src") || "").trim().toLowerCase()
          if (!src.startsWith("data:") && !src.startsWith("cid:") && !src.startsWith("blob:"))
            img.remove()
        })
        container.querySelectorAll("[srcset]").forEach((el) => el.removeAttribute("srcset"))
        const slice = ProseMirrorDOMParser.fromSchema(view.state.schema).parseSlice(container)
        view.dispatch(view.state.tr.replaceSelection(slice).scrollIntoView())
        return true
      },
    },
    onCreate({ editor }) {
      const next = composerValueFromEditor(editor)
      onChange(next)
      setEmpty(!next.text.trim() && !htmlContainsMeaningfulContent(next.html))
    },
    onUpdate({ editor }) {
      dirtyRef.current = true
      onUserEdit?.()
      const next = composerValueFromEditor(editor)
      onChange(next)
      setEmpty(!next.text.trim() && !htmlContainsMeaningfulContent(next.html))
    },
    onTransaction({ editor: current }) {
      const style = current.getAttributes("textStyle") as {
        fontFamily?: string
        fontSize?: string
        color?: string
        backgroundColor?: string
      }
      const state = [
        current.isActive("bold"),
        current.isActive("italic"),
        current.isActive("underline"),
        current.isActive("strike"),
        current.isActive("bulletList"),
        current.isActive("orderedList"),
        current.isActive({ textAlign: "left" }),
        current.isActive({ textAlign: "center" }),
        current.isActive({ textAlign: "right" }),
        current.isActive("blockquote"),
        current.isActive("codeBlock"),
        style.fontFamily || "",
        style.fontSize || "",
        style.color || "",
        style.backgroundColor || "",
        current.can().undo(),
        current.can().redo(),
        current.can().liftListItem("listItem"),
        current.can().sinkListItem("listItem"),
      ].join("|")
      if (state === toolbarStateRef.current) return
      toolbarStateRef.current = state
      setSelectionVersion((value) => value + 1)
    },
  })

  React.useEffect(() => {
    if (!editor || editor.isDestroyed) return
    editor.setOptions({
      editorProps: {
        ...editor.options.editorProps,
        attributes: {
          ...(editor.options.editorProps.attributes as Record<string, string>),
          "aria-label": uiText("正文"),
        },
      },
    })
    editor.view.dispatch(editor.state.tr.setMeta("language", composerLanguage))
  }, [editor, composerLanguage])

  React.useEffect(() => {
    if (!editor) return
    const defaultKey = `${defaultValue}\n${defaultHtml || ""}`
    if (defaultKey === lastDefaultRef.current) return
    lastDefaultRef.current = defaultKey
    if (!dirtyRef.current || editor.isEmpty) {
      const next =
        defaultHtml !== undefined
          ? htmlComposerValue(defaultHtml)
          : plainTextComposerValue(defaultValue)
      editor.commands.setContent(next.html || "<p></p>", { emitUpdate: false })
      onChange(next)
      setEmpty(!next.text.trim() && !htmlContainsMeaningfulContent(next.html))
    }
  }, [editor, defaultValue, defaultHtml, onChange])

  const textStyleAttributes = editor?.getAttributes("textStyle") as
    { fontFamily?: string; fontSize?: string; color?: string; backgroundColor?: string } | undefined
  const activeFont = normalizeFontName(textStyleAttributes?.fontFamily || "")
  const activeFontSize = normalizeFontSize(textStyleAttributes?.fontSize || "") || "3"
  const activeColor = textStyleAttributes?.color || ""
  const activeHighlight = textStyleAttributes?.backgroundColor || ""
  void selectionVersion

  function applyFont(font: string) {
    editor?.chain().focus().setFontFamily(font).run()
  }

  function applyFontSize(size: string) {
    const value = composerFontSizeValueByKey[size]
    if (value) editor?.chain().focus().setFontSize(value).run()
  }

  function openInsertDialog(kind: InsertDialogState["kind"]) {
    if (!editor) return
    if (kind === "link") {
      const attrs = editor.getAttributes("link") as { href?: string }
      setInsertDialog({
        kind,
        selectedText: editorTextSelection(editor),
        url: attrs.href || "",
        editing: Boolean(attrs.href),
      })
      return
    }
    const imageAttrs = selectedImageAttributes(editor)
    setInsertDialog({
      kind,
      selectedText: "",
      url: imageAttrs?.src || "",
      alt: imageAttrs?.alt || "",
      editing: Boolean(imageAttrs?.src),
    })
  }

  function confirmInsert(value: InsertDialogValue) {
    if (!editor || !insertDialog) return
    const url = normalizeInsertUrl(value.url, insertDialog.kind)
    if (!url) return
    if (insertDialog.kind === "link") {
      const text = value.text.trim() || insertDialog.selectedText || value.url.trim()
      if (editor.state.selection.empty && !insertDialog.editing) {
        editor
          .chain()
          .focus()
          .insertContent(
            `<a href="${escapeHtml(url)}" target="_blank" rel="noopener noreferrer">${escapeHtml(text)}</a>`
          )
          .run()
      } else {
        if (value.text.trim() && value.text.trim() !== insertDialog.selectedText)
          editor.chain().focus().insertContent(escapeHtml(text)).run()
        editor
          .chain()
          .focus()
          .extendMarkRange("link")
          .setLink({ href: url, target: "_blank", rel: "noopener noreferrer" })
          .run()
      }
      return
    }
    if (insertDialog.editing) {
      editor.chain().focus().updateAttributes("image", { src: url, alt: value.alt.trim() }).run()
      return
    }
    editor.chain().focus().setImage({ src: url, alt: value.alt.trim() }).run()
  }

  function insertSignature() {
    if (!editor || !signatureText.trim()) return
    editor
      .chain()
      .focus()
      .insertContent(`<p><br></p><p>-- <br>${plainTextToHtmlFragment(signatureText)}</p>`)
      .run()
  }

  function insertSchedule(schedule: ScheduleDraft) {
    if (!editor) return
    const normalized = normalizeSchedule(schedule)
    editor
      .chain()
      .focus()
      .insertContent({
        type: "scheduleCard",
        attrs: scheduleToNodeAttributes(normalized, composerLanguage),
      })
      .run()
    onPickFiles([scheduleToFile(normalized)])
  }

  function insertEmoji(emoji: string) {
    editor?.chain().focus().insertContent(emoji).run()
    setEmojiOpen(false)
  }

  function handlePickedFiles(event: React.ChangeEvent<HTMLInputElement>) {
    const nextFiles = Array.from(event.currentTarget.files || [])
    if (nextFiles.length > 0) onPickFiles(nextFiles)
    event.currentTarget.value = ""
  }

  return (
    <div className="flex min-h-[330px] min-w-0 flex-auto shrink-0 flex-col bg-background sm:min-h-[420px]">
      <Input
        ref={fileInputRef}
        type="file"
        multiple
        className="hidden"
        onChange={handlePickedFiles}
      />
      <div className="flex min-h-10 shrink-0 flex-nowrap items-center gap-0.5 overflow-x-auto overflow-y-visible border-b border-border/70 px-4 py-1.5 sm:gap-1 sm:px-6 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
        <ToolbarButton
          label={uiText("撤销")}
          disabled={!editor?.can().undo()}
          onClick={() => editor?.chain().focus().undo().run()}
        >
          <Undo2 className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("重做")}
          disabled={!editor?.can().redo()}
          onClick={() => editor?.chain().focus().redo().run()}
        >
          <Redo2 className="h-4 w-4" />
        </ToolbarButton>
        <Separator orientation="vertical" className="mx-1 h-6 shrink-0 sm:mx-2" />
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-8 shrink-0 gap-1 rounded-lg px-2 font-normal hover:bg-accent hover:shadow-[var(--control-shadow)]"
              onMouseDown={(event) => event.preventDefault()}
              title={uiText("插入")}
              aria-label={uiText("插入")}
            >
              <Plus className="h-4 w-4" />
              <span className="hidden sm:inline">{uiText("插入")}</span>
              <ChevronDown className="h-3.5 w-3.5" />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start">
            <DropdownMenuItem
              className={composerMenuItemClass}
              onSelect={() => fileInputRef.current?.click()}
            >
              <Paperclip className="h-4 w-4" />
              {uiText("附件")}
              <span className="ml-auto pl-3 text-[11px] tabular-nums text-muted-foreground">
                {maxAttachmentText}
              </span>
            </DropdownMenuItem>
            <DropdownMenuItem
              className={composerMenuItemClass}
              onSelect={() => openInsertDialog("link")}
            >
              <Link className="h-4 w-4" />
              {uiText("链接")}
            </DropdownMenuItem>
            <DropdownMenuItem
              className={composerMenuItemClass}
              onSelect={() => openInsertDialog("image")}
            >
              <Image className="h-4 w-4" />
              {uiText("图片链接")}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
        <ToolbarTextButton
          label={uiText("日程")}
          icon={<Calendar className="h-4 w-4" />}
          onClick={() => setScheduleOpen(true)}
        />
        <DropdownMenu open={emojiOpen} onOpenChange={setEmojiOpen}>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className={cn(
                "h-8 shrink-0 gap-1.5 rounded-lg px-2 font-normal transition-colors",
                emojiOpen
                  ? "border border-brand/30 bg-brand-soft text-brand hover:bg-brand-soft/80"
                  : "hover:bg-accent hover:shadow-[var(--control-shadow)]"
              )}
              onMouseDown={(event) => event.preventDefault()}
              title={uiText("表情")}
              aria-label={uiText("表情")}
            >
              <Smile className="h-4 w-4" />
              <span className="hidden sm:inline">{uiText("表情")}</span>
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start" className="w-64 p-2">
            <div className="grid grid-cols-8 gap-1">
              {composerEmojiOptions.map((emoji) => (
                <Button
                  key={emoji}
                  type="button"
                  variant="ghost"
                  size="icon"
                  className="h-8 w-8 rounded-lg text-lg"
                  onClick={() => insertEmoji(emoji)}
                >
                  {emoji}
                </Button>
              ))}
            </div>
          </DropdownMenuContent>
        </DropdownMenu>
        <ToolbarTextButton
          label={uiText("格式")}
          icon={<Type className="h-4 w-4" />}
          active={formatOpen}
          onClick={() => setFormatOpen((value) => !value)}
        />
        <Separator orientation="vertical" className="mx-1 h-6 shrink-0 sm:mx-2" />
        <div className="ml-auto flex shrink-0 items-center gap-0.5 sm:gap-1">
          <ToolbarTextButton
            label={uiText("预览")}
            icon={<Eye className="h-4 w-4" />}
            active={previewOpen}
            onClick={() => setPreviewOpen(true)}
          />
          <ToolbarTextButton
            label={uiText("签名")}
            icon={<Signature className="h-4 w-4" />}
            onClick={insertSignature}
            disabled={!signatureText.trim()}
          />
        </div>
      </div>
      {formatOpen && (
        <div className="flex min-h-12 shrink-0 flex-nowrap items-center gap-0.5 overflow-x-auto overflow-y-visible border-b border-border/70 bg-muted/30 px-4 py-1.5 sm:gap-1 sm:px-6 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
          <ToolbarButton
            label={uiText("清除格式")}
            disabled={!editor}
            onClick={() => editor?.chain().focus().unsetAllMarks().clearNodes().run()}
          >
            <Eraser className="h-4 w-4" />
          </ToolbarButton>
          <Separator orientation="vertical" className="mx-2 h-6 shrink-0" />
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className={cn(
                  "h-8 min-w-[112px] justify-between rounded-lg border px-2 font-normal transition-colors",
                  activeFont
                    ? "border-brand/35 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80"
                    : "border-transparent hover:border-border hover:bg-accent hover:shadow-[var(--control-shadow)]"
                )}
                onMouseDown={(event) => event.preventDefault()}
                disabled={!editor}
              >
                <span className="truncate">{uiText(fontLabel(activeFont))}</span>
                <ChevronDown className="h-3.5 w-3.5" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              {composerFontOptions.map((font) => (
                <DropdownMenuItem
                  key={font}
                  className={composerMenuItemClass}
                  onSelect={() => applyFont(font)}
                >
                  <Check
                    className={cn("h-4 w-4", activeFont === font ? "opacity-100" : "opacity-0")}
                  />
                  <span style={{ fontFamily: font }}>{font}</span>
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className={cn(
                  "h-8 min-w-[84px] justify-between rounded-lg border px-2 font-normal transition-colors",
                  activeFontSize !== "3"
                    ? "border-brand/35 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80"
                    : "border-transparent hover:border-border hover:bg-accent hover:shadow-[var(--control-shadow)]"
                )}
                onMouseDown={(event) => event.preventDefault()}
                disabled={!editor}
              >
                {uiText(fontSizeLabel(activeFontSize))}
                <ChevronDown className="h-3.5 w-3.5" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              {composerFontSizeOptions.map(([size, label]) => (
                <DropdownMenuItem
                  key={size}
                  className={composerMenuItemClass}
                  onSelect={() => applyFontSize(size)}
                >
                  <Check
                    className={cn("h-4 w-4", activeFontSize === size ? "opacity-100" : "opacity-0")}
                  />
                  {uiText(label)}
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
          <Separator orientation="vertical" className="mx-2 h-6 shrink-0" />
          <ToolbarButton
            label={uiText("加粗")}
            active={editor?.isActive("bold")}
            disabled={!editor}
            onClick={() => editor?.chain().focus().toggleBold().run()}
          >
            <Bold className="h-4 w-4" />
          </ToolbarButton>
          <ToolbarButton
            label={uiText("斜体")}
            active={editor?.isActive("italic")}
            disabled={!editor}
            onClick={() => editor?.chain().focus().toggleItalic().run()}
          >
            <Italic className="h-4 w-4" />
          </ToolbarButton>
          <ToolbarButton
            label={uiText("下划线")}
            active={editor?.isActive("underline")}
            disabled={!editor}
            onClick={() => editor?.chain().focus().toggleUnderline().run()}
          >
            <Underline className="h-4 w-4" />
          </ToolbarButton>
          <ToolbarButton
            label={uiText("删除线")}
            active={editor?.isActive("strike")}
            disabled={!editor}
            onClick={() => editor?.chain().focus().toggleStrike().run()}
          >
            <Strikethrough className="h-4 w-4" />
          </ToolbarButton>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className={cn(
                  "h-8 w-8 rounded-lg border transition-colors",
                  activeColor
                    ? "border-brand/35 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80"
                    : "border-transparent text-muted-foreground hover:border-border hover:bg-accent hover:text-foreground hover:shadow-[var(--control-shadow)]"
                )}
                title={uiText("文字颜色")}
                aria-label={uiText("文字颜色")}
                onMouseDown={(event) => event.preventDefault()}
                disabled={!editor}
              >
                <Type className="h-4 w-4" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start" className="w-36">
              {composerTextColors.map(([color, label]) => (
                <DropdownMenuItem
                  key={color}
                  className={composerMenuItemClass}
                  onSelect={() =>
                    color === "#111827"
                      ? editor?.chain().focus().unsetColor().run()
                      : editor?.chain().focus().setColor(color).run()
                  }
                >
                  <Check
                    className={cn(
                      "h-4 w-4",
                      activeColor === color || (!activeColor && color === "#111827")
                        ? "opacity-100"
                        : "opacity-0"
                    )}
                  />
                  <span
                    className="h-3 w-3 rounded-full border"
                    style={{ backgroundColor: color }}
                  />
                  {uiText(label)}
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className={cn(
                  "h-8 w-8 rounded-lg border transition-colors",
                  activeHighlight
                    ? "border-brand/35 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80"
                    : "border-transparent text-muted-foreground hover:border-border hover:bg-accent hover:text-foreground hover:shadow-[var(--control-shadow)]"
                )}
                title={uiText("高亮")}
                aria-label={uiText("高亮")}
                onMouseDown={(event) => event.preventDefault()}
                disabled={!editor}
              >
                <Highlighter className="h-4 w-4" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              {composerHighlightColors.map(([color, label]) => (
                <DropdownMenuItem
                  key={color}
                  className={composerMenuItemClass}
                  onSelect={() =>
                    color === "transparent"
                      ? editor?.chain().focus().unsetBackgroundColor().run()
                      : editor?.chain().focus().setBackgroundColor(color).run()
                  }
                >
                  <Check
                    className={cn(
                      "h-4 w-4",
                      activeHighlight === color || (!activeHighlight && color === "transparent")
                        ? "opacity-100"
                        : "opacity-0"
                    )}
                  />
                  <span
                    className="h-3 w-3 rounded-full border"
                    style={{ backgroundColor: color }}
                  />
                  {uiText(label)}
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
          <Separator orientation="vertical" className="mx-2 h-6 shrink-0" />
          <ToolbarButton
            label={uiText("无序列表")}
            active={editor?.isActive("bulletList")}
            disabled={!editor}
            onClick={() => editor?.chain().focus().toggleBulletList().run()}
          >
            <List className="h-4 w-4" />
          </ToolbarButton>
          <ToolbarButton
            label={uiText("有序列表")}
            active={editor?.isActive("orderedList")}
            disabled={!editor}
            onClick={() => editor?.chain().focus().toggleOrderedList().run()}
          >
            <ListOrdered className="h-4 w-4" />
          </ToolbarButton>
          <ToolbarButton
            label={uiText("减少缩进")}
            disabled={!editor?.can().liftListItem("listItem")}
            onClick={() => editor?.chain().focus().liftListItem("listItem").run()}
          >
            <IndentDecrease className="h-4 w-4" />
          </ToolbarButton>
          <ToolbarButton
            label={uiText("增加缩进")}
            disabled={!editor?.can().sinkListItem("listItem")}
            onClick={() => editor?.chain().focus().sinkListItem("listItem").run()}
          >
            <IndentIncrease className="h-4 w-4" />
          </ToolbarButton>
          <Separator orientation="vertical" className="mx-2 h-6 shrink-0" />
          <ToolbarButton
            label={uiText("左对齐")}
            active={editor?.isActive({ textAlign: "left" })}
            disabled={!editor}
            onClick={() => editor?.chain().focus().setTextAlign("left").run()}
          >
            <AlignLeft className="h-4 w-4" />
          </ToolbarButton>
          <ToolbarButton
            label={uiText("居中")}
            active={editor?.isActive({ textAlign: "center" })}
            disabled={!editor}
            onClick={() => editor?.chain().focus().setTextAlign("center").run()}
          >
            <AlignCenter className="h-4 w-4" />
          </ToolbarButton>
          <ToolbarButton
            label={uiText("右对齐")}
            active={editor?.isActive({ textAlign: "right" })}
            disabled={!editor}
            onClick={() => editor?.chain().focus().setTextAlign("right").run()}
          >
            <AlignRight className="h-4 w-4" />
          </ToolbarButton>
          <ToolbarButton
            label={uiText("引用")}
            active={editor?.isActive("blockquote")}
            disabled={!editor}
            onClick={() => editor?.chain().focus().toggleBlockquote().run()}
          >
            <Quote className="h-4 w-4" />
          </ToolbarButton>
          <ToolbarButton
            label={uiText("代码块")}
            active={editor?.isActive("codeBlock")}
            disabled={!editor}
            onClick={() => editor?.chain().focus().toggleCodeBlock().run()}
          >
            <Code2 className="h-4 w-4" />
          </ToolbarButton>
          <ToolbarButton
            label={uiText("分隔线")}
            disabled={!editor}
            onClick={() => editor?.chain().focus().setHorizontalRule().run()}
          >
            <Minus className="h-4 w-4" />
          </ToolbarButton>
        </div>
      )}
      <div
        className={cn(
          "composer-editor relative flex min-h-[240px] min-w-0 flex-1 border-b border-border/70 focus-within:bg-card/40 sm:min-h-[280px]",
          "[&_.ProseMirror]:min-h-[240px] [&_.ProseMirror]:w-full [&_.ProseMirror]:flex-1 [&_.ProseMirror]:overflow-y-auto [&_.ProseMirror]:px-4 [&_.ProseMirror]:py-4 [&_.ProseMirror]:text-base [&_.ProseMirror]:leading-7 [&_.ProseMirror]:outline-none sm:[&_.ProseMirror]:min-h-[280px] sm:[&_.ProseMirror]:px-6 sm:[&_.ProseMirror]:py-5",
          "[&_.ProseMirror_p.is-editor-empty:first-child::before]:pointer-events-none [&_.ProseMirror_p.is-editor-empty:first-child::before]:float-left [&_.ProseMirror_p.is-editor-empty:first-child::before]:h-0 [&_.ProseMirror_p.is-editor-empty:first-child::before]:text-muted-foreground [&_.ProseMirror_p.is-editor-empty:first-child::before]:content-[attr(data-placeholder)]",
          "[&_.ProseMirror_ul]:list-disc [&_.ProseMirror_ol]:list-decimal [&_.ProseMirror_ul]:pl-6 [&_.ProseMirror_ol]:pl-6 [&_.ProseMirror_blockquote]:border-l-4 [&_.ProseMirror_blockquote]:border-border [&_.ProseMirror_blockquote]:pl-4 [&_.ProseMirror_blockquote]:text-muted-foreground [&_.ProseMirror_pre]:rounded-lg [&_.ProseMirror_pre]:bg-muted [&_.ProseMirror_pre]:p-3",
          empty && "bg-background"
        )}
      >
        <EditorContent editor={editor} className="flex min-h-0 min-w-0 flex-1" />
      </div>
      {quotedHtml && (
        <div className="border-b border-border/70 bg-muted/20">
          <div className="flex items-center justify-between gap-2 px-4 py-2 text-xs text-muted-foreground sm:px-6">
            <span className="truncate">{uiText("以下是原邮件，发送时原样附带（只读）")}</span>
            {onRemoveQuote && (
              <Button
                type="button"
                variant="ghost"
                className="h-auto shrink-0 rounded px-1.5 py-0.5 text-xs font-normal hover:bg-accent hover:text-foreground"
                onClick={onRemoveQuote}
              >
                {uiText("删除")}
              </Button>
            )}
          </div>
          <div className="max-h-[360px] overflow-y-auto overflow-x-hidden border-t border-border/70 bg-white px-2 py-2 sm:px-4">
            <MailHtmlFrame
              key={quotedHtml.slice(0, 64)}
              bodyHtml={quotedHtml}
              bodyText={quotedText || ""}
              minHeight={60}
            />
          </div>
        </div>
      )}
      {missingAttachments.length > 0 && (
        <div className="border-t border-border/70 px-4 py-3 sm:px-6">
          <div role="alert" className="text-sm text-destructive">
            {missingAttachments.length} 个附件无法加载，发送时不会包含：
            {missingAttachments.join("、")}
            。请重新添加后再发送。
          </div>
        </div>
      )}
      {attachmentsDetailUnavailable && (
        <div className="border-t border-border/70 px-4 py-3 sm:px-6">
          <div role="alert" className="text-sm text-destructive">
            原邮件有附件，但附件明细尚未加载，发送时不会包含这些附件。请重新添加后再发送。
          </div>
        </div>
      )}
      {files.length > 0 && (
        <div className="border-t border-border/70 px-4 py-3 sm:px-6">
          <div className="flex flex-wrap gap-2">
            {files.map((file, index) => (
              <Badge
                key={`${file.name}-${file.size}-${index}`}
                variant="outline"
                className="h-8 gap-2 rounded-lg border-border/70 bg-muted/30 px-2 font-normal"
              >
                <Paperclip className="h-3.5 w-3.5" />
                <span className="max-w-48 truncate">{file.name}</span>
                <span className="text-muted-foreground">{formatBytes(file.size)}</span>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  className="h-5 w-5 rounded-lg"
                  aria-label={uiText("移除附件 {0}", [file.name])}
                  onClick={() => onRemoveFile(index)}
                >
                  <X className="h-3.5 w-3.5" />
                </Button>
              </Badge>
            ))}
          </div>
        </div>
      )}
      <InsertContentDialog
        state={insertDialog}
        onOpenChange={(open) => {
          if (!open) setInsertDialog(null)
        }}
        onConfirm={confirmInsert}
      />
      <ScheduleDialog
        open={scheduleOpen}
        onOpenChange={setScheduleOpen}
        onConfirm={(schedule) => {
          insertSchedule(schedule)
          setScheduleOpen(false)
        }}
      />
      <Dialog open={previewOpen} onOpenChange={setPreviewOpen}>
        <DialogContent className="w-[min(92vw,44rem)] max-w-none">
          <DialogHeader>
            <DialogTitle>{uiText("邮件预览")}</DialogTitle>
          </DialogHeader>
          {/* 预览必须走 iframe：引用进来的恶意邮件可以带 <style>，
              直接 innerHTML 会把样式作用到整个应用（伪装登录框）。 */}
          <div className="max-h-[60vh] overflow-y-auto rounded-lg border bg-background p-2">
            <MailHtmlFrame
              bodyHtml={
                sanitizeComposerHtml([editor?.getHTML(), quotedHtml].filter(Boolean).join("")) ||
                "<p></p>"
              }
              bodyText={stripHtml(editor?.getHTML() || "")}
              minHeight={240}
            />
          </div>
        </DialogContent>
      </Dialog>
    </div>
  )
}

const durationOptions = [
  { value: "15", label: "15分钟" },
  { value: "30", label: "30分钟" },
  { value: "60", label: "1小时" },
  { value: "120", label: "2小时" },
  { value: "1440", label: "1天" },
]
const reminderOptions = [
  { value: "0", label: "准时" },
  { value: "5", label: "5分钟前" },
  { value: "15", label: "15分钟前" },
  { value: "30", label: "30分钟前" },
  { value: "60", label: "1小时前" },
  { value: "1440", label: "1天前" },
]
const repeatOptions = [
  { value: "none", label: "永不" },
  { value: "daily", label: "每天" },
  { value: "weekly", label: "每周" },
  { value: "monthly", label: "每月" },
  { value: "yearly", label: "每年" },
] as const

function ScheduleDialog({
  open,
  onOpenChange,
  onConfirm,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  onConfirm: (schedule: ScheduleDraft) => void
}) {
  useUiLanguage()

  const [duration, setDuration] = React.useState("60")
  const [reminder, setReminder] = React.useState("15")
  const [repeat, setRepeat] = React.useState<ScheduleDraft["repeat"]>("none")
  const [allDay, setAllDay] = React.useState(false)
  const [customDuration, setCustomDuration] = React.useState(false)
  const [customReminder, setCustomReminder] = React.useState(false)
  const [lunar, setLunar] = React.useState(false)
  const [startValue, setStartValue] = React.useState("")
  const { toast } = useToast()

  React.useEffect(() => {
    if (open) setStartValue(defaultScheduleStartValue())
  }, [open])

  function changeStart(value: string) {
    if (!allDay) {
      setStartValue(value)
      return
    }
    const time = startValue.includes("T") ? startValue.slice(11) : "00:00"
    setStartValue(value ? `${value}T${time}` : "")
  }

  function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    const title = String(form.get("title") || "").trim()
    if (!title) {
      toast({ title: uiText("请输入日程主题") })
      return
    }
    const durationMinutes = customDuration
      ? Number(form.get("customDuration") || 60)
      : Number(duration)
    const reminderMinutes = customReminder
      ? Number(form.get("customReminder") || 15)
      : Number(reminder)
    onConfirm({
      title,
      start: startValue || defaultScheduleStartValue(),
      durationMinutes: Math.max(1, durationMinutes || 60),
      reminderMinutes: Math.max(0, reminderMinutes || 0),
      repeat,
      allDay,
      customDuration,
      customReminder,
      lunar,
      location: String(form.get("location") || ""),
      description: String(form.get("description") || ""),
    })
    event.currentTarget.reset()
    setDuration("60")
    setReminder("15")
    setRepeat("none")
    setAllDay(false)
    setCustomDuration(false)
    setCustomReminder(false)
    setLunar(false)
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="w-[min(92vw,36rem)] max-w-none">
        <DialogHeader>
          <DialogTitle>{uiText("新建日程")}</DialogTitle>
        </DialogHeader>
        <form className="space-y-5" onSubmit={submit}>
          <Input
            name="title"
            placeholder={uiText("输入日程主题")}
            autoFocus
            aria-label={uiText("日程主题")}
            className="h-11 text-lg"
          />
          <div className="grid gap-4">
            <ScheduleRow label={uiText("开始")}>
              <Input
                name="start"
                type={allDay ? "date" : "datetime-local"}
                value={allDay ? startValue.slice(0, 10) : startValue}
                onChange={(event) => changeStart(event.currentTarget.value)}
                className="h-11"
              />
              <CheckLabel
                id="schedule-all-day"
                label={uiText("全天")}
                checked={allDay}
                onCheckedChange={setAllDay}
              />
            </ScheduleRow>
            <ScheduleRow label={uiText("持续")}>
              {customDuration ? (
                <Input
                  name="customDuration"
                  type="number"
                  min={1}
                  defaultValue="60"
                  className="h-11"
                />
              ) : (
                <Select value={duration} onValueChange={setDuration}>
                  <SelectTrigger className="h-11">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {durationOptions.map((item) => (
                      <SelectItem key={item.value} value={item.value}>
                        {uiText(item.label)}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
              <CheckLabel
                id="schedule-custom-duration"
                label={uiText("自定义")}
                checked={customDuration}
                onCheckedChange={setCustomDuration}
              />
            </ScheduleRow>
            <ScheduleRow label={uiText("提醒")}>
              {customReminder ? (
                <Input
                  name="customReminder"
                  type="number"
                  min={0}
                  defaultValue="15"
                  className="h-11"
                />
              ) : (
                <Select value={reminder} onValueChange={setReminder}>
                  <SelectTrigger className="h-11">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {reminderOptions.map((item) => (
                      <SelectItem key={item.value} value={item.value}>
                        {uiText(item.label)}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
              <CheckLabel
                id="schedule-custom-reminder"
                label={uiText("自定义")}
                checked={customReminder}
                onCheckedChange={setCustomReminder}
              />
            </ScheduleRow>
            <ScheduleRow label={uiText("重复")}>
              <Select
                value={repeat}
                onValueChange={(value) => setRepeat(value as ScheduleDraft["repeat"])}
              >
                <SelectTrigger className="h-11">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {repeatOptions.map((item) => (
                    <SelectItem key={item.value} value={item.value}>
                      {uiText(item.label)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <CheckLabel
                id="schedule-lunar"
                label={uiText("农历")}
                checked={lunar}
                onCheckedChange={setLunar}
              />
            </ScheduleRow>
            <ScheduleRow label={uiText("位置")}>
              <Input name="location" placeholder={uiText("请输入位置")} className="h-11" />
            </ScheduleRow>
            <ScheduleRow label={uiText("描述")}>
              <Input name="description" placeholder={uiText("输入描述")} className="h-11" />
            </ScheduleRow>
          </div>
          <DialogFooter>
            <Button type="submit">{uiText("确定")}</Button>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              {uiText("取消")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function ScheduleRow({ label, children }: { label: string; children: React.ReactNode }) {
  useUiLanguage()

  return (
    <div className="grid gap-2 sm:grid-cols-[3rem_minmax(0,1fr)_5.5rem] sm:items-center">
      <Label className="text-base font-normal">{uiText(label)}</Label>
      {children}
    </div>
  )
}

function CheckLabel({
  id,
  label,
  checked,
  onCheckedChange,
}: {
  id: string
  label: string
  checked: boolean
  onCheckedChange: (checked: boolean) => void
}) {
  useUiLanguage()

  return (
    <div className="flex items-center gap-2">
      <Checkbox
        id={id}
        checked={checked}
        onCheckedChange={(value) => onCheckedChange(value === true)}
      />
      <Label htmlFor={id} className="cursor-pointer text-sm font-normal">
        {uiText(label)}
      </Label>
    </div>
  )
}

function ToolbarButton({
  label,
  children,
  active,
  onClick,
  disabled,
}: {
  label: string
  children: React.ReactNode
  active?: boolean
  onClick?: () => void
  disabled?: boolean
}) {
  useUiLanguage()

  return (
    <Button
      type="button"
      variant="ghost"
      size="icon"
      className={cn(
        "h-8 w-8 shrink-0 rounded-lg border transition-colors",
        active
          ? "border-brand/35 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80"
          : "border-transparent text-muted-foreground hover:border-border hover:bg-accent hover:text-foreground hover:shadow-[var(--control-shadow)]"
      )}
      title={uiText(label)}
      aria-label={uiText(label)}
      aria-pressed={active || undefined}
      onMouseDown={(event) => event.preventDefault()}
      onClick={onClick}
      disabled={disabled}
    >
      {children}
    </Button>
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
