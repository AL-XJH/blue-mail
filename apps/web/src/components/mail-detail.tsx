import { authApi } from "@/lib/auth-api"
import * as React from "react"
import {
  ArrowLeft,
  ArrowUp,
  Archive,
  ArchiveRestore,
  ChevronDown,
  Copy,
  Ellipsis,
  FolderInput,
  Forward,
  History,
  Languages,
  Mail,
  MailCheck,
  MailX,
  Paperclip,
  PencilLine,
  Plus,
  Reply,
  ReplyAll,
  RotateCcw,
  Search,
  Text,
  ShieldCheck,
  Star,
  Trash2,
  TriangleAlert,
  X,
} from "lucide-react"

import { useMutation, useQuery } from "@tanstack/react-query"

import { ActionLabel } from "@/components/action-label"
import { searchableMailHtml } from "@/components/mail-frame-document"
import { Dialog, DialogContent, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { MAX_SEARCH_QUERY_LENGTH } from "@/lib/mail-pagination"
import { MailTextSearchActions } from "@/components/mail-text-search-actions"
import { textPreviewMatches } from "@/lib/mail-text-preview"
import { MailHtmlFrame } from "@/components/mail-html-frame"
import {
  DetailSkeleton,
  MailEmptyState,
  MailReader,
  MailReaderNavigation,
  MailReaderScrollArea,
  MailStateButton,
} from "@/components/mail-list-parts"
import { mailReaderActionClassName } from "@/lib/mail-reader-styles"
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
import { isMailOffline, useMailOffline } from "@/lib/use-online"
import {
  distinctReplyTo,
  filterMailAttachments,
  extractAddress,
  inlineImageSources,
  isArchiveFolder,
  labelDotColor,
  mailLabelMembership,
  normalizeTranslationLanguage,
  readerAddressInput,
  senderAddress,
  senderDisplayName,
  senderTitle,
  sameEmailAddress,
} from "@/lib/mail-format"
import { mailMessageKey } from "@/lib/mail-message-cache"
import type { ComposeToAddress } from "@/lib/mail-mailto"
import { readerThreadWindow, threadUnread } from "@/lib/mail-selection"
import { mailBodyFindTerms, senderSearchQuery } from "@/lib/mail-search"

import { stripHtml } from "@/lib/mail-html-text"
import { requireMailTranslation, translationSnapshot } from "@/lib/mail-translation"
import { shouldOfferTranslation } from "@/lib/translation-offer"
import { cn, formatDate, formatDateTime, isComposing } from "@/lib/utils"
import { useLocalDateContext } from "@/hooks/use-local-date-context"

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
      <div className="m-auto min-w-0 max-w-full">
        <MailEmptyState
          text={errorMessage(error)}
          tone="danger"
          icon={<TriangleAlert className="size-6" />}
          action={
            <MailStateButton
              icon={RotateCcw}
              aria-busy={retrying}
              disabled={retrying}
              onClick={onRetry}
            >
              {uiText(retrying ? "正在重试…" : "重试")}
            </MailStateButton>
          }
        />
      </div>
    </div>
  )
}

