import * as React from "react"
import { Node, type EditorOptions } from "@tiptap/core"
import { Fragment, Slice, type ResolvedPos } from "@tiptap/pm/model"
import { closeHistory, redoDepth, undoDepth } from "@tiptap/pm/history"
import { type Editor, EditorContent, useEditor, useEditorState } from "@tiptap/react"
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
  Calendar,
  ChevronDown,
  CircleAlert,
  Eye,
  FileText,
  Image,
  Link,
  Paperclip,
  Pencil,
  Plus,
  Redo2,
  Replace,
  Signature,
  Smile,
  Type,
  Undo2,
  X,
} from "lucide-react"
import { type Language, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import type { Mailbox } from "@/lib/api"
import { MAX_ATTACHMENT_COUNT, MAX_TOTAL_ATTACHMENT_BYTES } from "@/lib/mail-size"
import { cn, formatBytes } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Badge } from "@/components/ui/badge"
import { Dialog, DialogContent, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Skeleton } from "@/components/ui/skeleton"
import { Separator } from "@/components/ui/separator"
import {
  type ComposerValue,
  plainTextToHtmlFragment,
  sanitizeComposerHtml,
} from "@/components/mail-content"
import { stripHtml } from "@/lib/mail-html-text"
import {
  composerEmojiOptions,
  composerMenuItemClass,
  composerValueFromEditor,
  editorTextSelection,
  normalizeInsertUrl,
  selectedImageAttributes,
} from "@/lib/composer-helpers"
import { draftFilenameError, filenameStemEnd } from "@/lib/draft-file-name"
import { applyComposeLink } from "@/lib/compose-link"
import { editableQuoteClass } from "@/lib/compose-draft-body"
import {
  type InsertDialogState,
  type InsertDialogValue,
  activeToolClass,
  ComposerDialogHeading,
  ComposerSkeleton,
  composerToolbarClass,
  FormatToolbarSkeleton,
  InsertContentDialog,
  TemplateDialog,
  ToolbarButton,
  ToolbarTextButton,
} from "@/components/mail-composer-parts"

const MailHtmlFrame = React.lazy(() =>
  import("@/components/mail-html-frame").then(({ MailHtmlFrame }) => ({ default: MailHtmlFrame }))
)
const FormatToolbar = React.lazy(() => import("@/components/mail-composer-format"))
const ScheduleDialog = React.lazy(() => import("@/components/mail-composer-schedule"))

function plainTextSlice(text: string, context: ResolvedPos, marks = context.marks()) {
  const { schema } = context.parent.type
  const paragraphs = text
    .split(/\r\n?|\n/)
    .map((line) => schema.nodes.paragraph.create(null, line ? schema.text(line, marks) : null))
  return Slice.maxOpen(Fragment.fromArray(paragraphs))
}

const scheduleFields = [
  ["time", "时间"],
  ["duration", "持续"],
  ["reminder", "提醒"],
  ["repeat", "重复"],
  ["location", "位置"],
  ["description", "描述"],
] as const

function scheduleRows(attrs: Record<string, string>) {
  return scheduleFields
    .filter(([key]) => attrs[key])
    .map(([key, label]) => [uiText(label), attrs[key]])
}

// 保存草稿后自定义 data 属性可能被过滤。只从卡片的可见文字还原，不能用
// 同名 HTML 属性覆盖正文。结构不完整时交给普通富文本解析，保留原文。
function readScheduleCard(element: HTMLElement) {
  const [heading, ...rows] = Array.from(element.children)
  if (!heading?.textContent || heading.tagName !== "DIV" || rows.length > scheduleFields.length)
    return false
  const attrs: Record<string, string> = { title: heading.textContent }
  for (const row of rows) {
    const label = row.firstElementChild?.textContent
    const field = scheduleFields.find(([, name]) => label === uiText(name) + "：")
    if (!label || !field || field[0] in attrs || !row.textContent?.startsWith(label)) return false
    attrs[field[0]] = row.textContent.slice(label.length)
  }
  return attrs.time && attrs.duration && attrs.reminder && attrs.repeat ? attrs : false
}

