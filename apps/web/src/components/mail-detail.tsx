import * as React from "react"
import {
  ArrowLeft,
  Archive,
  ArchiveRestore,
  Ellipsis,
  FolderInput,
  Forward,
  History,
  MailCheck,
  MailX,
  PencilLine,
  Plus,
  Reply,
  ReplyAll,
  ShieldCheck,
  Star,
  Trash2,
  X,
} from "lucide-react"

import { useMutation, useQuery } from "@tanstack/react-query"

import { MailAttachment } from "@/components/mail-attachment"
import { MailHtmlFrame } from "@/components/mail-html-frame"
import { SenderAvatar } from "@/components/sender-avatar"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { ScrollArea } from "@/components/ui/scroll-area"
import { SidebarMenuButton } from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"
import { api } from "@/lib/api"
import type { MailFolder, MailLabel, MailMessage } from "@/lib/api-types"
import { uiText, type Language, useLanguage as useUiLanguage } from "@/lib/language"
import {
  externalActionAllowed,
  externalMirrorRole,
  externalMoveTargetAllowed,
} from "@/lib/external-organize"
import { useToast } from "@/hooks/use-toast"
import { errorMessage } from "@/lib/ui-errors"
import {
  attachmentHref,
  extractAddress,
  inlineImageSources,
  isArchiveFolder,
  labelDotColor,
  normalizeTranslationLanguage,
  senderAddress,
  senderDisplayName,
  senderTitle,
  stripHtml,
  translationTargetLabel,
} from "@/lib/mail-format"
import { shouldOfferTranslation } from "@/lib/translation-offer"
import { cn, formatBytes, formatDate, formatDateTime } from "@/lib/utils"

// 触屏端没有右键菜单；详情页里的⋯菜单必须能完成列表右键里的整理动作。
// 文件夹只列可移动的目标：外部导入件只能进该账号的镜像文件夹，后端按角色解析，
// 任意本地自定义文件夹会被 400 拒绝，所以这里直接不展示。
function MessageOrganizeMenuItems({
  message,
  folders,
  externalRoles,
  folderLabel,
  canManageBlocked,
  onMoveToFolder,
  onAllowSender,
}: {
  message: MailMessage
  folders: MailFolder[]
  externalRoles: ReadonlySet<string>
  folderLabel: (folder: MailFolder) => string
  canManageBlocked: boolean
  onMoveToFolder: (message: MailMessage, folderName: string) => void
  onAllowSender: (message: MailMessage) => void
}) {
  useUiLanguage()
  const external = Boolean(message.externalAccountId)
  const movableFolders = folders.filter((folder) => {
    if (folder.name === message.folder || folder.name === "Drafts") return false
    if (external)
      return externalMoveTargetAllowed(
        folder.role,
        externalRoles,
        externalMirrorRole(message.folder)
      )
    return true
  })
  return (
    <>
      {(canManageBlocked || movableFolders.length > 0) && (
        <div role="separator" className="-mx-1 my-1 h-px bg-border" />
      )}
      {canManageBlocked && (
        <DropdownMenuItem onSelect={() => onAllowSender(message)}>
          <ShieldCheck className="h-4 w-4" />
          {uiText("加入白名单")}
        </DropdownMenuItem>
      )}
      {movableFolders.length > 0 && (
        <DropdownMenuSub>
          <DropdownMenuSubTrigger>
            <FolderInput className="h-4 w-4" />
            {uiText("移动到")}
          </DropdownMenuSubTrigger>
          <DropdownMenuSubContent className="max-h-64 overflow-y-auto">
            {movableFolders.map((folder) => (
              <DropdownMenuItem
                key={folder.id}
                onSelect={() => onMoveToFolder(message, folder.name)}
              >
                {folderLabel(folder)}
              </DropdownMenuItem>
            ))}
          </DropdownMenuSubContent>
        </DropdownMenuSub>
      )}
    </>
  )
}