export function CompactMessageDetail({
  searchTerm,
  searchQuery = "",

  selected,
  threadMessages,
  threadFailure,
  loading,
  failure,
  labels,
  labelPending,
  previousMessage,
  nextMessage,
  nextUnread,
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
  threadFailure?: React.ReactNode
  loading: boolean
  failure?: React.ReactNode
  labels: MailLabel[]
  labelPending: boolean
  previousMessage?: MailMessage
  nextMessage?: MailMessage
  nextUnread?: MailMessage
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
  const [threadState, setThreadState] = useThreadMessagesState(selected, threadMessages)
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
  const archived = selected && isArchiveFolder(selected.folder)
  const ArchiveIcon = archived ? ArchiveRestore : Archive
  const ReadIcon = selected?.isRead ? Mail : MailCheck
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
          <MailReaderNavigation
            layout="mobile"
            previousMessage={previousMessage}
            nextMessage={nextMessage}
            nextUnread={nextUnread}
            onSelect={onSelect}
          />
          {selected && (hasHeaderActions || (selected.folder !== "Drafts" && onStar)) && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="ghost" size="icon" aria-label={uiText("更多操作")}>
                  <Ellipsis aria-hidden="true" />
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
                        <ArchiveIcon />
                        {archived ? uiText("取消归档") : uiText("归档")}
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
                        <ReadIcon />
                        {selected.isRead ? uiText("标为未读") : uiText("标为已读")}
                      </DropdownMenuItem>
                    )}
                    {onStar && (
                      <DropdownMenuItem onSelect={() => onStar(selected)}>
                        <Star className={cn("h-4 w-4", selected.isStarred && "mail-star-active")} />
                        {selected.isStarred ? uiText("取消星标") : uiText("添加星标")}
                      </DropdownMenuItem>
                    )}
                  </>
                )}
                {canOrganize && (
                  <DropdownMenuItem onSelect={() => onDelete(selected)} variant="destructive">
                    <Trash2 className="h-4 w-4" />
                    {uiText("删除")}
                  </DropdownMenuItem>
                )}
              </DropdownMenuContent>
            </DropdownMenu>
          )}
        </div>
        <div className="hidden min-h-10 flex-wrap items-center gap-1.5 sm:flex @4xl/reader:gap-2">
          <div className="contents [&>button]:min-w-0 [&>button]:max-w-full @max-4xl/reader:[&>button]:px-2 @max-xl/reader:[&>button]:gap-1 @max-xl/reader:[&>button]:px-1.5">
            <Button
              data-reader-back
              variant="outline"
              size="sm"
              className={mailReaderActionClassName}
              onClick={onBack}
            >
              <ActionLabel icon={ArrowLeft}>{uiText("返回")}</ActionLabel>
            </Button>
            {hasHeaderActions && (
              <span
                aria-hidden="true"
                className="mx-0.5 hidden h-5 w-px shrink-0 bg-border @5xl/reader:inline"
              />
            )}
            {selected?.folder === "Drafts" ? (
              canEditDrafts && (
                <Button
                  variant="outline"
                  size="sm"
                  className={mailReaderActionClassName}
                  onClick={() => onSelect(selected.id, selected)}
                >
                  <ActionLabel icon={PencilLine}>{uiText("编辑草稿")}</ActionLabel>
                </Button>
              )
            ) : (
              <>
                {selected && canSend && (
                  <Button variant="default" size="sm" onClick={() => onReply(selected)}>
                    <ActionLabel icon={Reply}>{uiText("回复")}</ActionLabel>
                  </Button>
                )}
                {selected && canSend && (
                  <Button
                    variant="outline"
                    size="sm"
                    className={mailReaderActionClassName}
                    onClick={() => onReplyAll(selected)}
                  >
                    <ActionLabel icon={ReplyAll}>{uiText("全部回复")}</ActionLabel>
                  </Button>
                )}
                {selected && canSend && (
                  <Button
                    variant="outline"
                    size="sm"
                    className={mailReaderActionClassName}
                    onClick={() => onForward(selected)}
                  >
                    <ActionLabel icon={Forward}>{uiText("转发")}</ActionLabel>
                  </Button>
                )}
                {onSendTimeline && selected?.sendQueueId && (
                  <Button
                    variant="outline"
                    size="sm"
                    className={mailReaderActionClassName}
                    onClick={() => onSendTimeline(selected)}
                  >
                    <ActionLabel icon={History}>{uiText("投递时间线")}</ActionLabel>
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
                  <Button
                    variant="outline"
                    size="sm"
                    className={mailReaderActionClassName}
                    onClick={() => onArchive(selected)}
                  >
                    <ActionLabel icon={ArchiveIcon}>
                      {archived ? uiText("取消归档") : uiText("归档")}
                    </ActionLabel>
                  </Button>
                )}
                {selected && canOrganize && (
                  <DropdownMenu>
                    <DropdownMenuTrigger asChild>
                      <Button
                        variant="outline"
                        size="icon"
                        className="group/menu size-8"
                        aria-label={uiText("更多操作")}
                      >
                        <Ellipsis
                          aria-hidden="true"
                          className="text-icon-muted transition-colors group-hover/menu:text-icon-hover group-focus-visible/menu:text-icon-hover group-data-[state=open]/menu:text-icon-selected"
                        />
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
                  <Button
                    variant="outline"
                    size="sm"
                    className={mailReaderActionClassName}
                    onClick={() => onToggleRead(selected)}
                  >
                    <ActionLabel icon={ReadIcon}>
                      {selected.isRead ? uiText("标为未读") : uiText("标为已读")}
                    </ActionLabel>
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
              <Button variant="destructive" size="sm" onClick={() => onDelete(selected)}>
                <ActionLabel icon={Trash2}>{uiText("删除")}</ActionLabel>
              </Button>
            )}
          </div>
          <MailReaderNavigation
            layout="tablet"
            previousMessage={previousMessage}
            nextMessage={nextMessage}
            nextUnread={nextUnread}
            onSelect={onSelect}
          />
        </div>
      </div>
      {loading && <DetailSkeleton compact />}
      {failure}
      {!loading && !selected && !failure && (
        <div className="grid flex-1 place-items-center">
          <MailEmptyState text={uiText("无法打开邮件")} icon={<MailX className="size-6" />} />
        </div>
      )}
      {selected && (
        <MailReaderScrollArea messageKey={mailMessageKey(selected.id, selected.externalAccountId)}>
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
                    aria-pressed={selected.isStarred}
                    className="mail-star-hover size-8"
                    onClick={() => onStar(selected)}
                  >
                    <Star
                      aria-hidden="true"
                      className={selected.isStarred ? "mail-star-active" : undefined}
                    />
                  </Button>
                )}
              </div>
              <MessageMetaPanel
                searchTerm={
                  searchTerm ?? mailBodyFindTerms(searchQuery, attachmentsStoredLocally)[0]
                }
                message={selected}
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
              {threadFailure}
              {threadMessages.length > 1 && (
                <ThreadMessages
                  key={JSON.stringify([
                    selected.mailboxId,
                    selected.externalAccountId,
                    selected.threadId || selected.id,
                  ])}
                  selectedId={selected.id}
                  threadMessages={threadMessages}
                  state={threadState}
                  onStateChange={setThreadState}
                  onSelect={onSelect}
                  language={language}
                />
              )}
              <MessageContent
                onComposeTo={onComposeTo}
                searchQuery={searchQuery}

                selected={selected}
                attachmentTarget={attachmentTarget}
                language={language}
                canDownloadAttachments={canDownloadAttachments}
                attachmentsStoredLocally={attachmentsStoredLocally}
              />
            </div>
          </div>
        </MailReaderScrollArea>
      )}
    </div>
  )
}