const ScheduleCardNode = Node.create({
  name: "scheduleCard",
  group: "block",
  atom: true,
  selectable: true,
  draggable: false,
  addAttributes() {
    return Object.fromEntries(
      ["title", ...scheduleFields.map(([key]) => key)].map((key) => [
        key,
        { default: "", parseHTML: () => null },
      ])
    )
  },
  parseHTML() {
    return [{ tag: "div[data-schedule-card], div.blue-mail-schedule", getAttrs: readScheduleCard }]
  },
  renderText({ node }) {
    return [
      node.attrs.title,
      ...scheduleRows(node.attrs).map(([label, value]) => label + "：" + value),
    ].join("\n")
  },
  renderHTML({ HTMLAttributes }) {
    const { title } = HTMLAttributes
    const rows = scheduleRows(HTMLAttributes)
    return [
      "div",
      {
        "data-schedule-card": "true",
        class: "blue-mail-schedule",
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

// Tiptap 逐项比较扩展及配置引用，变化时会重设 ProseMirror 视图。
// 每个编辑器单独创建配置，工具栏和附件变化复用它，事件回调仍由 useEditor 更新。
function composerOptions(
  language: Language
): Pick<EditorOptions, "extensions" | "parseOptions" | "editorProps"> {
  return {
    extensions: [
      StarterKit.configure({
        link: false,
        blockquote: { HTMLAttributes: { class: editableQuoteClass } },
      }),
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
    parseOptions: { preserveWhitespace: true },
    editorProps: {
      attributes: {
        class:
          "mail-html min-h-[240px] min-w-0 flex-1 overflow-y-auto px-4 py-4 text-base leading-7 outline-none sm:min-h-[280px] sm:px-6 sm:py-5",
        "aria-label": uiText("正文", [], language),
      },
      // 外部拖放和粘贴共用 ProseMirror 的 HTML 解析入口。内部拖动直接移动节点。
      transformPastedHTML(html) {
        const container = new DOMParser().parseFromString(
          sanitizeComposerHtml(html),
          "text/html"
        ).body
        container.querySelectorAll("img").forEach((img) => {
          const src = (img.getAttribute("src") || "").trim().toLowerCase()
          if (!src.startsWith("data:") && !src.startsWith("cid:") && !src.startsWith("blob:"))
            img.remove()
        })
        container.querySelectorAll("[srcset]").forEach((el) => el.removeAttribute("srcset"))
        // 禁止从剪贴板元数据重新构造已经移除的节点属性。
        container
          .querySelectorAll("[data-pm-slice]")
          .forEach((el) => el.removeAttribute("data-pm-slice"))
        return container.innerHTML
      },
      // 默认解析器把多个连续换行当成一个分段符。按行构造正文节点，保留
      // 空行和缩进，纯文本中的尖括号始终按字面量处理。
      clipboardTextParser: (text, context) => plainTextSlice(text, context),
      handlePaste(view, event, slice) {
        if (slice.size) return false
        // 空切片会删除选区。只剩被过滤的图片时优先使用纯文本，仍为空则保留原文。
        const text = event.clipboardData?.getData("text/plain")
        if (text && event.clipboardData?.getData("text/html")) view.pasteText(text)
        return true
      },
    },
  }
}

// 仅读取历史栈是否为空。选区和格式变化不应重绘附件、引用或整个编辑器。
function historyButtons({ editor }: { editor: Editor }) {
  return { canUndo: undoDepth(editor.state) > 0, canRedo: redoDepth(editor.state) > 0 }
}

function HistoryButtons({ editor }: { editor: Editor }) {
  const { canUndo, canRedo } = useEditorState({ editor, selector: historyButtons })
  return (
    <>
      <ToolbarButton
        label={uiText("撤销")}
        disabled={!canUndo}
        onClick={() => editor.chain().focus().undo().run()}
      >
        <Undo2 className="h-4 w-4" />
      </ToolbarButton>
      <ToolbarButton
        label={uiText("重做")}
        disabled={!canRedo}
        onClick={() => editor.chain().focus().redo().run()}
      >
        <Redo2 className="h-4 w-4" />
      </ToolbarButton>
    </>
  )
}

export const MailBodyComposer = React.memo(function MailBodyComposer({
  templateMailbox,
  onFillSubject,
  currentDraftId,
  defaultValue,
  initialDraftBody,
  quotedHtml,
  quotedText,
  onRemoveQuote,
  files,
  missingAttachments,
  attachmentsDetailUnavailable,
  signatureText,
  maxAttachmentText,
  maxAttachmentBytes = 0,
  messageSizeWarning,
  onChange,
  onUserEdit,
  onPickFiles,
  onReplaceFile,
  replacement,
  onRemoveFile,
  onRenameFile,
  removedFiles,
  onUndoFileRemoval,
}: {
  templateMailbox?: Mailbox
  onFillSubject?: (subject: string) => void
  currentDraftId?: string
  defaultValue: string
  /** Editable body already sanitized by the compose dialog. */
  initialDraftBody?: ComposerValue
  quotedHtml?: string
  quotedText?: string
  onRemoveQuote?: () => void
  files: File[]
  missingAttachments: string[]
  attachmentsDetailUnavailable?: boolean
  signatureText: string
  maxAttachmentText: string
  maxAttachmentBytes?: number
  messageSizeWarning?: string
  onChange: (value: ComposerValue) => void
  onUserEdit?: () => void
  onPickFiles: (files: File[], insertCard?: () => boolean) => boolean
  onReplaceFile?: (index: number, replacement: File) => boolean
  replacement?: File
  onRemoveFile: (index: number | "all") => void
  onRenameFile: (index: number, file: File, name: string) => boolean
  removedFiles?: File[]
  onUndoFileRemoval: () => void
}) {
  const [composerLanguage] = useUiLanguage()

  const fileInputRef = React.useRef<HTMLInputElement>(null)
  const dirtyRef = React.useRef(false)
  // 格式面板按需展开：默认收起，让写作面先于工具存在。
  const [formatOpen, setFormatOpen] = React.useState(false)
  // Keep the dialog mounted after its first open to preserve its form options on cancel.
  const [scheduleOpen, setScheduleOpen] = React.useState<boolean | null>(null)
  const [emojiOpen, setEmojiOpen] = React.useState(false)
  const [insertDialog, setInsertDialog] = React.useState<InsertDialogState | null>(null)
  const [templateTarget, setTemplateTarget] =
    React.useState<Pick<Editor["state"], "doc" | "selection">>()
  const [previewHtml, setPreviewHtml] = React.useState<string | null>(null)
  const previewOpen = previewHtml !== null
  const [empty, setEmpty] = React.useState(!defaultValue.trim())

  // 预填纯文本与粘贴一样逐行构造节点。经 HTML 段落转换会把连续空行合并，
  // 还会让编辑器首次回写时丢失缩进。草稿 HTML 已在写信窗口净化。
  const initialBody = React.useMemo(() => {
    if (initialDraftBody) return initialDraftBody.html || "<p></p>"
    return {
      type: "doc",
      content: defaultValue.split(/\r\n?|\n/).map((text) => ({
        type: "paragraph",
        content: text ? [{ type: "text", text }] : [],
      })),
    }
  }, [defaultValue, initialDraftBody])
  const lastDefaultRef = React.useRef(initialBody)
  const options = React.useMemo(() => composerOptions(composerLanguage), [composerLanguage])
  const editor = useEditor({
    // 等 React 提交后再创建编辑器。首次加载时渲染可能被丢弃，提前创建会
    // 重复解析整份草稿，并让废弃实例的 onCreate 回写正文。
    immediatelyRender: false,
    ...options,
    content: initialBody,
    onCreate({ editor }) {
      const next = composerValueFromEditor(editor)
      onChange(next)
      setEmpty(!next.html)
    },
    onUpdate({ editor }) {
      dirtyRef.current = true
      onUserEdit?.()
      const next = composerValueFromEditor(editor)
      onChange(next)
      setEmpty(!next.html)
    },
  })

  React.useEffect(() => {
    if (!editor || editor.isDestroyed) return
    editor.view.dispatch(editor.state.tr.setMeta("language", composerLanguage))
  }, [editor, composerLanguage])

  React.useEffect(() => {
    if (!editor) return
    if (initialBody === lastDefaultRef.current) return
    lastDefaultRef.current = initialBody
    // 用户主动删空正文也属于编辑，迟到的默认签名不能再填回去。
    if (!dirtyRef.current) {
      // 自动切换发件人签名不进入用户编辑历史，避免撤销时恢复另一邮箱的签名。
      editor
        .chain()
        .setMeta("addToHistory", false)
        .setContent(initialBody, { emitUpdate: false, parseOptions: { preserveWhitespace: true } })
        .run()
      const next = composerValueFromEditor(editor)
      onChange(next)
      setEmpty(!next.html)
    }
  }, [editor, initialBody, onChange])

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
    if (!editor || !insertDialog) return false
    const url = normalizeInsertUrl(value.url, insertDialog.kind)
    if (!url) return false
    if (insertDialog.kind === "link") {
      const applied = applyComposeLink(
        editor,
        url,
        value.text.trim() ||
          (!insertDialog.editing && editor.state.selection.empty ? value.url.trim() : ""),
        insertDialog.selectedText,
        !!insertDialog.editing
      )
      if (applied) editor.commands.focus()
      return applied
    }
    const attrs = { src: url, alt: value.alt.trim() }
    return insertDialog.editing
      ? editor.chain().focus().updateAttributes("image", attrs).run()
      : editor.chain().focus().setImage(attrs).run()
  }

  function insertSignature() {
    if (!editor || !signatureText.trim()) return
    editor
      .chain()
      .focus()
      .insertContent(`<p><br></p><p>-- <br>${plainTextToHtmlFragment(signatureText)}</p>`)
      .run()
  }

  function insertSchedule(file: File, attrs: Record<string, string>) {
    if (!editor || editor.isDestroyed) return false
    return onPickFiles([file], () =>
      editor.chain().focus().insertContent({ type: "scheduleCard", attrs }).run()
    )
  }

  function insertEmoji(emoji: string) {
    editor?.chain().focus().insertContent(emoji).run()
    setEmojiOpen(false)
  }

  function insertTemplate(text: string) {
    if (!editor || editor.isDestroyed || !templateTarget || !text.trim()) return false
    const { doc, selection } = templateTarget
    // 预览期间可能回填签名或完成输入法提交，旧选区不能覆盖新内容。
    if (doc !== editor.state.doc) return false
    const tr = closeHistory(editor.state.tr.setSelection(selection))
    if (selection.$from.parent.type.spec.code) tr.insertText(text)
    else {
      // 插在链接中间时保留周围文本的链接，不能把模板整段指向原地址。
      const marks = selection.$from.marks().filter((mark) => mark.type.name !== "link")
      tr.replaceSelection(plainTextSlice(text, selection.$from, marks))
    }
    if (!tr.docChanged) return false
    editor.view.dispatch(tr.scrollIntoView())
    // 插入后的第一笔键入也应能独立撤销。
    editor.view.dispatch(closeHistory(editor.state.tr))
    return true
  }

  function handlePickedFiles(event: React.ChangeEvent<HTMLInputElement>) {
    const nextFiles = Array.from(event.currentTarget.files || [])
    if (nextFiles.length > 0) onPickFiles(nextFiles)
    event.currentTarget.value = ""
  }

  if (!editor) return <ComposerSkeleton />

  return (
    <div className="flex min-h-[330px] min-w-0 flex-auto shrink-0 flex-col bg-background sm:min-h-[420px]">
      <Input
        ref={fileInputRef}
        type="file"
        multiple
        aria-label={uiText("添加附件")}
        className="hidden"
        onChange={handlePickedFiles}
      />
      <div className={composerToolbarClass}>
        <HistoryButtons editor={editor} />
        <Separator orientation="vertical" className="mx-0.5 h-5 shrink-0 md:mx-2" />
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className="h-8 shrink-0 gap-1 px-1.5 text-brand-strong hover:bg-brand-soft hover:text-brand-strong data-[state=open]:bg-brand-soft sm:px-2"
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
          label={uiText("模板")}
          icon={<FileText className="h-4 w-4" />}
          active={!!templateTarget}
          onClick={() => {
            const { doc, selection } = editor.state
            setTemplateTarget({ doc, selection })
          }}
        />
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
                "h-8 shrink-0 gap-1.5 px-1.5 sm:px-2",
                emojiOpen ? activeToolClass : "text-muted-foreground hover:text-foreground"
              )}
              onMouseDown={(event) => event.preventDefault()}
              title={uiText("表情")}
              aria-label={uiText("表情")}
            >
              <Smile className="h-4 w-4" />
              <span className="hidden sm:inline">{uiText("表情")}</span>
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start" className="w-[min(94vw,19rem)] p-2">
            <div className="grid grid-cols-8 gap-1">
              {composerEmojiOptions.map((emoji) => (
                <Button
                  key={emoji}
                  type="button"
                  variant="ghost"
                  size="icon"
                  className="h-8 w-full min-w-0 p-0 text-lg hover:bg-brand-soft motion-safe:hover:scale-110"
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
        <Separator orientation="vertical" className="mx-0.5 h-5 shrink-0 md:mx-2" />
        <div className="ml-auto flex shrink-0 items-center gap-0.5 sm:gap-1">
          <ToolbarTextButton
            label={uiText("预览")}
            icon={<Eye className="h-4 w-4" />}
            active={previewOpen}
            onClick={() => setPreviewHtml(editor?.getHTML() || "")}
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
        <React.Suspense fallback={<FormatToolbarSkeleton />}>
          <FormatToolbar editor={editor} />
        </React.Suspense>
      )}
      <div
        onPasteCapture={(event) => {
          // 截图和文件复用附件校验。复制富文本时，避免把系统提供的图片副本也发出去。
          const clipboard = event.clipboardData
          if (!clipboard.files.length || clipboard.getData("text/plain").trim()) return
          event.preventDefault()
          event.stopPropagation()
          onPickFiles(Array.from(clipboard.files))
        }}
        className={cn(
          "composer-editor relative flex min-h-[240px] min-w-0 flex-1 border-b border-border/70 bg-card transition-colors focus-within:border-brand/45 sm:min-h-[280px]",
          "[&_.ProseMirror]:min-h-[240px] [&_.ProseMirror]:w-full [&_.ProseMirror]:flex-1 [&_.ProseMirror]:overflow-y-auto [&_.ProseMirror]:px-4 [&_.ProseMirror]:py-4 [&_.ProseMirror]:text-base [&_.ProseMirror]:leading-7 [&_.ProseMirror]:outline-none sm:[&_.ProseMirror]:min-h-[280px] sm:[&_.ProseMirror]:px-6 sm:[&_.ProseMirror]:py-5",
          "[&_.ProseMirror_p.is-editor-empty:first-child::before]:pointer-events-none [&_.ProseMirror_p.is-editor-empty:first-child::before]:float-left [&_.ProseMirror_p.is-editor-empty:first-child::before]:h-0 [&_.ProseMirror_p.is-editor-empty:first-child::before]:text-muted-foreground [&_.ProseMirror_p.is-editor-empty:first-child::before]:content-[attr(data-placeholder)]",
          "[&_.ProseMirror>:first-child]:mt-0! [&_.ProseMirror>:last-child]:mb-0! [&_.ProseMirror_a]:text-brand-strong! [&_.ProseMirror_a]:underline-offset-2",
          "[&_.ProseMirror_ul]:list-disc [&_.ProseMirror_ol]:list-decimal [&_.ProseMirror_blockquote]:border-brand/40! [&_.ProseMirror_pre]:border [&_.ProseMirror_pre]:bg-muted/70!",
          // 只覆盖编辑视图，保留日程卡片和高亮在草稿、发信 HTML 中的原始样式。
          "[&_.blue-mail-schedule]:border-brand/25! [&_.blue-mail-schedule]:bg-brand-soft! [&_.blue-mail-schedule]:text-sm [&_.blue-mail-schedule>div:first-child]:text-brand-strong [&_.blue-mail-schedule_span]:text-muted-foreground!",
          "dark:[&_.ProseMirror_span[style*='background-color']]:text-primary-foreground",
          empty && "[&_.ProseMirror]:caret-brand-strong"
        )}
      >
        <EditorContent editor={editor} className="flex min-h-0 min-w-0 flex-1" />
      </div>
      {quotedHtml && (
        <div className="border-b border-border/70 bg-muted/40">
          <div className="flex items-center justify-between gap-2 px-3 py-1.5 text-xs leading-5 text-muted-foreground sm:px-6">
            <span>{uiText("以下是原邮件，发送时原样附带（只读）")}</span>
            {onRemoveQuote && (
              <Button
                type="button"
                variant="ghost"
                className="h-8 shrink-0 px-2 text-xs hover:bg-destructive/10 hover:text-destructive dark:hover:text-rose-300"
                onClick={onRemoveQuote}
              >
                {uiText("删除")}
              </Button>
            )}
          </div>
          <div className="max-h-[360px] overflow-y-auto overflow-x-hidden border-t border-border/70 bg-white px-2 py-2 sm:px-4">
            <React.Suspense
              fallback={
                <Skeleton className="min-h-[60px] motion-reduce:animate-none!" aria-busy="true" />
              }
            >
              <MailHtmlFrame
                key={quotedHtml.slice(0, 64)}
                bodyHtml={quotedHtml}
                bodyText={quotedText || ""}
                minHeight={60}
              />
            </React.Suspense>
          </div>
        </div>
      )}
      {missingAttachments.length > 0 && (
        <AttachmentAlert>
          {missingAttachments.length} 个附件无法加载，发送时不会包含：
          {missingAttachments.map((name, index) => (
            <React.Fragment key={index}>
              {index > 0 && "、"}
              <bdi className="font-medium">{name}</bdi>
            </React.Fragment>
          ))}
          。请重新添加后再发送。
        </AttachmentAlert>
      )}
      {attachmentsDetailUnavailable && (
        <AttachmentAlert>
          原邮件有附件，但附件明细尚未加载，发送时不会包含这些附件。请重新添加后再发送。
        </AttachmentAlert>
      )}
      {messageSizeWarning && <AttachmentAlert>{messageSizeWarning}</AttachmentAlert>}
      {(files.length > 0 || removedFiles) && (
        <ComposeAttachments
          files={files}
          maxAttachmentBytes={maxAttachmentBytes}
          onRenameFile={onRenameFile}
          onReplaceFile={onReplaceFile}
          replacement={replacement}
          removedFiles={removedFiles}
          onRemoveFile={onRemoveFile}
          onUndoFileRemoval={onUndoFileRemoval}
        />
      )}
      {templateTarget && (
        <TemplateDialog
          key={templateMailbox?.id ?? ""}
          mailbox={templateMailbox}
          onFillSubject={onFillSubject}
          currentDraftId={currentDraftId}
          replacing={!templateTarget.selection.empty}
          onInsert={insertTemplate}
          onClose={() => {
            setTemplateTarget(undefined)
            editor.commands.focus()
          }}
        />
      )}
      <InsertContentDialog
        state={insertDialog}
        onOpenChange={(open) => {
          if (!open) setInsertDialog(null)
        }}
        onConfirm={confirmInsert}
      />
      {scheduleOpen !== null && (
        <React.Suspense fallback={null}>
          <ScheduleDialog
            open={scheduleOpen}
            onOpenChange={setScheduleOpen}
            onConfirm={insertSchedule}
          />
        </React.Suspense>
      )}
      <Dialog open={previewOpen} onOpenChange={(open) => !open && setPreviewHtml(null)}>
        <DialogContent className="w-[min(94vw,44rem)] max-w-none gap-3 bg-card p-3 sm:p-5">
          <ComposerDialogHeading icon={<Eye />}>{uiText("邮件预览")}</ComposerDialogHeading>
          {/* 预览必须走 iframe：引用进来的恶意邮件可以带 <style>，
              直接 innerHTML 会把样式作用到整个应用（伪装登录框）。 */}
          <div className="max-h-[60vh] min-w-0 overflow-y-auto rounded-lg border bg-white p-2 sm:p-4">
            {previewHtml !== null && (
              <React.Suspense
                fallback={
                  <Skeleton
                    className="min-h-[240px] motion-reduce:animate-none!"
                    aria-busy="true"
                  />
                }
              >
                <MailHtmlFrame
                  bodyHtml={sanitizeComposerHtml(previewHtml + (quotedHtml || "")) || "<p></p>"}
                  bodyText={stripHtml(previewHtml)}
                  minHeight={240}
                />
              </React.Suspense>
            )}
          </div>
        </DialogContent>
      </Dialog>
    </div>
  )
})

function AttachmentAlert({ children }: { children: React.ReactNode }) {
  return (
    <div
      role="alert"
      className="flex gap-2 border-b border-destructive/20 bg-destructive/5 px-3 py-2.5 text-sm leading-6 text-destructive sm:px-6 dark:text-rose-300"
    >
      <CircleAlert aria-hidden="true" className="mt-1 size-4 shrink-0" />
      <p className="min-w-0 [overflow-wrap:anywhere]">{children}</p>
    </div>
  )
}

function AttachmentFilename({ file }: { file: File }) {
  return (
    <bdi className="min-w-0 flex-1 truncate text-[13px] font-medium" title={file.name}>
      {file.name}
    </bdi>
  )
}

// 有附件才需要阅读器的预览模块。加载中或加载失败时仍能核对名称、移除和撤销。
const ComposeAttachmentName = React.lazy(() =>
  import("@/components/mail-attachment")
    .then(({ ComposeAttachmentName }) => ({ default: ComposeAttachmentName }))
    .catch(() => ({ default: AttachmentFilename }))
)

function RenameAttachment({ file, onRename }: { file: File; onRename: (name: string) => boolean }) {
  const [open, setOpen] = React.useState(false)
  const [name, setName] = React.useState(file.name)
  const field = React.useRef<HTMLInputElement>(null)
  const problem = draftFilenameError(file, name)
  function rename() {
    if (!problem && onRename(name)) setOpen(false)
  }
  return (
    <Dialog open={open} onOpenChange={(next) => { setOpen(next); if (next) setName(file.name) }}>
      <DialogTrigger asChild>
        <Button type="button" size="icon" variant="ghost" className="size-8 shrink-0"
          aria-label={uiText("重命名附件 {0}", [file.name])}>
          <Pencil className="size-3.5" />
        </Button>
      </DialogTrigger>
      <DialogContent aria-describedby={undefined} onOpenAutoFocus={(event) => {
        event.preventDefault()
        field.current?.focus()
        field.current?.setSelectionRange(0, filenameStemEnd(file.name))
      }}>
        <DialogTitle>{uiText("重命名附件")}</DialogTitle>
        <Input ref={field} aria-label={uiText("文件名")} aria-invalid={!!problem} value={name}
          onChange={(event) => setName(event.currentTarget.value)}
          onKeyDown={(event) => {
            if (event.key !== "Enter" || event.nativeEvent.isComposing) return
            event.preventDefault()
            event.stopPropagation()
            rename()
          }} />
        {problem && <p role="status" className="text-sm text-destructive">{uiText(problem)}</p>}
        <Button type="button" disabled={!!problem} onClick={rename}>{uiText("重命名")}</Button>
      </DialogContent>
    </Dialog>
  )
}

const ComposeAttachments = React.memo(function ComposeAttachments({
  files,
  maxAttachmentBytes,
  onRenameFile,
  onReplaceFile,
  replacement,
  removedFiles,
  onRemoveFile,
  onUndoFileRemoval,
}: {
  files: File[]
  maxAttachmentBytes: number
  onRenameFile: (index: number, file: File, name: string) => boolean
  onReplaceFile?: (index: number, replacement: File) => boolean
  replacement?: File
  removedFiles?: File[]
  onRemoveFile: (index: number | "all") => void
  onUndoFileRemoval: () => void
}) {
  const picker = React.useRef<HTMLInputElement>(null)
  const replaceIndex = React.useRef<number | null>(null)
  React.useLayoutEffect(() => {
    // 选择文件期间附件列表可能已经变化，不能沿用旧行号。
    replaceIndex.current = null
  }, [files])
  const undoFileRef = React.useRef<HTMLButtonElement>(null)
  const attachmentListRef = React.useRef<HTMLDivElement>(null)
  const restoreFocus = React.useRef(false)
  React.useLayoutEffect(() => {
    if (!restoreFocus.current) return
    restoreFocus.current = false
    const target = removedFiles ? undoFileRef.current : attachmentListRef.current
    target?.focus({ preventScroll: true })
    target?.scrollIntoView({ block: "nearest" })
  }, [removedFiles])
  function removeFiles(index: number | "all") {
    restoreFocus.current = true
    onRemoveFile(index)
  }

  return (
    <div
      ref={attachmentListRef}
      role="group"
      aria-label={uiText("附件")}
      tabIndex={-1}
      className="bg-muted/40 px-3 py-3 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-brand sm:px-6"
    >
      {onReplaceFile && (
        <Input
          ref={picker}
          type="file"
          className="hidden"
          aria-label={uiText("选择替换文件")}
          onChange={(event) => {
            const index = replaceIndex.current
            replaceIndex.current = null
            const file = event.currentTarget.files?.[0]
            event.currentTarget.value = ""
            if (index !== null && file) restoreFocus.current = onReplaceFile(index, file)
          }}
        />
      )}
      <div className="mb-2 flex flex-wrap items-center justify-between gap-x-2 gap-y-1 text-xs">
        <p
          role="status"
          className="flex items-center gap-1.5 font-medium tabular-nums text-muted-foreground"
        >
          <Paperclip aria-hidden="true" className="size-3.5 text-brand-strong" />
          {uiText("附件 {0}/{1} · 合计 {2}/{3}", [
            files.length,
            MAX_ATTACHMENT_COUNT,
            formatBytes(files.reduce((total, file) => total + file.size, 0)),
            formatBytes(MAX_TOTAL_ATTACHMENT_BYTES),
          ])}
        </p>
        {files.length > 1 && (
          <Button
            type="button"
            size="sm"
            variant="ghost"
            className="h-7 px-1.5 text-xs text-muted-foreground hover:bg-destructive/10 hover:text-destructive dark:hover:text-rose-300"
            onClick={() => removeFiles("all")}
          >
            {uiText("移除全部附件")}
          </Button>
        )}
      </div>
      {removedFiles && (
        <div className="mb-2 flex items-center justify-between gap-2 rounded-lg border border-brand/20 bg-brand-soft px-2.5 py-1.5 text-xs leading-5">
          <span
            className="flex min-w-0 flex-col text-brand-strong sm:flex-row sm:items-center sm:gap-2"
            role="status"
          >
            {removedFiles.length === 1 ? (
              <>
                <span className="shrink-0 font-medium">
                  {uiText(replacement ? "已替换附件" : "已移除附件")}
                </span>
                <span className="flex min-w-0 items-center gap-1.5 text-foreground">
                  <bdi className="truncate" title={removedFiles[0].name}>
                    {removedFiles[0].name}
                  </bdi>
                  {replacement && (
                    <>
                      <span className="shrink-0 text-brand-strong">→</span>
                      <bdi className="truncate font-medium" title={replacement.name}>
                        {replacement.name}
                      </bdi>
                    </>
                  )}
                </span>
              </>
            ) : (
              uiText("已移除 {0} 个附件", [removedFiles.length])
            )}
          </span>
          <Button
            ref={undoFileRef}
            type="button"
            variant="link"
            size="sm"
            className="h-8 shrink-0 gap-1 px-1 text-xs text-brand-strong"
            onClick={() => {
              restoreFocus.current = true
              onUndoFileRemoval()
            }}
          >
            <Undo2 />
            {uiText(replacement ? "撤销替换" : "撤销移除")}
          </Button>
        </div>
      )}
      <div className="grid grid-cols-[repeat(auto-fit,minmax(min(100%,18rem),1fr))] gap-2">
        {files.map((file, index) => (
          <Badge
            key={`${file.name}-${file.size}-${index}`}
            variant="outline"
            className="h-11 min-w-0 gap-1 rounded-lg border-border bg-card pr-1 pl-2.5 font-normal shadow-[var(--control-shadow)] hover:border-brand/30 focus-within:border-brand/50 focus-within:shadow-[var(--control-shadow-hover)]"
          >
            <React.Suspense fallback={<AttachmentFilename file={file} />}>
              <ComposeAttachmentName file={file} files={files} index={index} />
            </React.Suspense>
            <span className="mx-1 shrink-0 tabular-nums text-muted-foreground">
              {formatBytes(file.size)}
              {maxAttachmentBytes > 0 && file.size > maxAttachmentBytes && (
                <span className="text-destructive"> {uiText("· 超限")}</span>
              )}
            </span>
            <RenameAttachment file={file} onRename={(name) => onRenameFile(index, file, name)} />
            {onReplaceFile && (
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className="size-8 shrink-0 text-muted-foreground hover:bg-brand-soft hover:text-brand-strong"
                aria-label={uiText("替换附件 {0}", [file.name])}
                title={uiText("替换附件")}
                onClick={() => {
                  replaceIndex.current = index
                  picker.current?.click()
                }}
              >
                <Replace className="size-3.5" />
              </Button>
            )}
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="size-8 shrink-0 text-muted-foreground hover:bg-destructive/10 hover:text-destructive dark:hover:text-rose-300"
              aria-label={uiText("移除附件 {0}", [file.name])}
              onClick={() => removeFiles(index)}
            >
              <X className="h-3.5 w-3.5" />
            </Button>
          </Badge>
        ))}
      </div>
    </div>
  )
})
