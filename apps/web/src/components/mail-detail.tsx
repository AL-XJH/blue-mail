import * as React from "react"
import {
  ArrowLeft,
  ArrowUp,
  Archive,
  ArchiveRestore,
  ChevronDown,
  ChevronUp,
  Copy,
  Ellipsis,
  FolderInput,
  Forward,
  History,
  MailCheck,
  MailX,
  Paperclip,
  PencilLine,
  Plus,
  Reply,
  ReplyAll,
  Search,
  ShieldCheck,
  Star,
  Trash2,
  TriangleAlert,
  X,
} from "lucide-react"

import { useMutation, useQuery } from "@tanstack/react-query"

import { searchableMailHtml } from "@/components/mail-content"
import { Dialog, DialogContent, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { MAX_SEARCH_QUERY_LENGTH } from "@/lib/mail-pagination"
import { textPreviewMatches } from "@/lib/mail-text-preview"
import { MailHtmlFrame } from "@/components/mail-html-frame"
import { DetailSkeleton, MailEmptyState } from "@/components/mail-list-parts"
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
import { ScrollArea } from "@/components/ui/scroll-area"
import { Skeleton } from "@/components/ui/skeleton"
import { api } from "@/lib/api"
import { copyToClipboard } from "@/lib/clipboard"
import type { MailFolder, MailLabel, MailMessage } from "@/lib/api-types"
import { uiText, type Language, useLanguage as useUiLanguage } from "@/lib/language"
import {
  externalActionAllowed,
  externalMirrorRole,
  externalMoveTargetAllowed,
} from "@/lib/external-organize"
import { toast } from "@/hooks/use-toast"
import { errorMessage } from "@/lib/ui-errors"
import {
  distinctReplyTo,
  filterMailAttachments,
  extractAddress,
  inlineImageSources,
  isArchiveFolder,
  labelDotColor,
  mailLabelMembership,
  mailSizeLabel,
  normalizeTranslationLanguage,
  readerAddressInput,
  senderAddress,
  senderDisplayName,
  senderTitle,
  sameEmailAddress,
  translationTargetLabel,
} from "@/lib/mail-format"
import { mailMessageKey } from "@/lib/mail-message-cache"
import type { ComposeToAddress } from "@/lib/mail-mailto"
import { mailBodyFindTerm, mailBodyFindTerms, mailRecipientPatterns, senderSearchQuery } from "@/lib/mail-search"
import { stripHtml } from "@/lib/mail-html-text"
import { requireMailTranslation, translationSnapshot } from "@/lib/mail-translation"
import { shouldOfferTranslation } from "@/lib/translation-offer"
import { cn, formatDate, formatDateTime } from "@/lib/utils"

// 触屏端没有右键菜单；详情页里的⋯菜单必须能完成列表右键里的整理动作。
// 文件夹只列可移动的目标：外部导入件只能进该账号的镜像文件夹，后端按角色解析，
// 任意本地自定义文件夹会被 400 拒绝，所以这里直接不展示。
function MessageOrganizeMenuItems({
  message,
  folders,
  externalRoles,
  folderLabel,
  canManageBlocked,
  showLeadingSeparator = false,
  onMoveToFolder,
  onAllowSender,
}: {
  message: MailMessage
  folders: MailFolder[]
  externalRoles: ReadonlySet<string>
  folderLabel: (folder: MailFolder) => string
  canManageBlocked: boolean
  showLeadingSeparator?: boolean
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
      {showLeadingSeparator && (canManageBlocked || movableFolders.length > 0) && (
        <div role="separator" className="-mx-1 my-1 h-px bg-border/60" />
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

export function MessageDetailError({
  error,
  retrying,
  onRetry,
}: {
  error: unknown
  retrying: boolean
  onRetry: () => void
}) {
  return (
    <div role="alert" className="flex h-full min-h-0 flex-1 overflow-y-auto">
      <div className="m-auto min-w-0">
        <MailEmptyState
          text={errorMessage(error)}
          tone="danger"
          icon={<TriangleAlert className="size-6" />}
          action={
            <Button variant="outline" size="sm" disabled={retrying} onClick={onRetry}>
              {uiText(retrying ? "正在重试…" : "重试")}
            </Button>
          }
        />
      </div>
    </div>
  )
}

export function CompactMessageDetail({
  searchQuery = "",
  searchTerm,
  selected,
  threadMessages,
  loading,
  failure,
  labels,
  labelPending,
  previousMessage,
  nextMessage,
  nextUnreadButton,
  onBack,
  onSelect,
  onStar,
  onReply,
  onReplyAll,
  onComposeTo,
  onSearchSender,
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
  canEditDrafts,
  canOrganize,
  canManageLabels,
  canManageBlocked,
  canDownloadAttachments,
  attachmentsStoredLocally,
  language,
}: {
  selected?: MailMessage
  searchTerm?: string
  searchQuery?: string
  threadMessages: MailMessage[]
  loading: boolean
  failure?: React.ReactNode
  labels: MailLabel[]
  labelPending: boolean
  previousMessage?: MailMessage
  nextMessage?: MailMessage
  nextUnreadButton?: React.ReactNode
  onBack: () => void
  onSelect: (id: string | null, message?: MailMessage) => void
  onStar?: (message: MailMessage) => void
  onReply: (message: MailMessage) => void
  onReplyAll: (message: MailMessage) => void
  onComposeTo?: ComposeToAddress
  onSearchSender: (query: string) => void
  onForward: (message: MailMessage) => void
  onSendTimeline?: (message: MailMessage) => void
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
  canEditDrafts: boolean
  canOrganize: boolean
  canManageLabels: boolean
  canManageBlocked: boolean
  canDownloadAttachments: boolean
  attachmentsStoredLocally: boolean
  language: Language
}) {
  useUiLanguage()
  const toolbar = React.useRef<HTMLDivElement>(null)
  const attachmentTarget = React.useRef<HTMLDivElement>(null)
  React.useLayoutEffect(() => {
    if (
      document.documentElement.dataset.input !== "keyboard" ||
      document.activeElement !== document.body
    )
      return
    const buttons = toolbar.current?.querySelectorAll<HTMLButtonElement>("[data-reader-back]")
    Array.from(buttons || [])
      .find((button) => button.getClientRects().length)
      ?.focus()
  }, [])
  const archiveAllowed =
    !selected?.externalAccountId || externalActionAllowed("archive", selected.folder, externalRoles)
  const hasHeaderActions = Boolean(
    selected &&
    (canOrganize ||
      (selected.folder === "Drafts"
        ? canEditDrafts
        : canSend || Boolean(onSendTimeline && selected.sendQueueId)))
  )

  return (
    <div className="@container/reader flex min-h-0 flex-1 flex-col bg-background">
      <div
        ref={toolbar}
        className="shrink-0 border-b border-border/80 bg-card px-2 py-2 @lg/reader:px-4 @3xl/reader:px-6"
      >
        <div className="flex min-h-10 items-center gap-1 @xs/reader:gap-2 sm:hidden">
          <Button
            data-reader-back
            variant="ghost"
            size="icon"
            onClick={onBack}
            aria-label={uiText("返回")}
          >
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
          {nextUnreadButton}
          {selected && (hasHeaderActions || (selected.folder !== "Drafts" && onStar)) && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="ghost" size="icon" aria-label={uiText("更多操作")}>
                  <Ellipsis className="h-4 w-4" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                {selected.folder === "Drafts" ? (
                  canEditDrafts && (
                    <DropdownMenuItem onSelect={() => onSelect(selected.id, selected)}>
                      <PencilLine className="h-4 w-4" />
                      {uiText("编辑草稿")}
                    </DropdownMenuItem>
                  )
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
                    {onSendTimeline && selected.sendQueueId && (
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
                        showLeadingSeparator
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
                    {onStar && (
                      <DropdownMenuItem onSelect={() => onStar(selected)}>
                        <Star
                          className={cn(
                            "h-4 w-4",
                            selected.isStarred &&
                              "mail-star-active stroke-warning-strong dark:stroke-current"
                          )}
                        />
                        {selected.isStarred ? uiText("取消星标") : uiText("添加星标")}
                      </DropdownMenuItem>
                    )}
                  </>
                )}
                {canOrganize && (
                  <DropdownMenuItem
                    onSelect={() => onDelete(selected)}
                    className="text-destructive dark:[--destructive:346_78%_76%]"
                  >
                    <Trash2 className="h-4 w-4" />
                    {uiText("删除")}
                  </DropdownMenuItem>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
        </div>
        <div className="hidden min-h-10 flex-wrap items-center gap-1.5 sm:flex @4xl/reader:gap-2">
          <div className="contents @max-4xl/reader:[&>button]:px-2 @max-xl/reader:[&>button]:gap-1 @max-xl/reader:[&>button]:px-1.5">
            <Button data-reader-back variant="outline" size="sm" onClick={onBack}>
              <ArrowLeft className="h-4 w-4" />
              {uiText("返回")}
            </Button>
            {hasHeaderActions && (
              <span
                aria-hidden="true"
                className="mx-0.5 hidden h-5 w-px shrink-0 bg-border @5xl/reader:inline"
              />
            )}
            {selected?.folder === "Drafts" ? (
              canEditDrafts && (
                <Button variant="outline" size="sm" onClick={() => onSelect(selected.id, selected)}>
                  <PencilLine className="h-4 w-4" />
                  {uiText("编辑草稿")}
                </Button>
              )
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
                {onSendTimeline && selected?.sendQueueId && (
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
              (canSend || Boolean(onSendTimeline && selected.sendQueueId)) && (
                <span
                  aria-hidden="true"
                  className="mx-0.5 hidden h-5 w-px shrink-0 bg-border @5xl/reader:inline"
                />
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
                      <Button
                        variant="outline"
                        size="icon"
                        className="h-8 w-8"
                        aria-label={uiText("更多操作")}
                      >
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
              </>
            )}
            {selected && canOrganize && (
              <span
                aria-hidden="true"
                className="mx-0.5 hidden h-5 w-px shrink-0 bg-border @5xl/reader:inline"
              />
            )}
            {selected && canOrganize && (
              <Button
                variant="outline"
                size="sm"
                onClick={() => onDelete(selected)}
                className="border-destructive/30 text-destructive dark:[--destructive:346_78%_76%] hover:bg-destructive/10 hover:text-destructive"
              >
                <Trash2 className="h-4 w-4" />
                {uiText("删除")}
              </Button>
            )}
          </div>
          <div className="ml-auto flex items-center gap-1 rounded-lg bg-muted/60 text-muted-foreground">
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
            {nextUnreadButton}
          </div>
        </div>
      </div>
      {loading && <DetailSkeleton compact />}
      {failure}
      {!loading && !selected && !failure && (
        <div className="grid flex-1 place-items-center">
          <MailEmptyState text={uiText("邮件不存在")} icon={<MailX className="size-6" />} />
        </div>
      )}
      {selected && (
        <ScrollArea
          key={mailMessageKey(selected.id, selected.externalAccountId)}
          className="min-h-0 flex-1"
        >
          <div className="w-full">
            <div className="space-y-4 border-b border-border/80 bg-card p-4 @lg/reader:p-6">
              <div className="flex items-start gap-3">
                <h1 className="min-w-0 flex-1 text-xl leading-snug font-semibold tracking-tight [overflow-wrap:anywhere] @xl/reader:text-2xl">
                  {selected.subject || uiText("(无主题)")}
                </h1>
                {onStar && (
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    aria-label={selected.isStarred ? uiText("取消星标") : uiText("添加星标")}
                    className="shrink-0 text-muted-foreground mail-star-hover [&_svg]:size-5"
                    onClick={() => onStar(selected)}
                  >
                    <Star
                      className={cn(
                        "h-5 w-5",
                        selected.isStarred &&
                          "mail-star-active stroke-warning-strong dark:stroke-current"
                      )}
                    />
                  </Button>
                )}
              </div>
              <MessageMetaPanel
                searchTerm={searchTerm ?? mailBodyFindTerm(searchQuery, attachmentsStoredLocally)}
                message={selected}
                recipientQuery={attachmentsStoredLocally ? searchQuery : ""}
                onSearchSender={onSearchSender}
                onComposeTo={onComposeTo}
                attachmentTarget={canDownloadAttachments ? attachmentTarget : undefined}
                {...(canManageLabels
                  ? {
                      availableLabels: labels,
                      onAddLabel,
                      onRemoveLabel,
                      labelPending,
                    }
                  : {})}
              />
            </div>
            <div className="p-4 @lg/reader:px-6">
              {threadMessages.length > 1 && (
                <ThreadMessages
                  selectedId={selected.id}
                  threadMessages={threadMessages}
                  onSelect={onSelect}
                  language={language}
                />
              )}
              <MessageContent
                searchQuery={searchQuery}
                selected={selected}
                onComposeTo={onComposeTo}
                attachmentTarget={attachmentTarget}
                language={language}
                canDownloadAttachments={canDownloadAttachments}
                attachmentsStoredLocally={attachmentsStoredLocally}
              />
            </div>
          </div>
        </ScrollArea>
      )}
    </div>
  )
}

// 单封已读、星标补丁会替换会话数组。复用未变的成员，避免重新解码发件人和格式化时间。
const ThreadMessageRow = React.memo(function ThreadMessageRow({
  item,
  language,
  onOpen,
}: {
  item: MailMessage
  language: Language
  onOpen: (item: MailMessage) => void
}) {
  return (
    <Button
      type="button"
      variant="ghost"
      onClick={() => onOpen(item)}
      className="relative grid h-auto min-h-9 w-full min-w-0 grid-cols-[minmax(0,1fr)_auto] items-baseline gap-x-3 gap-y-0.5 py-2 pr-2 pl-5 text-left text-sm font-normal hover:bg-brand-soft/70 focus-visible:bg-brand-soft focus-visible:ring-inset focus-visible:ring-offset-0 @lg/reader:grid-cols-[min(25%,12rem)_minmax(0,1fr)_auto]"
    >
      {item.isRead === false && (
        <span className="absolute top-[15px] left-2 size-1.5 rounded-full bg-brand ring-2 ring-brand/10">
          <span className="sr-only">{uiText("未读")}</span>
        </span>
      )}
      <span
        className={cn("truncate", item.isRead === false ? "font-semibold" : "font-medium")}
        title={senderTitle(item)}
      >
        {senderDisplayName(item)}
      </span>
      <span
        className={cn(
          "col-span-full truncate @lg/reader:col-span-1",
          item.isRead === false ? "font-semibold" : "text-foreground/85"
        )}
      >
        {item.subject || uiText("(无主题)")}
      </span>
      {item.snippet && (
        <span className="col-span-full truncate text-xs text-muted-foreground @lg/reader:col-start-2">
          {item.snippet}
        </span>
      )}
      <span
        className={cn(
          "-col-start-2 row-start-1 text-xs tabular-nums",
          item.isRead === false ? "font-medium text-brand-strong" : "text-muted-foreground"
        )}
      >
        {formatDate(item.receivedAt, language)}
      </span>
    </Button>
  )
})

function ThreadMessages({
  selectedId,
  threadMessages,
  onSelect,
  language,
}: {
  selectedId: string
  threadMessages: MailMessage[]
  onSelect: (id: string | null, message?: MailMessage) => void
  language: Language
}) {
  // 已复用的行也要按最新权限处理打开草稿等操作。
  const select = React.useRef(onSelect)
  React.useLayoutEffect(() => {
    select.current = onSelect
  }, [onSelect])
  const open = React.useCallback((item: MailMessage) => select.current(item.id, item), [])
  const [expanded, setExpanded] = React.useState(threadMessages.length <= 4)
  const listId = React.useId()
  const others = React.useMemo(
    () => threadMessages.filter((item) => item.id !== selectedId),
    [threadMessages, selectedId]
  )
  const unread = React.useMemo(() => others.filter((item) => item.isRead === false), [others])
  const rows = React.useMemo(
    () =>
      expanded &&
      others.map((item) => (
        <ThreadMessageRow key={item.id} item={item} language={language} onOpen={open} />
      )),
    [expanded, others, language, open]
  )
  return (
    <div className="mb-4 min-w-0 rounded-lg border border-border/80 bg-card p-1.5 shadow-[var(--control-shadow)]">
      <div className="flex flex-wrap items-center justify-between gap-1">
        <Button
          type="button"
          variant="ghost"
          size="sm"
          aria-controls={listId}
          aria-expanded={expanded}
          onClick={() => setExpanded((value) => !value)}
        >
          <ChevronDown className={cn("transition-transform", !expanded && "-rotate-90")} />
          {uiText("同会话邮件 ({0})", [threadMessages.length])}
        </Button>
        {unread.length > 0 && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="border-brand/15 bg-brand-soft px-2 text-brand-strong hover:bg-brand/15 hover:text-brand-strong"
            onClick={() => onSelect(unread[0].id, unread[0])}
          >
            {uiText("首封未读 ({0})", [unread.length])}
          </Button>
        )}
      </div>
      <div
        id={listId}
        hidden={!expanded}
        className="mt-1 max-h-60 space-y-0.5 overflow-y-auto border-t border-border/70 pt-1"
      >
        {rows}
      </div>
    </div>
  )
}

export function DetailedMessageContent({
  searchQuery = "",
  message,
  threadMessages,
  onSelect,
  language,
  canDownloadAttachments,
  attachmentsStoredLocally,
  placeholder,
  children,
  searchTerm,
  onComposeTo,
  ...labels
}: Omit<
  React.ComponentProps<typeof MessageMetaPanel>,
  "message" | "attachmentTarget" | "recipientQuery"
> & {
  message?: MailMessage
  searchQuery?: string
  threadMessages: MailMessage[]
  onSelect: (id: string | null, message?: MailMessage) => void
  language: Language
  canDownloadAttachments: boolean
  attachmentsStoredLocally: boolean
  placeholder: React.ReactNode
  children: React.ReactNode
}) {
  const attachmentTarget = React.useRef<HTMLDivElement>(null)
  if (!message) return placeholder
  return (
    <div
      key={mailMessageKey(message.id, message.externalAccountId)}
      className="@container/reader flex h-full min-h-0 flex-col bg-background"
    >
      <div className="max-h-[50%] shrink-0 overflow-y-auto border-b border-border/80 bg-card p-4 @lg/reader:px-6 @lg/reader:py-5">
        {children}
        <MessageMetaPanel
          message={message}
          onComposeTo={onComposeTo}
          searchTerm={searchTerm ?? mailBodyFindTerm(searchQuery, attachmentsStoredLocally)}
          recipientQuery={attachmentsStoredLocally ? searchQuery : ""}
          attachmentTarget={canDownloadAttachments ? attachmentTarget : undefined}
          {...labels}
        />
      </div>
      <ScrollArea className="min-h-0 flex-1">
        <div className="p-4 @lg/reader:px-6">
          {threadMessages.length > 1 && (
            <ThreadMessages
              selectedId={message.id}
              threadMessages={threadMessages}
              onSelect={onSelect}
              language={language}
            />
          )}
          <MessageContent
            searchQuery={searchQuery}
            selected={message}
            onComposeTo={onComposeTo}
            attachmentTarget={attachmentTarget}
            language={language}
            canDownloadAttachments={canDownloadAttachments}
            attachmentsStoredLocally={attachmentsStoredLocally}
          />
        </div>
      </ScrollArea>
    </div>
  )
}

// 无附件的阅读路径无需下载预览器。仅附件区等待分块，不挂起正文或工具栏。
const MessageAttachments = React.lazy(() =>
  import("@/components/mail-attachment").then((module) => ({ default: module.MessageAttachments }))
)

// 仅在当前阅读器内部定位，避免使用 URL 锚点影响邮件深链或命中另一布局。
function focusReaderSection(target: HTMLElement | null) {
  target?.focus({ preventScroll: true })
  target?.scrollIntoView({ block: "start", inline: "nearest" })
}

const MessageContent = React.memo(function MessageContent({
  searchQuery,
  selected,
  onComposeTo,
  attachmentTarget,
  language,
  canDownloadAttachments,
  attachmentsStoredLocally,
}: AddressActions & {
  selected: MailMessage
  searchQuery: string
  attachmentTarget: React.RefObject<HTMLDivElement | null>
  language: Language
  canDownloadAttachments: boolean
  attachmentsStoredLocally: boolean
}) {
  const bodyTarget = React.useRef<HTMLDivElement>(null)
  const findTerms = React.useMemo(
    () => mailBodyFindTerms(searchQuery, attachmentsStoredLocally),
    [searchQuery, attachmentsStoredLocally]
  )
  return (
    <>
      <div ref={bodyTarget} tabIndex={-1} className="scroll-mt-4">
        <TranslatableMailBody
          findTerms={findTerms}
          onComposeTo={onComposeTo}
          key={selected.id}
          message={selected}
          language={language}
          canDownloadAttachments={canDownloadAttachments}
        />
      </div>
      {selected.attachments != null &&
        (!Array.isArray(selected.attachments) || selected.attachments.length > 0) && (
          <div
            ref={attachmentTarget}
            tabIndex={-1}
            role="region"
            aria-label={uiText("邮件附件")}
            className="mt-5 scroll-mt-4 rounded-lg border border-border/80 bg-card p-3 shadow-[var(--control-shadow)] focus-visible:outline-brand @lg/reader:p-4"
          >
            <div className="mb-3 flex flex-wrap items-center justify-between gap-2 text-sm font-semibold">
              {uiText("附件")}
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => focusReaderSection(bodyTarget.current)}
              >
                <ArrowUp />
                {uiText("返回正文")}
              </Button>
            </div>
            <React.Suspense fallback={<Skeleton className="h-16 w-full" />}>
              <MessageAttachments
                id={selected.id}
                externalAccountId={selected.externalAccountId}
                attachments={selected.attachments}
                storedLocally={attachmentsStoredLocally}
                allowed={canDownloadAttachments}
              />
            </React.Suspense>
          </div>
        )}
    </>
  )
})

type MailBodyProps = AddressActions & {
  findTerms: readonly string[]
  message: MailMessage
  language: Language
  canDownloadAttachments: boolean
}

function TranslatableMailBody(props: MailBodyProps) {
  const { message, language } = props
  // 切换账号、邮件或目标语言时同步隔离译文和请求状态。挂载后再 reset
  // 会把刚启动的自动翻译也重置掉，允许在同一封信上重复发起请求。
  const [source, setSource] = React.useState(() => translationSnapshot(message))
  const next = translationSnapshot(message, source)
  if (next !== source) setSource(next)
  const key = JSON.stringify([message.externalAccountId, message.id, language, next.revision])
  return (
    <MailTranslationView
      findTerms={props.findTerms}
      onComposeTo={props.onComposeTo}
      key={key}
      language={language}
      id={message.id}
      externalAccountId={message.externalAccountId}
      bodyHtml={message.bodyHtml}
      bodyText={message.bodyText}
      snippet={message.snippet}
      attachments={props.canDownloadAttachments ? message.attachments : undefined}
    />
  )
}

// 已读、星标和标签更新无需重新解析正文或重建 iframe 文档。
const MailTranslationView = React.memo(function MailTranslationView({
  findTerms,
  id,
  externalAccountId,
  bodyHtml,
  bodyText,
  snippet,
  onComposeTo,
  attachments,
  language,
}: Pick<
  MailMessage,
  "id" | "externalAccountId" | "bodyHtml" | "bodyText" | "snippet" | "attachments"
> & AddressActions & {
  findTerms: readonly string[]
  language: Language
}) {
  useUiLanguage()

  const [translatedText, setTranslatedText] = React.useState("")
  const [translatedHtml, setTranslatedHtml] = React.useState("")
  const [translatedProvider, setTranslatedProvider] = React.useState<"ai" | "builtin" | "">("")
  const [showTranslated, setShowTranslated] = React.useState(false)
  const [truncated, setTruncated] = React.useState(false)
  const targetLanguage = normalizeTranslationLanguage(language)
  // 判断用「界面上真正显示的那份正文」：有 HTML 就以 HTML 为准，
  // 纯文本部分可能塞满追踪链接（见 lib/translation-offer.ts 的说明）。
  const shouldShow = React.useMemo(() => {
    if (!targetLanguage) return false
    const text = (bodyHtml && stripHtml(bodyHtml)) || bodyText || snippet || ""
    return shouldOfferTranslation(text, language)
  }, [bodyHtml, bodyText, language, snippet, targetLanguage])
  const publicSettings = useQuery({
    queryKey: ["public-settings"],
    queryFn: api.publicSettings,
    staleTime: 5 * 60_000,
  })
  const autoTranslateEnabled = publicSettings.data?.mailTranslateAuto === true
  const cidImages = React.useMemo(
    () => inlineImageSources({ id, externalAccountId, attachments }),
    [id, externalAccountId, attachments]
  )
  const { mutate: requestTranslation, isPending: translationPending } = useMutation({
    mutationFn: async () => {
      const result = externalAccountId
        ? await api.translateExternalMessage(externalAccountId, id, targetLanguage)
        : await api.translateMessage(id, targetLanguage)
      return requireMailTranslation(result, targetLanguage)
    },
  })
  const translate = React.useCallback(() => {
    // 仅当前仍挂载的观察者消费结果，离开邮件后不弹旧请求的错误。
    requestTranslation(undefined, {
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
  }, [requestTranslation])

  // 管理员打开「外文邮件自动翻译」后，进入一封外文邮件就自动翻一次；同一封
  // 邮件同一界面语言只自动尝试一次，失败后不自动重试（还可用按钮手动重试）。
  const autoTranslateAttemptRef = React.useRef("")
  React.useEffect(() => {
    if (!autoTranslateEnabled || !shouldShow || !targetLanguage) return
    if (translatedText || translationPending) return
    const attemptKey = `${id}:${language}`
    if (autoTranslateAttemptRef.current === attemptKey) return
    autoTranslateAttemptRef.current = attemptKey
    translate()
  }, [
    autoTranslateEnabled,
    shouldShow,
    targetLanguage,
    translatedText,
    translationPending,
    id,
    language,
    translate,
  ])

  return (
    <>
      {(shouldShow || translatedText) && (
        <div className="mb-4 rounded-lg border border-brand/20 bg-brand-soft/60 px-3 py-2 text-sm">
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
          onComposeTo={onComposeTo}
          key={`${id}:translated`}
          findQuery=""
          bodyHtml={translatedHtml}
          bodyText={translatedText}
          cidImages={cidImages}
        />
      ) : (
        <MailHtmlFrame
          onComposeTo={onComposeTo}
          findQuery={findTerms[0] ?? ""}
          findTerms={findTerms}
          key={id}
          bodyHtml={bodyHtml}
          bodyText={bodyText}
          cidImages={cidImages}
        />
      )}
    </>
  )
})

function cleanAddressList(items?: string[]) {
  return (items || []).map((item) => extractAddress(item)).filter(Boolean)
}

function sameMailTime(a?: string, b?: string) {
  if (!a || !b) return false
  const left = new Date(a).getTime()
  const right = new Date(b).getTime()
  return !Number.isNaN(left) && !Number.isNaN(right) && left === right
}

type AddressActions = { onComposeTo?: ComposeToAddress }

// 保持邮件头里的单个地址可换行。仅对可以无损回填写信框的地址开放操作。
function ReaderAddress({
  address,
  to,
  onComposeTo,
  truncate,
  matched,
}: AddressActions & { address: string; to?: string; truncate?: boolean; matched?: boolean }) {
  const className = truncate ? "min-w-0 truncate" : "max-w-full break-all whitespace-normal"
  const content = matched ? (
    <mark className="rounded-sm bg-amber-200 text-amber-950 dark:bg-amber-400/30 dark:text-amber-100">
      {address}
    </mark>
  ) : (
    address
  )
  if (!to || !onComposeTo) {
    return (
      <bdi dir="ltr" className={className} title={address}>
        {content}
      </bdi>
    )
  }
  const label = uiText("给 {0} 写新邮件", [address])
  return (
    <Button
      type="button"
      variant="link"
      dir="ltr"
      className={cn(
        "inline h-auto rounded-sm p-0 text-left align-baseline text-xs font-normal text-brand-strong underline-offset-2",
        className
      )}
      title={label}
      aria-label={label}
      onClick={() => onComposeTo(to)}
    >
      {content}
    </Button>
  )
}

// 星标、标签和列表勾选不影响收件人。按原始地址数组复用解析结果和展开状态。
const MessageRecipients = React.memo(function MessageRecipients({
  to: rawTo,
  cc: rawCc,
  bcc: rawBcc,
  deliveredTo: rawDeliveredTo,
  query,
  onComposeTo,
}: Pick<MailMessage, "to" | "cc" | "bcc"> &
  AddressActions & { deliveredTo: string; query: string }) {
  useUiLanguage()
  const patterns = React.useMemo(() => (query ? mailRecipientPatterns(query) : undefined), [query])
  const to = cleanAddressList(rawTo)
  const cc = cleanAddressList(rawCc)
  const bcc = cleanAddressList(rawBcc)
  const deliveredTo = extractAddress(rawDeliveredTo)
  // 投递地址已经出现在收件人里就不再重复一行；只有别名/密送投递才补出来。
  const showDeliveredTo =
    Boolean(deliveredTo) &&
    ![to, cc, bcc].some((list) => list.some((address) => sameEmailAddress(address, deliveredTo)))
  return (
    <>
      <div className="flex min-w-0 items-start gap-1.5 @max-lg/reader:contents">
        <span className="shrink-0 leading-6 text-muted-foreground">{uiText("收件人")}</span>
        <AddressList
          values={to}
          pattern={patterns?.to}
          label={uiText("收件人")}
          onComposeTo={onComposeTo}
        />
      </div>
      {cc.length > 0 && (
        <div className="flex min-w-0 items-start gap-1.5 @max-lg/reader:contents">
          <span className="shrink-0 leading-6 text-muted-foreground">{uiText("抄送")}</span>
          <AddressList
            values={cc}
            pattern={patterns?.cc}
            label={uiText("抄送")}
            onComposeTo={onComposeTo}
          />
        </div>
      )}
      {bcc.length > 0 && (
        <div className="flex min-w-0 items-start gap-1.5 @max-lg/reader:contents">
          <span className="shrink-0 leading-6 text-muted-foreground">{uiText("密送")}</span>
          <AddressList
            values={bcc}
            pattern={patterns?.bcc}
            label={uiText("密送")}
            onComposeTo={onComposeTo}
          />
        </div>
      )}
      {showDeliveredTo && (
        <div className="flex min-w-0 items-start gap-1.5 @max-lg/reader:contents">
          <span className="shrink-0 leading-6 text-muted-foreground">{uiText("投递邮箱")}</span>
          <span className="break-all leading-6 text-foreground/80">{deliveredTo}</span>
        </div>
      )}
    </>
  )
})

const MessageMetaPanel = React.memo(function MessageMetaPanel({
  searchTerm,
  message,
  recipientQuery,
  onSearchSender,
  onComposeTo,
  attachmentTarget,
  availableLabels,
  onAddLabel,
  onRemoveLabel,
  labelPending,
}: AddressActions & {
  message: MailMessage
  searchTerm?: string
  recipientQuery: string
  attachmentTarget?: React.RefObject<HTMLDivElement | null>
  onSearchSender: (query: string) => void
  availableLabels?: MailLabel[]
  onAddLabel?: (message: MailMessage, label: MailLabel) => void
  onRemoveLabel?: (message: MailMessage, labelId: string) => void
  labelPending?: boolean
}) {
  useUiLanguage()

  const attachmentCount = React.useMemo(
    () =>
      attachmentTarget && message.attachments
        ? filterMailAttachments(
            { id: message.id, externalAccountId: message.externalAccountId },
            message.attachments,
            ""
          ).total
        : 0,
    [attachmentTarget, message.id, message.externalAccountId, message.attachments]
  )
  const size = mailSizeLabel(message.sizeBytes)
  const fromName = senderDisplayName(message)
  const fromAddressRaw = senderAddress(message)
  const fromInput = readerAddressInput([fromAddressRaw])
  const senderQuery = senderSearchQuery(message.from)
  const replyTo = distinctReplyTo(message.replyTo, fromAddressRaw)
  const fromAddress = fromAddressRaw || uiText("未知发件人地址")
  const showSentAt = Boolean(message.sentAt) && !sameMailTime(message.sentAt, message.receivedAt)
  const labels = message.labels || []
  const canManageLabels = Boolean(availableLabels && onAddLabel && onRemoveLabel)

  return (
    <div
      data-message-meta
      className="grid min-w-0 grid-cols-[auto_minmax(0,1fr)] items-start gap-y-2 text-sm"
    >
      <SenderAvatar name={fromName} address={fromAddressRaw} size={40} className="mr-3" />
      <div className="col-start-2 min-w-0">
        <div className="flex min-w-0 flex-wrap items-baseline justify-between gap-x-3 gap-y-0.5">
          <span
            className="min-w-0 flex-[1_1_6rem] truncate text-[15px] font-semibold text-foreground"
            title={senderTitle(message)}
          >
            {fromName}
          </span>
          <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
            {formatDateTime(message.receivedAt)}
          </span>
        </div>
        <div className="mt-0.5 flex min-w-0 items-center gap-1 text-xs text-muted-foreground">
          <ReaderAddress address={fromAddress} to={fromInput} onComposeTo={onComposeTo} truncate />
          {fromInput && <CopyAddress label={uiText("复制发件人地址")} value={fromInput} />}
          {senderQuery && (
            <Button
              type="button"
              variant="ghost"
              size="icon"
              title={uiText("搜索发件人地址")}
              aria-label={uiText("搜索发件人地址")}
              className="size-6 shrink-0 rounded-md hover:bg-brand-soft hover:text-brand-strong [&_svg]:size-3.5"
              onClick={() => onSearchSender(senderQuery)}
            >
              <Search />
            </Button>
          )}
        </div>
      </div>
      <div className="col-span-full grid min-w-0 grid-cols-[fit-content(32%)_minmax(0,1fr)] items-start gap-x-2 gap-y-1 text-xs leading-6 @sm/reader:col-start-2 @lg/reader:flex @lg/reader:flex-wrap @lg/reader:gap-x-4 @lg/reader:gap-y-1.5">
        {replyTo && (
          <div className="flex min-w-0 items-start gap-1.5 @max-lg/reader:contents">
            <span className="shrink-0 text-muted-foreground" title="Reply-To">
              {uiText("回复地址")}
            </span>
            <div className="flex min-w-0 items-center gap-1">
              <ReaderAddress address={replyTo} to={replyTo} onComposeTo={onComposeTo} />
              <CopyAddress label={uiText("复制回复地址")} value={replyTo} />
            </div>
          </div>
        )}
        <div className="contents">
          <MessageRecipients
            query={recipientQuery}
            onComposeTo={onComposeTo}
            to={message.to}
            cc={message.cc}
            bcc={message.bcc}
            deliveredTo={message.recipientAddress || message.mailboxAddress || ""}
          />
          {(message.bodyText || message.bodyHtml) && (
            <Dialog>
              <DialogTrigger asChild>
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  className="h-6 gap-1 px-1 text-xs text-muted-foreground [&_svg]:size-3.5"
                >
                  <Search />
                  {uiText("查找正文")}
                </Button>
              </DialogTrigger>
              <DialogContent
                aria-describedby={undefined}
                className="flex h-[80svh] max-w-3xl flex-col gap-3 overflow-hidden p-4 sm:p-6"
              >
                <DialogTitle className="truncate pr-6">
                  {uiText("查找原文 · {0}", [message.subject || uiText("(无主题)")])}
                </DialogTitle>
                <BodySearch
                  bodyText={message.bodyText}
                  bodyHtml={message.bodyHtml}
                  initialQuery={searchTerm}
                />
              </DialogContent>
            </Dialog>
          )}
          {attachmentTarget && attachmentCount > 0 && (
            <Button
              type="button"
              variant="link"
              size="sm"
              className="col-span-full h-6 justify-self-start gap-1 rounded-md bg-brand-soft px-2 text-xs text-brand-strong hover:bg-brand/15 hover:no-underline [&_svg]:size-3.5"
              aria-label={uiText("跳转到附件，共 {0} 个", [attachmentCount])}
              onClick={() => focusReaderSection(attachmentTarget.current)}
            >
              <Paperclip />
              {uiText("{0} 个附件", [attachmentCount])}
            </Button>
          )}
          {size && (
            <span className="col-span-full text-muted-foreground tabular-nums" title={size.exact}>
              {size.text}
            </span>
          )}
          {showSentAt && (
            <div className="flex min-w-0 items-baseline gap-1.5 @max-lg/reader:contents">
              <span className="shrink-0 text-muted-foreground">{uiText("发送时间")}</span>
              <span className="tabular-nums text-foreground/80">
                {formatDateTime(message.sentAt)}
              </span>
            </div>
          )}
          {(labels.length > 0 || canManageLabels) && (
            <div className="col-span-full flex min-w-0 max-w-full flex-wrap items-center gap-1.5">
              <span className="text-muted-foreground">{uiText("标签")}</span>
              {labels.map((label) => {
                return (
                  <Badge
                    key={label.id}
                    variant="outline"
                    className="label-badge group/badge max-w-full gap-1.5 rounded-md bg-muted/40 font-normal"
                  >
                    <span
                      className="size-2.5 shrink-0 rounded-[3px] ring-1 ring-foreground/10 ring-inset"
                      style={{ backgroundColor: labelDotColor(label) }}
                    />
                    <span className="min-w-0 [overflow-wrap:anywhere]">{label.name}</span>
                    {onRemoveLabel && (
                      <Button
                        type="button"
                        variant="ghost"
                        className="label-badge-delete -mr-1 flex size-4 shrink-0 items-center justify-center rounded-md p-0 text-muted-foreground hover:bg-destructive/10 hover:text-destructive dark:[--destructive:346_78%_76%] [&_svg]:size-3"
                        onClick={() => onRemoveLabel(message, label.id)}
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
                      className="inline-flex size-6 shrink-0 items-center justify-center rounded-lg border border-border/70 p-0 text-xs text-muted-foreground hover:border-brand/30 hover:bg-brand-soft hover:text-brand-strong [&_svg]:size-3.5"
                      aria-label={uiText("添加标签")}
                    >
                      <Plus className="h-3 w-3" />
                    </Button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="start" className="w-48">
                    <MessageLabelOptions
                      labels={labels}
                      availableLabels={availableLabels}
                      labelPending={labelPending}
                      onAddLabel={(label) => onAddLabel(message, label)}
                      onRemoveLabel={(labelId) => onRemoveLabel(message, labelId)}
                    />
                  </DropdownMenuContent>
                </DropdownMenu>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  )
})

// 放在 Radix 的 Portal 内部，关闭菜单时无需为每个可选标签构造元素。
function MessageLabelOptions({
  labels,
  availableLabels,
  labelPending,
  onAddLabel,
  onRemoveLabel,
}: {
  labels: MailLabel[]
  availableLabels: MailLabel[]
  labelPending?: boolean
  onAddLabel: (label: MailLabel) => void
  onRemoveLabel: (labelId: string) => void
}) {
  if (!availableLabels.length) {
    return <DropdownMenuItem disabled>{uiText("请先在侧栏新建标签")}</DropdownMenuItem>
  }
  const hasLabel = mailLabelMembership(labels)
  return availableLabels.map((label) => {
    const active = hasLabel(label)
    return (
      <DropdownMenuCheckboxItem
        key={label.id}
        checked={active}
        disabled={labelPending}
        onSelect={(event) => {
          event.preventDefault()
          if (active) onRemoveLabel(label.id)
          else onAddLabel(label)
        }}
      >
        <span
          className="mr-2 size-2.5 shrink-0 rounded-[2px] ring-1 ring-foreground/10 ring-inset"
          style={{ backgroundColor: labelDotColor(label) }}
        />
        <span className="min-w-0 [overflow-wrap:anywhere]">{label.name}</span>
      </DropdownMenuCheckboxItem>
    )
  })
}

function CopyAddress({ label, value }: { label: string; value: string | undefined }) {
  return (
    <Button
      variant="ghost"
      size="icon"
      type="button"
      className="size-6 shrink-0 rounded-md text-muted-foreground hover:bg-brand-soft hover:text-brand-strong [&_svg]:size-3.5"
      title={label}
      aria-label={label}
      onClick={async () => {
        if (!value) {
          toast({ title: uiText("地址格式不完整，请核对后手动复制") })
          return
        }
        const copied = await copyToClipboard(value)
        toast({ title: uiText(copied ? "邮箱地址已复制" : "复制失败，请手动选择地址") })
      }}
    >
      <Copy />
    </Button>
  )
}

function AddressList({
  values,
  pattern,
  label,
  onComposeTo,
}: AddressActions & { values: string[]; label: string; pattern?: RegExp }) {
  const [expanded, setExpanded] = React.useState(false)
  const listId = React.useId()
  if (!values.length) {
    return <span className="text-muted-foreground">{uiText("未填写收件人")}</span>
  }
  const foldable = values.length > 2
  // 折叠时优先展示命中的地址。完整顺序、复制和写信目标始终以原始名单为准。
  const folded = foldable && !expanded
  const first =
    folded && pattern
      ? Math.max(
          0,
          values.findIndex((value) => value.search(pattern) >= 0)
        )
      : 0
  const visible = folded ? [values[first]] : values
  return (
    <div className="flex min-w-0 items-start gap-1">
      <span id={listId} className="min-w-0 break-all text-foreground/80 leading-6">
        {visible.map((address, index) => (
          <React.Fragment key={first + index}>
            {index > 0 && ", "}
            <ReaderAddress
              address={address}
              matched={pattern && address.search(pattern) >= 0}
              to={readerAddressInput([address])}
              onComposeTo={onComposeTo}
            />
          </React.Fragment>
        ))}
      </span>
      {foldable && (
        <Button
          type="button"
          variant="link"
          size="sm"
          aria-controls={listId}
          aria-expanded={expanded}
          aria-label={uiText(expanded ? "收起{0}" : "展开全部{1}个{0}地址", [label, values.length])}
          className="h-6 shrink-0 px-1 font-medium text-brand-strong"
          onClick={() => setExpanded((value) => !value)}
        >
          {expanded ? uiText("收起") : uiText("等 {0} 人", [values.length])}
        </Button>
      )}
      <CopyAddress
        label={uiText(values.length > 1 ? "复制全部{0}地址" : "复制{0}地址", [label])}
        value={readerAddressInput(values)}
      />
    </div>
  )
}

// DialogContent 关闭即卸载。正文和搜索位置不写入导航记录，每次打开都从当前列表词开始。
function BodySearch({
  bodyText,
  bodyHtml,
  initialQuery,
}: Pick<MailMessage, "bodyText" | "bodyHtml"> & { initialQuery?: string }) {
  const [query, setQuery] = React.useState(initialQuery || "")
  const [index, setIndex] = React.useState(0)
  const [caseSensitive, setCaseSensitive] = React.useState(false)
  const [showHtmlText, setShowHtmlText] = React.useState(false)
  const input = React.useRef<HTMLInputElement>(null)
  const active = React.useRef<HTMLElement>(null)
  const hasPlain = React.useMemo(() => !!bodyText?.trim(), [bodyText])
  const fromHtml = !!bodyHtml && (!hasPlain || showHtmlText)
  const text = React.useMemo(
    () => (fromHtml && bodyHtml ? searchableMailHtml(bodyHtml) : bodyText || ""),
    [fromHtml, bodyHtml, bodyText]
  )
  const matches = React.useMemo(
    () => textPreviewMatches(text, query, caseSensitive),
    [text, query, caseSensitive]
  )
  const current = index < matches.length ? index : 0
  const offset = matches[current]
  React.useLayoutEffect(() => {
    active.current?.scrollIntoView({ block: "center", inline: "nearest" })
  }, [offset, text, query])
  function advance(step: number) {
    if (matches.length) setIndex((current + step + matches.length) % matches.length)
  }
  return (
    <>
      <div className="flex flex-wrap items-center gap-1">
        <Input
          ref={input}
          type="search"
          className="h-8 min-w-0 flex-1 basis-32"
          value={query}
          maxLength={MAX_SEARCH_QUERY_LENGTH}
          autoComplete="off"
          spellCheck={false}
          placeholder={uiText("在正文中查找")}
          aria-label={uiText("在正文中查找")}
          onChange={(event) => {
            setQuery(event.target.value)
            setIndex(0)
          }}
          onKeyDown={(event) => {
            if (
              event.key !== "Enter" ||
              event.nativeEvent.isComposing ||
              event.nativeEvent.keyCode === 229
            )
              return
            event.preventDefault()
            advance(event.shiftKey ? -1 : 1)
          }}
        />
        <Button
          type="button"
          size="sm"
          variant={caseSensitive ? "secondary" : "outline"}
          className="h-8 px-2"
          aria-pressed={caseSensitive}
          aria-label={uiText("区分大小写")}
          title={uiText("区分大小写")}
          onClick={() => {
            setCaseSensitive(!caseSensitive)
            setIndex(0)
            input.current?.focus()
          }}
        >
          Aa
        </Button>
        <span role="status" className="px-1 text-xs tabular-nums text-muted-foreground">
          {query &&
            (matches.length
              ? uiText("{0} / {1}", [current + 1, matches.length])
              : uiText("无匹配"))}
        </span>
        <Button
          type="button"
          size="icon"
          variant="ghost"
          className="size-8"
          disabled={matches.length < 2}
          aria-label={uiText("上一个匹配项")}
          title={uiText("上一个匹配项 (Shift + Enter)")}
          onClick={() => advance(-1)}
        >
          <ChevronUp />
        </Button>
        <Button
          type="button"
          size="icon"
          variant="ghost"
          className="size-8"
          disabled={matches.length < 2}
          aria-label={uiText("下一个匹配项")}
          title={uiText("下一个匹配项 (Enter)")}
          onClick={() => advance(1)}
        >
          <ChevronDown />
        </Button>
      </div>
      <pre
        tabIndex={0}
        className="min-h-0 flex-1 overflow-auto rounded-md border bg-muted/30 p-3 font-sans text-sm leading-relaxed whitespace-pre-wrap [overflow-wrap:anywhere]"
        dir="auto"
      >
        {!text ? (
          uiText("正文没有可查找的文字")
        ) : offset === undefined ? (
          text
        ) : (
          <>
            {text.slice(0, offset)}
            <mark ref={active} className="bg-amber-300 text-black">
              {text.slice(offset, offset + query.length)}
            </mark>
            {text.slice(offset + query.length)}
          </>
        )}
      </pre>
      <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
        <span>{uiText(fromHtml ? "HTML 正文提取文本" : "纯文本正文")}</span>
        {hasPlain && bodyHtml && (
          <Button
            type="button"
            variant="link"
            size="sm"
            className="h-7 px-1 text-xs"
            onClick={() => {
              setIndex(0)
              setShowHtmlText(!showHtmlText)
            }}
          >
            {uiText(fromHtml ? "查看纯文本" : "从 HTML 提取")}
          </Button>
        )}
        <Button
          type="button"
          variant="outline"
          size="sm"
          className="ml-auto"
          disabled={!text}
          onClick={async () => {
            const copied = await copyToClipboard(text)
            toast({ title: uiText(copied ? "正文文本已复制" : "复制失败，请手动选择文本") })
          }}
        >
          <Copy />
          {uiText("复制文本")}
        </Button>
      </div>
    </>
  )
}