type ThreadMessagesState = { expanded: boolean; limit: number }

// 正文首载会暂时卸载会话面板。把视图状态留在阅读器中，仅在切换会话时重置。
function useThreadMessagesState(message: MailMessage | undefined, threadMessages: MailMessage[]) {
  const key = message
    ? JSON.stringify([message.mailboxId, message.externalAccountId, message.threadId || message.id])
    : undefined
  const [saved, setSaved] = React.useState<{ key?: string; view?: ThreadMessagesState }>({ key })
  let current = saved
  if (key !== undefined && (saved.key !== key || (!saved.view && threadMessages.length > 1))) {
    current = {
      key,
      view:
        threadMessages.length > 1 ? { expanded: threadMessages.length <= 4, limit: 4 } : undefined,
    }
    setSaved(current)
  }
  const update = React.useCallback((view: ThreadMessagesState) => setSaved({ key, view }), [key])
  return [current.view, update] as const
}

// 星标、已读和侧栏刷新不会改变会话成员。只复用列表元素，不缓存页面操作，
// 以免切换权限后点击会话草稿仍调用上一次渲染的处理函数。
function ThreadMessages({
  selectedId,
  threadMessages,
  state,
  onStateChange,
  onSelect,
  language,
}: {
  selectedId: string
  threadMessages: MailMessage[]
  state?: ThreadMessagesState
  onStateChange: (state: ThreadMessagesState) => void
  onSelect: (id: string | null, message?: MailMessage) => void
  language: Language
}) {
  const dateContext = useLocalDateContext()
  const select = React.useRef(onSelect)
  React.useLayoutEffect(() => {
    select.current = onSelect
  }, [onSelect])
  const expanded = state?.expanded ?? threadMessages.length <= 4
  const limit = state?.limit ?? 4
  const unread = React.useMemo(
    () => threadUnread(threadMessages, selectedId),
    [threadMessages, selectedId]
  )
  const listId = React.useId()
  const list = React.useRef<HTMLDivElement>(null)
  const pendingFocus = React.useRef<{
    ids: Set<string>
    trigger: HTMLButtonElement
    selectedId: string
  } | null>(null)
  React.useLayoutEffect(() => {
    const pending = pendingFocus.current
    pendingFocus.current = null
    if (!pending || !expanded || pending.selectedId !== selectedId) return
    if (
      document.activeElement !== pending.trigger &&
      (pending.trigger.isConnected || document.activeElement !== document.body)
    )
      return
    const target = Array.from(
      list.current?.querySelectorAll<HTMLButtonElement>("[data-thread-message-id]") ?? []
    ).find((button) => !pending.ids.has(button.dataset.threadMessageId!))
    target?.focus({ preventScroll: true })
    target?.scrollIntoView({ block: "nearest", inline: "nearest" })
  }, [expanded, limit, selectedId, threadMessages])
  return React.useMemo(() => {
    const { rows, remaining } = readerThreadWindow(threadMessages, selectedId, limit)
    if (!rows.length) return null
    const { count, next } = unread
    return (
      <div className="mb-5 min-w-0 rounded-xl border border-border/80 bg-muted/30 p-1">
        <div className="flex flex-wrap items-center justify-between gap-1.5 @4xl/reader:gap-2">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="group/expand min-w-0 max-w-full flex-auto justify-start px-2 text-muted-foreground"
            aria-controls={listId}
            aria-expanded={expanded}
            onClick={() => {
              onStateChange({ expanded: !expanded, limit: 4 })
            }}
          >
            <ChevronDown
              aria-hidden="true"
              className={cn(
                "text-icon-muted transition-[color,rotate] group-hover/expand:text-icon-hover group-focus-visible/expand:text-icon-hover group-aria-expanded/expand:text-icon-selected",
                !expanded && "-rotate-90"
              )}
            />
            <span className="truncate">{uiText("同会话邮件 ({0})", [threadMessages.length])}</span>
          </Button>
          {next && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
              title={uiText("本会话下一封未读 · {0}", [next.subject || uiText("(无主题)")])}
              onClick={() => select.current(next.id, next)}
            >
              <ActionLabel icon={Mail}>{uiText("下一封未读（{0}）", [count])}</ActionLabel>
            </Button>
          )}
        </div>
        <div
          ref={list}
          id={listId}
          hidden={!expanded}
          className="max-h-64 space-y-0.5 overflow-y-auto"
        >
          {expanded &&
            rows.map((item) => (
              <ThreadMessageRow
                key={item.id}
                item={item}
                language={language}
                dateContext={dateContext}
                select={select}
              />
            ))}
          {expanded && remaining > 0 && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
              onClick={(event) => {
                pendingFocus.current =
                  event.detail === 0
                    ? {
                        ids: new Set(rows.map((item) => item.id)),
                        trigger: event.currentTarget,
                        selectedId,
                      }
                    : null
                onStateChange({ expanded, limit: limit + 10 })
              }}
            >
              <ActionLabel icon={ChevronDown}>
                {uiText("显示更多（剩余 {0} 项）", [remaining])}
              </ActionLabel>
            </Button>
          )}
        </div>
      </div>
    )
  }, [
    selectedId,
    threadMessages,
    language,
    dateContext,
    expanded,
    limit,
    listId,
    unread,
    onStateChange,
  ])
}