export function CompactMessageDetail({
  selected,
  threadMessages,
  loading,
  labels,
  labelPending,
  previousMessage,
  nextMessage,
  onBack,
  onSelect,
  onStar,
  onReply,
  onReplyAll,
  onForward,
  onSendTimeline,
  onArchive,
  onDelete,
  onToggleRead,
  onAddLabel,
  onRemoveLabel,
  onMoveToFolder,
  onAllowSender,
  folders,
  externalRoles,
  folderLabel,
  canSend,
  canOrganize,
  canManageLabels,
  canManageBlocked,
  canDownloadAttachments,
  language,
}: {
  selected?: MailMessage
  threadMessages: MailMessage[]
  loading: boolean
  labels: MailLabel[]
  labelPending: boolean
  previousMessage?: MailMessage
  nextMessage?: MailMessage
  onBack: () => void
  onSelect: (id: string | null, message?: MailMessage) => void
  onStar: (message: MailMessage) => void
  onReply: (message: MailMessage) => void
  onReplyAll: (message: MailMessage) => void
  onForward: (message: MailMessage) => void
  onSendTimeline: (message: MailMessage) => void
  onArchive: (message: MailMessage) => void
  onDelete: (message: MailMessage) => void
  onToggleRead: (message: MailMessage) => void
  onAddLabel: (message: MailMessage, label: MailLabel) => void
  onRemoveLabel: (message: MailMessage, labelId: string) => void
  onMoveToFolder: (message: MailMessage, folderName: string) => void
  onAllowSender: (message: MailMessage) => void
  folders: MailFolder[]
  externalRoles: ReadonlySet<string>
  folderLabel: (folder: MailFolder) => string
  canSend: boolean
  canOrganize: boolean
  canManageLabels: boolean
  canManageBlocked: boolean
  canDownloadAttachments: boolean
  language: Language
}) {
  useUiLanguage()
  const archiveAllowed =
    !selected?.externalAccountId || externalActionAllowed("archive", selected.folder, externalRoles)
  const hasHeaderActions = Boolean(
    selected &&
    (selected.folder === "Drafts" || canSend || Boolean(selected.sendQueueId) || canOrganize)
  )

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-background">
      <div className="shrink-0 border-b border-border/70 px-4 py-2 sm:px-8">
        <div className="flex min-h-10 items-center gap-2 sm:hidden">
          <Button variant="ghost" size="icon" onClick={onBack} aria-label={uiText("返回")}>
            <ArrowLeft className="h-4 w-4" />
          </Button>
          <div className="min-w-0 flex-1 truncate text-sm font-semibold">
            {selected?.subject || uiText("邮件详情")}
          </div>
          <Button
            variant="ghost"
            size="icon"
            disabled={!previousMessage}
            onClick={() => previousMessage && onSelect(previousMessage.id, previousMessage)}
            aria-label={uiText("上一封")}
          >
            <ArrowLeft className="h-4 w-4" />
          </Button>
          <Button
            variant="ghost"
            size="icon"
            disabled={!nextMessage}
            onClick={() => nextMessage && onSelect(nextMessage.id, nextMessage)}
            aria-label={uiText("下一封")}
          >
            <ArrowLeft className="h-4 w-4 rotate-180" />
          </Button>
          {selected && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="ghost" size="icon" aria-label={uiText("更多操作")}>
                  <Ellipsis className="h-4 w-4" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                {selected.folder === "Drafts" ? (
                  <DropdownMenuItem onSelect={() => onSelect(selected.id, selected)}>
                    <PencilLine className="h-4 w-4" />
                    {uiText("编辑草稿")}
                  </DropdownMenuItem>
                ) : (
                  <>
                    {canSend && (
                      <DropdownMenuItem onSelect={() => onReply(selected)}>
                        <Reply className="h-4 w-4" />
                        {uiText("回复")}
                      </DropdownMenuItem>
                    )}
                    {canSend && (
                      <DropdownMenuItem onSelect={() => onReplyAll(selected)}>
                        <ReplyAll className="h-4 w-4" />
                        {uiText("全部回复")}
                      </DropdownMenuItem>
                    )}
                    {canSend && (
                      <DropdownMenuItem onSelect={() => onForward(selected)}>
                        <Forward className="h-4 w-4" />
                        {uiText("转发")}
                      </DropdownMenuItem>
                    )}
                    {selected.sendQueueId && (
                      <DropdownMenuItem onSelect={() => onSendTimeline(selected)}>
                        <History className="h-4 w-4" />
                        {uiText("投递时间线")}
                      </DropdownMenuItem>
                    )}
                    {canOrganize && archiveAllowed && (
                      <DropdownMenuItem onSelect={() => onArchive(selected)}>
                        <Archive className="h-4 w-4" />
                        {isArchiveFolder(selected.folder) ? uiText("取消归档") : uiText("归档")}
                      </DropdownMenuItem>
                    )}
                    {canOrganize && (
                      <MessageOrganizeMenuItems
                        message={selected}
                        folders={folders}
                        externalRoles={externalRoles}
                        folderLabel={folderLabel}
                        canManageBlocked={canManageBlocked}
                        onMoveToFolder={onMoveToFolder}
                        onAllowSender={onAllowSender}
                      />
                    )}
                    {canOrganize && (
                      <DropdownMenuItem onSelect={() => onToggleRead(selected)}>
                        <MailCheck className="h-4 w-4" />
                        {selected.isRead ? uiText("标为未读") : uiText("标为已读")}
                      </DropdownMenuItem>
                    )}
                    {canOrganize && (
                      <DropdownMenuItem onSelect={() => onStar(selected)}>
                        <Star className={cn("h-4 w-4", selected.isStarred && "mail-star-active")} />
                        {selected.isStarred ? uiText("取消星标") : uiText("添加星标")}
                      </DropdownMenuItem>
                    )}
                  </>
                )}
                {canOrganize && (
                  <DropdownMenuItem
                    onSelect={() => onDelete(selected)}
                    className="text-destructive"
                  >
                    <Trash2 className="h-4 w-4" />
                    {uiText("删除")}
                  </DropdownMenuItem>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
        </div>
        <div className="hidden min-h-10 items-center justify-between gap-3 sm:flex">
          <div className="flex flex-wrap items-center gap-2">
            <Button variant="outline" size="sm" onClick={onBack}>
              <ArrowLeft className="h-4 w-4" />
              {uiText("返回")}
            </Button>
            {hasHeaderActions && (
              <span aria-hidden="true" className="mx-0.5 h-5 w-px shrink-0 bg-border/70" />
            )}
            {selected?.folder === "Drafts" ? (
              <Button variant="outline" size="sm" onClick={() => onSelect(selected.id, selected)}>
                <PencilLine className="h-4 w-4" />
                {uiText("编辑草稿")}
              </Button>
            ) : (
              <>
                {selected && canSend && (
                  <Button variant="default" size="sm" onClick={() => onReply(selected)}>
                    <Reply className="h-4 w-4" />
                    {uiText("回复")}
                  </Button>
                )}
                {selected && canSend && (
                  <Button variant="outline" size="sm" onClick={() => onReplyAll(selected)}>
                    <ReplyAll className="h-4 w-4" />
                    {uiText("全部回复")}
                  </Button>
                )}
                {selected && canSend && (
                  <Button variant="outline" size="sm" onClick={() => onForward(selected)}>
                    <Forward className="h-4 w-4" />
                    {uiText("转发")}
                  </Button>
                )}
                {selected?.sendQueueId && (
                  <Button variant="outline" size="sm" onClick={() => onSendTimeline(selected)}>
                    <History className="h-4 w-4" />
                    {uiText("投递时间线")}
                  </Button>
                )}
              </>
            )}
            {selected &&
              selected.folder !== "Drafts" &&
              canOrganize &&
              (canSend || Boolean(selected.sendQueueId)) && (
                <span aria-hidden="true" className="mx-0.5 h-5 w-px shrink-0 bg-border/70" />
              )}
            {selected?.folder !== "Drafts" && (
              <>
                {selected && canOrganize && archiveAllowed && (
                  <Button variant="outline" size="sm" onClick={() => onArchive(selected)}>
                    {isArchiveFolder(selected.folder) ? (
                      <ArchiveRestore className="h-4 w-4" />
                    ) : (
                      <Archive className="h-4 w-4" />
                    )}
                    {isArchiveFolder(selected.folder) ? uiText("取消归档") : uiText("归档")}
                  </Button>
                )}
                {selected && canOrganize && (
                  <DropdownMenu>
                    <DropdownMenuTrigger asChild>
                      <Button variant="outline" size="sm" aria-label={uiText("更多操作")}>
                        <Ellipsis className="h-4 w-4" />
                      </Button>
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="end">
                      <MessageOrganizeMenuItems
                        message={selected}
                        folders={folders}
                        externalRoles={externalRoles}
                        folderLabel={folderLabel}
                        canManageBlocked={canManageBlocked}
                        onMoveToFolder={onMoveToFolder}
                        onAllowSender={onAllowSender}
                      />
                    </DropdownMenuContent>
                  </DropdownMenu>
                )}
                {selected && canOrganize && (
                  <Button variant="outline" size="sm" onClick={() => onToggleRead(selected)}>
                    <MailCheck className="h-4 w-4" />
                    {selected.isRead ? uiText("标为未读") : uiText("标为已读")}
                  </Button>
                )}
                {selected && canOrganize && (
                  <Button variant="outline" size="sm" onClick={() => onStar(selected)}>
                    <Star className={cn("h-4 w-4", selected.isStarred && "mail-star-active")} />
                    {selected.isStarred ? uiText("取消星标") : uiText("添加星标")}
                  </Button>
                )}
              </>
            )}
            {selected && canOrganize && (
              <span aria-hidden="true" className="mx-0.5 h-5 w-px shrink-0 bg-border/70" />
            )}
            {selected && canOrganize && (
              <Button
                variant="outline"
                size="sm"
                className="border-destructive/30 text-destructive hover:border-destructive/50 hover:bg-destructive/10 hover:text-destructive"
                onClick={() => onDelete(selected)}
              >
                <Trash2 className="h-4 w-4" />
                {uiText("删除")}
              </Button>
            )}
          </div>
          <div className="flex items-center gap-2">
            <Button
              variant="ghost"
              size="sm"
              disabled={!previousMessage}
              onClick={() => previousMessage && onSelect(previousMessage.id, previousMessage)}
            >
              {uiText("上一封")}
            </Button>
            <Button
              variant="ghost"
              size="sm"
              disabled={!nextMessage}
              onClick={() => nextMessage && onSelect(nextMessage.id, nextMessage)}
            >
              {uiText("下一封")}
            </Button>
          </div>
        </div>
      </div>
      {loading && (
        <div aria-hidden="true" className="space-y-5 p-4 sm:p-8">
          <div className="flex items-start justify-between gap-4">
            <Skeleton className="h-6 w-2/3" />
            <Skeleton className="h-8 w-8 shrink-0" />
          </div>
          <div className="flex items-center gap-3 rounded-lg bg-muted/40 p-3">
            <Skeleton className="size-9 shrink-0 rounded-full" />
            <div className="min-w-0 flex-1 space-y-2">
              <Skeleton className="h-3.5 w-1/3" />
              <Skeleton className="h-3 w-2/5" />
            </div>
          </div>
          <div className="space-y-2.5 pt-2">
            <Skeleton className="h-4 w-full" />
            <Skeleton className="h-4 w-[92%]" />
            <Skeleton className="h-4 w-[87%]" />
            <Skeleton className="h-4 w-[64%]" />
          </div>
        </div>
      )}
      {!loading && !selected && (
        <div className="mail-empty grid flex-1 place-items-center p-6">
          <div className="text-center">
            <div className="mx-auto mb-3 flex size-14 items-center justify-center rounded-xl border border-border/70 bg-muted/80 text-muted-foreground">
              <MailX className="h-6 w-6" />
            </div>
            <p className="text-sm text-muted-foreground">{uiText("邮件不存在")}</p>
          </div>
        </div>
      )}
      {selected && (
        <ScrollArea className="min-h-0 flex-1">
          <div className="w-full px-4 py-4 sm:px-8 sm:py-6">
            <div className="space-y-5 border-b border-border/60 pb-5">
              <div className="flex items-start gap-3">
                <h1 className="min-w-0 flex-1 break-words text-xl font-semibold tracking-tight sm:text-2xl">
                  {selected.subject}
                </h1>
                {canOrganize && (
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    aria-label={selected.isStarred ? uiText("取消星标") : uiText("添加星标")}
                    className="text-muted-foreground mail-star-hover"
                    onClick={() => onStar(selected)}
                  >
                    <Star className={cn("h-5 w-5", selected.isStarred && "mail-star-active")} />
                  </Button>
                )}
              </div>
              <MessageMetaPanel
                message={selected}
                {...(canManageLabels
                  ? {
                      availableLabels: labels,
                      onAddLabel: (label: MailLabel) => onAddLabel(selected, label),
                      onRemoveLabel: (labelId: string) => onRemoveLabel(selected, labelId),
                      labelPending,
                    }
                  : {})}
              />
            </div>
            <div className="py-6 sm:py-8">
              {threadMessages.length > 1 && (
                <div className="mb-5 rounded-lg border border-border/70 bg-muted/20 p-3">
                  <div className="mb-2 text-sm font-medium">
                    {uiText("同会话邮件 ({0})", [threadMessages.length])}
                  </div>
                  <div className="space-y-1">
                    {threadMessages
                      .filter((item) => item.id !== selected.id)
                      .map((item) => (
                        <Button
                          type="button"
                          variant="ghost"
                          key={item.id}
                          onClick={() => onSelect(item.id, item)}
                          className="h-auto w-full justify-start truncate px-2 py-1 text-left text-sm font-normal"
                        >
                          {item.subject || uiText("(无主题)")}{" "}
                          <span className="ml-1 text-muted-foreground">
                            {formatDate(item.receivedAt)}
                          </span>
                        </Button>
                      ))}
                  </div>
                </div>
              )}
              <TranslatableMailBody key={selected.id} message={selected} language={language} />
              {selected.attachments && selected.attachments.length > 0 && (
                <div className="mt-8 rounded-xl border border-border/70 p-4">
                  <div className="mb-3 font-medium">{uiText("附件")}</div>
                  <div className="space-y-2">
                    {selected.attachments.map((a) => (
                      <MailAttachment
                        key={`${selected.id}-${a.id}`}
                        {...a}
                        href={attachmentHref(selected, a.id)}
                        sizeLabel={formatBytes(a.sizeBytes)}
                        allowed={canDownloadAttachments}
                      />
                    ))}
                  </div>
                </div>
              )}
            </div>
          </div>
        </ScrollArea>
      )}
    </div>
  )
}
export function TranslatableMailBody({
  message,
  language,
}: {
  message: MailMessage
  language: Language
}) {
  useUiLanguage()

  const [translatedText, setTranslatedText] = React.useState("")
  const [translatedHtml, setTranslatedHtml] = React.useState("")
  const [translatedProvider, setTranslatedProvider] = React.useState<"ai" | "builtin" | "">("")
  const [showTranslated, setShowTranslated] = React.useState(false)
  const [truncated, setTruncated] = React.useState(false)
  const { toast } = useToast()
  const targetLanguage = normalizeTranslationLanguage(language)
  // 判断用「界面上真正显示的那份正文」：有 HTML 就以 HTML 为准，
  // 纯文本部分可能塞满追踪链接（见 lib/translation-offer.ts 的说明）。
  const sourceText = React.useMemo(
    () => (stripHtml(message.bodyHtml || "") || message.bodyText || message.snippet || "").trim(),
    [message.bodyHtml, message.bodyText, message.snippet]
  )
  const shouldShow = targetLanguage && shouldOfferTranslation(sourceText, language)
  const publicSettings = useQuery({ queryKey: ["public-settings"], queryFn: api.publicSettings })
  const autoTranslateEnabled = publicSettings.data?.mailTranslateAuto === true
  const cidImages = React.useMemo(() => inlineImageSources(message), [message])
  const translatedMessage = React.useMemo<MailMessage>(
    () => ({ ...message, bodyText: translatedText, bodyHtml: translatedHtml }),
    [message, translatedHtml, translatedText]
  )
  const {
    mutate: translate,
    reset: resetTranslation,
    isPending: translationPending,
  } = useMutation({
    mutationFn: () =>
      message.externalAccountId
        ? api.translateExternalMessage(message.externalAccountId, message.id, targetLanguage!)
        : api.translateMessage(message.id, targetLanguage!),
    onSuccess: (result) => {
      setTranslatedText(result.translatedText)
      setTranslatedHtml(result.translatedHtml || "")
      setTranslatedProvider(result.provider || "builtin")
      setTruncated(result.truncated)
      setShowTranslated(true)
    },
    onError: (error) =>
      toast({
        title: "翻译失败",
        description: errorMessage(error),
      }),
  })

  // 管理员打开「外文邮件自动翻译」后，进入一封外文邮件就自动翻一次；同一封
  // 邮件同一界面语言只自动尝试一次，失败后不自动重试（还可用按钮手动重试）。
  const autoTranslateAttemptRef = React.useRef("")
  React.useEffect(() => {
    if (!autoTranslateEnabled || !shouldShow || !targetLanguage) return
    if (translatedText || translationPending) return
    const attemptKey = `${message.id}:${language}`
    if (autoTranslateAttemptRef.current === attemptKey) return
    autoTranslateAttemptRef.current = attemptKey
    translate()
  }, [
    autoTranslateEnabled,
    shouldShow,
    targetLanguage,
    translatedText,
    translationPending,
    message.id,
    language,
    translate,
  ])

  React.useEffect(() => {
    setTranslatedText("")
    setTranslatedHtml("")
    setTranslatedProvider("")
    setShowTranslated(false)
    setTruncated(false)
    resetTranslation()
  }, [language, message.id, resetTranslation])

  return (
    <>
      {(shouldShow || translatedText) && (
        <div className="mb-4 rounded-lg border border-border/70 bg-muted/30 p-3 text-sm">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="text-muted-foreground">
              {translatedText
                ? uiText("已翻译为 {0}，当前使用{1}", [
                    uiText(translationTargetLabel(language)),
                    translatedProvider === "ai" ? uiText("AI翻译") : uiText("谷歌翻译"),
                  ])
                : uiText("可翻译为中文")}
              {truncated && <span className="ml-1">{uiText("（内容较长，仅翻译前半部分）")}</span>}
            </div>
            <div className="flex items-center gap-2">
              {translatedText && (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={() => setShowTranslated((value) => !value)}
                >
                  {showTranslated ? uiText("显示原文") : uiText("显示译文")}
                </Button>
              )}
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={translationPending}
                onClick={() => translate()}
              >
                {translationPending
                  ? uiText("翻译中...")
                  : translatedText
                    ? uiText("重新翻译")
                    : uiText("翻译")}
              </Button>
            </div>
          </div>
        </div>
      )}
      {translatedText && showTranslated ? (
        <MailHtmlFrame
          key={`${message.id}:translated`}
          bodyHtml={translatedMessage.bodyHtml}
          bodyText={translatedMessage.bodyText}
          cidImages={cidImages}
        />
      ) : (
        <MailHtmlFrame
          key={message.id}
          bodyHtml={message.bodyHtml}
          bodyText={message.bodyText}
          cidImages={cidImages}
        />
      )}
    </>
  )
}
export function NewLabelButton({
  collapsed,
  pending,
  onCreate,
  editing,
  onEditingChange,
  onExpand,
}: {
  collapsed: boolean
  pending: boolean
  onCreate: (name: string) => void
  editing?: boolean
  onEditingChange?: (v: boolean) => void
  onExpand?: () => void
}) {
  useUiLanguage()

  const [internalEditing, setInternalEditing] = React.useState(false)
  const isEditing = editing ?? internalEditing
  const setEditingState = onEditingChange ?? setInternalEditing
  const [value, setValue] = React.useState("")
  if (collapsed) {
    return (
      <SidebarMenuButton
        className="justify-center px-0"
        onClick={() => {
          setEditingState(true)
          onExpand?.()
        }}
      >
        <Plus className="h-4 w-4" />
      </SidebarMenuButton>
    )
  }
  if (isEditing) {
    return (
      <form
        className="px-2 py-1"
        onSubmit={(event) => {
          event.preventDefault()
          const name = value.trim()
          if (!name) return
          onCreate(name)
          setValue("")
          setEditingState(false)
        }}
      >
        <Input
          autoFocus
          value={value}
          onChange={(event) => setValue(event.target.value)}
          onBlur={() => {
            if (!value.trim()) setEditingState(false)
          }}
          placeholder={uiText("新建标签")}
          disabled={pending}
        />
      </form>
    )
  }
  return (
    <SidebarMenuButton className="text-muted-foreground" onClick={() => setEditingState(true)}>
      <Plus className="h-4 w-4" />
      <span>{uiText("新建标签")}</span>
    </SidebarMenuButton>
  )
}

function cleanAddressList(items?: string[]) {
  return (items || []).map((item) => extractAddress(item)).filter(Boolean)
}

function sameMailTime(a?: string, b?: string) {
  if (!a || !b) return false
  const left = new Date(a).getTime()
  const right = new Date(b).getTime()
  return !Number.isNaN(left) && !Number.isNaN(right) && left === right
}

export function MessageMetaPanel({
  message,
  availableLabels,
  onAddLabel,
  onRemoveLabel,
  labelPending,
}: {
  message: MailMessage
  availableLabels?: MailLabel[]
  onAddLabel?: (label: MailLabel) => void
  onRemoveLabel?: (labelId: string) => void
  labelPending?: boolean
}) {
  useUiLanguage()

  const fromName = senderDisplayName(message)
  const fromAddressRaw = senderAddress(message)
  const fromAddress = fromAddressRaw || uiText("未知发件人地址")
  const to = cleanAddressList(message.to)
  const cc = cleanAddressList(message.cc)
  const bcc = cleanAddressList(message.bcc)
  const deliveredTo = extractAddress(message.recipientAddress || message.mailboxAddress || "")
  // 投递地址已经出现在收件人里就不再重复一行；只有别名/密送投递才补出来。
  const showDeliveredTo = Boolean(deliveredTo) && !to.includes(deliveredTo)
  const showSentAt = Boolean(message.sentAt) && !sameMailTime(message.sentAt, message.receivedAt)
  const labels = message.labels || []
  const canManageLabels = Boolean(availableLabels && onAddLabel && onRemoveLabel)

  return (
    <div data-message-meta className="flex min-w-0 items-start gap-3 text-sm">
      <SenderAvatar name={fromName} address={fromAddressRaw} size={40} />
      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 items-baseline justify-between gap-3">
          <span
            className="min-w-0 truncate font-medium text-foreground"
            title={senderTitle(message)}
          >
            {fromName}
          </span>
          <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
            {formatDateTime(message.receivedAt)}
          </span>
        </div>
        <div className="mt-0.5 truncate text-xs text-muted-foreground" title={fromAddress}>
          {fromAddress}
        </div>
        <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs leading-5">
          <div className="flex min-w-0 items-baseline gap-1.5">
            <span className="shrink-0 text-muted-foreground/70">{uiText("收件人")}</span>
            <AddressList values={to} empty={uiText("未填写收件人")} />
          </div>
          {cc.length > 0 && (
            <div className="flex min-w-0 items-baseline gap-1.5">
              <span className="shrink-0 text-muted-foreground/70">{uiText("抄送")}</span>
              <AddressList values={cc} />
            </div>
          )}
          {bcc.length > 0 && (
            <div className="flex min-w-0 items-baseline gap-1.5">
              <span className="shrink-0 text-muted-foreground/70">{uiText("密送")}</span>
              <AddressList values={bcc} />
            </div>
          )}
          {showDeliveredTo && (
            <div className="flex min-w-0 items-baseline gap-1.5">
              <span className="shrink-0 text-muted-foreground/70">{uiText("投递邮箱")}</span>
              <span className="break-all text-foreground/80">{deliveredTo}</span>
            </div>
          )}
          {showSentAt && (
            <div className="flex min-w-0 items-baseline gap-1.5">
              <span className="shrink-0 text-muted-foreground/70">{uiText("发送时间")}</span>
              <span className="tabular-nums text-foreground/80">
                {formatDateTime(message.sentAt)}
              </span>
            </div>
          )}
          {(labels.length > 0 || canManageLabels) && (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-muted-foreground/70">{uiText("标签")}</span>
              {labels.map((label) => {
                return (
                  <Badge
                    key={label.id}
                    variant="outline"
                    className="label-badge group/badge gap-1.5 rounded-lg font-normal"
                  >
                    <span
                      className="h-2.5 w-2.5 shrink-0 rounded-[2px]"
                      style={{ backgroundColor: labelDotColor(label) }}
                    />
                    <span>{label.name}</span>
                    {onRemoveLabel && (
                      <Button
                        type="button"
                        variant="ghost"
                        className="label-badge-delete -mr-0.5 flex h-3.5 w-3.5 items-center justify-center rounded-full p-0 hover:bg-muted [&_svg]:size-2.5"
                        onClick={() => onRemoveLabel(label.id)}
                        disabled={labelPending}
                        aria-label={uiText("移除标签 {0}", [label.name])}
                      >
                        <X className="h-2.5 w-2.5" />
                      </Button>
                    )}
                  </Badge>
                )
              })}
              {availableLabels && onAddLabel && onRemoveLabel && (
                <DropdownMenu>
                  <DropdownMenuTrigger asChild>
                    <Button
                      type="button"
                      variant="ghost"
                      className="inline-flex h-[22px] w-[22px] shrink-0 items-center justify-center rounded-lg border border-border/70 p-0 text-xs text-muted-foreground hover:border-brand/30 hover:bg-brand-soft hover:text-brand [&_svg]:size-3"
                      aria-label={uiText("添加标签")}
                    >
                      <Plus className="h-3 w-3" />
                    </Button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="start" className="w-48">
                    {availableLabels.length === 0 && (
                      <DropdownMenuItem disabled>{uiText("请先在侧栏新建标签")}</DropdownMenuItem>
                    )}
                    {availableLabels.map((label) => {
                      const active = labels.some(
                        (l) =>
                          l.id === label.id ||
                          l.name.trim().toLowerCase() === label.name.trim().toLowerCase()
                      )
                      return (
                        <DropdownMenuCheckboxItem
                          key={label.id}
                          checked={active}
                          onSelect={(event) => {
                            event.preventDefault()
                            if (active) onRemoveLabel(label.id)
                            else onAddLabel(label)
                          }}
                        >
                          <span
                            className="mr-2 h-2.5 w-2.5 rounded-[2px]"
                            style={{ backgroundColor: labelDotColor(label) }}
                          />
                          <span>{label.name}</span>
                        </DropdownMenuCheckboxItem>
                      )
                    })}
                  </DropdownMenuContent>
                </DropdownMenu>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  )
}

function AddressList({ values, empty = "无" }: { values: string[]; empty?: string }) {
  useUiLanguage()

  if (values.length === 0) return <span className="text-muted-foreground/70">{empty}</span>
  return (
    <span className="min-w-0 break-all text-foreground/80" title={values.join(", ")}>
      {values.join(", ")}
    </span>
  )
}