const ThreadMessageRow = React.memo(function ThreadMessageRow({
  item,
  language,
  select,
}: {
  item: MailMessage
  language: Language
  dateContext: string
  select: React.RefObject<(id: string | null, message?: MailMessage) => void>
}) {
  return (
    <Button
      type="button"
      variant="ghost"
      data-thread-message-id={item.id}
      onClick={() => select.current(item.id, item)}
      className="flex h-auto min-h-10 w-full min-w-0 justify-between gap-3 px-2 py-1 text-left font-normal"
    >
      <span className="min-w-0">
        <span className="block truncate text-xs font-medium" title={senderTitle(item)}>
          {item.folder === "Drafts" && (
            <span className="mr-1 text-brand-strong">{uiText("草稿")}</span>
          )}
          {item.isRead === false && item.folder !== "Drafts" && (
            <span className="mr-1 font-semibold text-brand-strong">{uiText("未读")}</span>
          )}
          <bdi>{senderDisplayName(item)}</bdi>
        </span>
        <span className="block truncate text-xs text-muted-foreground">
          {item.subject || uiText("(无主题)")}
        </span>
      </span>
      <span
        title={formatDateTime(item.receivedAt, language)}
        className="shrink-0 text-xs tabular-nums text-muted-foreground"
      >
        {formatDate(item.receivedAt, language)}
      </span>
    </Button>
  )
})

export function DetailedMessageContent({
  searchQuery = "",
  message,
  threadMessages,
  threadFailure,
  onSelect,
  language,
  canDownloadAttachments,
  attachmentsStoredLocally,
  placeholder,
  children,
  ...labels
}: Omit<React.ComponentProps<typeof MessageMetaPanel>, "message" | "attachmentTarget"> & {
  message?: MailMessage
  searchQuery?: string
  threadMessages: MailMessage[]
  threadFailure?: React.ReactNode
  onSelect: (id: string | null, message?: MailMessage) => void

  language: Language
  canDownloadAttachments: boolean
  attachmentsStoredLocally: boolean
  placeholder: React.ReactNode
  children: React.ReactNode
}) {
  const attachmentTarget = React.useRef<HTMLDivElement>(null)
  const [threadState, setThreadState] = useThreadMessagesState(message, threadMessages)
  if (!message) return placeholder
  const messageKey = mailMessageKey(message.id, message.externalAccountId)
  return (
    <MailReader
      messageKey={messageKey}
      header={
        <>
          {children}
          <MessageMetaPanel
            message={message}
            attachmentTarget={canDownloadAttachments ? attachmentTarget : undefined}
            searchTerm={mailBodyFindTerms(searchQuery, attachmentsStoredLocally)[0]}
            {...labels}
          />
        </>
      }
    >
      <div className="p-4 @lg/reader:px-6">
        {threadFailure}
        {threadMessages.length > 1 && (
          <ThreadMessages
            key={JSON.stringify([
              message.mailboxId,
              message.externalAccountId,
              message.threadId || message.id,
            ])}
            selectedId={message.id}
            threadMessages={threadMessages}
            state={threadState}
            onStateChange={setThreadState}
            onSelect={onSelect}
            language={language}
          />
        )}
        <MessageContent
          key={messageKey}
          onComposeTo={labels.onComposeTo}
          searchQuery={searchQuery}

          selected={message}
          attachmentTarget={attachmentTarget}
          language={language}
          canDownloadAttachments={canDownloadAttachments}
          attachmentsStoredLocally={attachmentsStoredLocally}
        />
      </div>
    </MailReader>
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
          onComposeTo={onComposeTo}
          findTerms={findTerms}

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
                className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
                onClick={() => focusReaderSection(bodyTarget.current)}
              >
                <ActionLabel icon={ArrowUp}>{uiText("返回正文")}</ActionLabel>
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
      onComposeTo={props.onComposeTo}
      findTerms={props.findTerms}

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
  onComposeTo,
  findTerms,

  id,
  externalAccountId,
  bodyHtml,
  bodyText,
  snippet,
  attachments,
  language,
}: Pick<
  MailMessage,
  "id" | "externalAccountId" | "bodyHtml" | "bodyText" | "snippet" | "attachments"
> &
  AddressActions & {
    findTerms: readonly string[]
    language: Language
  }) {
  useUiLanguage()

  const [translatedText, setTranslatedText] = React.useState("")
  const [translatedHtml, setTranslatedHtml] = React.useState("")
  const [translatedProvider, setTranslatedProvider] = React.useState<"ai" | "builtin" | "">("")
  const [showTranslated, setShowTranslated] = React.useState(false)
  const viewRevision = React.useRef(0)
  // 本视图按账号、邮件、语言和正文版本隔离。切换译文会重建框架，原文的放行选择留在这里。
  const [originalImagesAllowed, setOriginalImagesAllowed] = React.useState(false)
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
    queryFn: authApi.publicSettings,
    staleTime: 5 * 60_000,
  })
  const autoTranslateEnabled = publicSettings.data?.mailTranslateAuto === true
  const offline = useMailOffline()
  const cidImages = React.useMemo(
    () => inlineImageSources({ id, externalAccountId, attachments }),
    [id, externalAccountId, attachments]
  )
  const { mutate: requestTranslation, isPending: translationPending } = useMutation({
    // 阅读器卸载不会取消暂停的 mutation。离线直接反馈，避免重连后补交旧邮件的翻译。
    networkMode: "always",
    retry: false,
    mutationFn: async () => {
      if (isMailOffline()) throw new Error("网络已断开，翻译请求未提交，请联网后重试。")
      const result = externalAccountId
        ? await api.translateExternalMessage(externalAccountId, id, targetLanguage)
        : await api.translateMessage(id, targetLanguage)
      return requireMailTranslation(result, targetLanguage)
    },
  })
  const findingOriginal = React.useRef(false)
  const translate = React.useCallback(
    (mode: "auto" | "manual") => {
      const viewAtRequest = viewRevision.current
      // 仅当前仍挂载的观察者消费结果，离开邮件后不弹旧请求的错误。
      requestTranslation(undefined, {
        onSuccess: (result) => {
          setTranslatedText(result.translatedText)
          setTranslatedHtml(result.translatedHtml || "")
          setTranslatedProvider(result.provider || "builtin")
          setTruncated(result.truncated)
          // 重新翻译期间切换过原文或译文时，只更新译文，保留最后一次选择。
          if (viewRevision.current !== viewAtRequest) return
          // 自动翻译返回时保留正在查找的原文，避免重建正文框架并丢失当前命中。
          if (mode === "manual" || !findingOriginal.current) setShowTranslated(true)
        },
        onError: (error) =>
          toast({
            title: "翻译失败",
            description: errorMessage(error),
          }),
      })
    },
    [requestTranslation]
  )

  // 管理员打开「外文邮件自动翻译」后，进入一封外文邮件就自动翻一次；同一封
  // 邮件同一界面语言只自动尝试一次，失败后不自动重试（还可用按钮手动重试）。
  const autoTranslateAttemptRef = React.useRef("")
  React.useEffect(() => {
    if (offline || !autoTranslateEnabled || !shouldShow || !targetLanguage) return
    if (translatedText || translationPending) return
    const attemptKey = `${id}:${language}`
    if (autoTranslateAttemptRef.current === attemptKey) return
    autoTranslateAttemptRef.current = attemptKey
    translate("auto")
  }, [
    offline,
    autoTranslateEnabled,
    shouldShow,
    targetLanguage,
    translatedText,
    translationPending,
    id,
    language,
    translate,
  ])

  const translated = Boolean(translatedText && showTranslated)
  const translationStatus = (shouldShow || translatedText) && (
    <div role="status" className="min-w-0 max-w-full text-muted-foreground wrap-anywhere">
      {translatedText
        ? uiText("已翻译，当前使用{0}", [
            translatedProvider === "ai" ? uiText("AI翻译") : uiText("谷歌翻译"),
          ])
        : uiText("可翻译为中文")}
      {truncated && <span className="ml-1">{uiText("（内容较长，仅翻译前半部分）")}</span>}
    </div>
  )
  const translationActions = (shouldShow || translatedText) && (
    <>
      {translatedText && (
        <Button
          type="button"
          variant="outline"
          size="sm"
          className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
          onClick={() => {
            viewRevision.current += 1
            setShowTranslated((value) => !value)
          }}
        >
          <ActionLabel icon={Text}>
            {showTranslated ? uiText("显示原文") : uiText("显示译文")}
          </ActionLabel>
        </Button>
      )}
      <Button
        type="button"
        variant="outline"
        size="sm"
        className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
        disabled={translationPending}
        onClick={() => translate("manual")}
      >
        <ActionLabel
          icon={Languages}
          pendingText={translationPending ? uiText("翻译中...") : undefined}
        >
          {translatedText ? uiText("重新翻译") : uiText("翻译")}
        </ActionLabel>
      </Button>
    </>
  )

  return (
    <MailHtmlFrame
      key={translated ? `${id}:translated` : id}
      remoteImageConsent={
        translated
          ? undefined
          : { allowed: originalImagesAllowed, allow: () => setOriginalImagesAllowed(true) }
      }
      onComposeTo={onComposeTo}
      onFindOpenChange={(open) => {
        findingOriginal.current = open
      }}
      findQuery={translated ? "" : (findTerms[0] ?? "")}
      findTerms={translated ? undefined : findTerms}
      bodyHtml={translated ? translatedHtml : bodyHtml}
      bodyText={translated ? translatedText : bodyText}
      cidImages={cidImages}
      toolbarStatus={translationStatus}
      toolbarActions={translationActions}
    />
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

// 单个地址直接复制；无完整地址时保留可选中的原文。
function ReaderAddress({
  address,
  to,
  truncate,
}: {
  address: string
  to?: string
  truncate?: boolean
}) {
  const className = truncate ? "min-w-0 truncate" : "max-w-full break-all whitespace-normal"
  if (!to) {
    return (
      <bdi dir="ltr" className={className} title={address}>
        {address}
      </bdi>
    )
  }
  const label = uiText("复制邮箱地址 {0}", [address])
  return (
    <Button
      type="button"
      variant="link"
      dir="ltr"
      className={cn("inline h-auto p-0 text-left align-baseline text-xs font-normal", className)}
      title={label}
      aria-label={label}
      onClick={async () => {
        const copied = await copyToClipboard(extractAddress(address))
        toast({
          title: uiText(copied ? "邮箱地址已复制" : "复制失败，请手动选择地址"),
          variant: copied ? undefined : "destructive",
        })
      }}
    >
      {address}
    </Button>
  )
}

// 只在同一封邮件内复用收件人的展开状态，切换到已缓存的邮件也要重新折叠。
const MessageRecipients = React.memo(function MessageRecipients({
  to: rawTo,
  cc: rawCc,
  bcc: rawBcc,
  deliveredTo: rawDeliveredTo,
}: Pick<MailMessage, "to" | "cc" | "bcc"> & { deliveredTo: string }) {
  useUiLanguage()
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
      <div className="flex min-w-0 items-start gap-1.5">
        <span className="shrink-0 py-1 leading-6 text-muted-foreground">{uiText("收件人")}</span>
        <AddressList values={to} label={uiText("收件人")} />
      </div>
      {cc.length > 0 && (
        <div className="flex min-w-0 items-start gap-1.5">
          <span className="shrink-0 py-1 leading-6 text-muted-foreground">{uiText("抄送")}</span>
          <AddressList values={cc} label={uiText("抄送")} />
        </div>
      )}
      {bcc.length > 0 && (
        <div className="flex min-w-0 items-start gap-1.5">
          <span className="shrink-0 py-1 leading-6 text-muted-foreground">{uiText("密送")}</span>
          <AddressList values={bcc} label={uiText("密送")} />
        </div>
      )}
      {showDeliveredTo && (
        <div className="flex min-w-0 items-start gap-1.5">
          <span className="shrink-0 py-1 leading-6 text-muted-foreground">
            {uiText("投递邮箱")}
          </span>
          <span className="min-w-0 py-1 leading-6 text-foreground/80">
            <ReaderAddress address={deliveredTo} to={readerAddressInput([deliveredTo])} />
          </span>
        </div>
      )}
    </>
  )
})

const MessageMetaPanel = React.memo(function MessageMetaPanel({
  searchTerm,
  message,
  onSearchSender,
  attachmentTarget,
  availableLabels,
  onAddLabel,
  onRemoveLabel,
  labelPending,
}: AddressActions & {
  message: MailMessage
  searchTerm?: string
  attachmentTarget?: React.RefObject<HTMLDivElement | null>
  onSearchSender: (query: string) => void
  availableLabels?: MailLabel[]
  onAddLabel?: (message: MailMessage, label: MailLabel) => void
  onRemoveLabel?: (message: MailMessage, labelId: string) => void
  labelPending?: boolean
}) {
  useUiLanguage()
  useLocalDateContext()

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
          <ReaderAddress address={fromAddress} to={fromInput} truncate />
          {senderQuery && (
            <Button
              type="button"
              variant="ghost"
              size="icon"
              title={uiText("搜索发件人地址")}
              aria-label={uiText("搜索发件人地址")}
              className="size-8"
              onClick={() => onSearchSender(senderQuery)}
            >
              <Search />
            </Button>
          )}
        </div>
      </div>
      <div className="col-span-full min-w-0 space-y-1.5 @sm/reader:col-start-2">
        {replyTo && (
          <div className="flex min-w-0 items-center gap-1.5 text-xs">
            <span className="shrink-0 text-muted-foreground" title="Reply-To">
              {uiText("回复地址")}
            </span>
            <ReaderAddress address={extractAddress(replyTo)} to={replyTo} />
          </div>
        )}
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs leading-5">
          <MessageRecipients
            key={mailMessageKey(message.id, message.externalAccountId)}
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
                  className={cn("min-w-0 max-w-full px-2", mailReaderActionClassName)}
                >
                  <ActionLabel icon={Search}>{uiText("查找原文")}</ActionLabel>
                </Button>
              </DialogTrigger>
              <DialogContent
                aria-describedby={undefined}
                onEscapeKeyDown={(event) => {
                  if (isComposing(event)) event.preventDefault()
                }}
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
              variant="ghost"
              size="sm"
              className={cn("min-w-0 max-w-full px-2", mailReaderActionClassName)}
              aria-label={uiText("跳转到附件，共 {0} 个", [attachmentCount])}
              onClick={() => focusReaderSection(attachmentTarget.current)}
            >
              <ActionLabel icon={Paperclip}>{uiText("{0} 个附件", [attachmentCount])}</ActionLabel>
            </Button>
          )}
          {showSentAt && (
            <div className="flex min-w-0 items-baseline gap-1.5">
              <span className="shrink-0 text-muted-foreground">{uiText("发送时间")}</span>
              <span className="tabular-nums text-foreground/80">
                {formatDateTime(message.sentAt)}
              </span>
            </div>
          )}
          {(labels.length > 0 || canManageLabels) && (
            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1.5">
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
                        variant="destructive"
                        size="icon"
                        className="label-badge-delete -mr-1 size-8"
                        onClick={() => onRemoveLabel(message, label.id)}
                        disabled={labelPending}
                        aria-label={uiText("移除标签 {0}", [label.name])}
                      >
                        <X aria-hidden="true" />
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
                      size="icon"
                      className="size-8"
                      aria-label={uiText("添加标签")}
                    >
                      <Plus aria-hidden="true" />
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
  const hasLabel = mailLabelMembership(labels, false)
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

function AddressList({ values, label }: { values: string[]; label: string }) {
  const [expanded, setExpanded] = React.useState(false)
  const listId = React.useId()
  if (!values.length) {
    return <span className="text-muted-foreground">{uiText("未填写收件人")}</span>
  }
  const foldable = values.length > 2
  const visible = foldable && !expanded ? values.slice(0, 1) : values
  return (
    <div className="flex min-w-0 max-w-full flex-wrap items-start gap-1">
      <span id={listId} className="min-w-0 max-w-full break-all py-1 text-foreground/80 leading-6">
        {visible.map((address, index) => (
          <React.Fragment key={index}>
            {index > 0 && ", "}
            <ReaderAddress address={address} to={readerAddressInput([address])} />
          </React.Fragment>
        ))}
      </span>
      {foldable && (
        <Button
          type="button"
          variant="ghost"
          size="sm"
          aria-controls={listId}
          aria-expanded={expanded}
          aria-label={uiText(expanded ? "收起{0}" : "展开全部{1}个{0}地址", [label, values.length])}
          className="group/expand min-w-0 max-w-full px-2"
          onClick={() => setExpanded((value) => !value)}
        >
          <ChevronDown
            aria-hidden="true"
            className={cn(
              "text-icon-muted transition-[color,rotate] group-hover/expand:text-icon-hover group-focus-visible/expand:text-icon-hover group-aria-expanded/expand:text-icon-selected",
              expanded && "rotate-180"
            )}
          />
          <span className="truncate">
            {expanded ? uiText("收起") : uiText("等 {0} 人", [values.length])}
          </span>
        </Button>
      )}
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
  function scrollToMatch() {
    active.current?.scrollIntoView({ block: "center", inline: "nearest" })
  }
  React.useLayoutEffect(scrollToMatch, [offset, text, query])
  function advance(step: number) {
    if (matches.length === 1) return scrollToMatch()
    if (matches.length) setIndex((current + step + matches.length) % matches.length)
  }
  return (
    <>
      <div className="@container/find flex flex-wrap items-center gap-2">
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
        <MailTextSearchActions
          caseSensitive={caseSensitive}
          hasQuery={!!query}
          index={current}
          count={matches.length}
          onAdvance={advance}
          onToggleCase={() => {
            setCaseSensitive(!caseSensitive)
            setIndex(0)
            input.current?.focus()
          }}
        />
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
        <span className="min-w-0 max-w-full wrap-anywhere">
          {uiText(fromHtml ? "HTML 正文提取文本" : "纯文本正文")}
        </span>
        {hasPlain && bodyHtml && (
          <Button
            type="button"
            variant="outline"
            size="sm"
            className={cn("min-w-0 max-w-full", mailReaderActionClassName)}
            onClick={() => {
              setIndex(0)
              setShowHtmlText(!showHtmlText)
            }}
          >
            <ActionLabel icon={Text}>
              {uiText(fromHtml ? "查看纯文本" : "从 HTML 提取")}
            </ActionLabel>
          </Button>
        )}
        <Button
          type="button"
          variant="outline"
          size="sm"
          className={cn("ml-auto min-w-0 max-w-full", mailReaderActionClassName)}
          disabled={!text}
          onClick={async () => {
            const copied = await copyToClipboard(text)
            toast({ title: uiText(copied ? "正文文本已复制" : "复制失败，请手动选择文本") })
          }}
        >
          <ActionLabel icon={Copy}>{uiText("复制文本")}</ActionLabel>
        </Button>
      </div>
    </>
  )
}
