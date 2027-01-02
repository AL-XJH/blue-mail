import * as React from "react"
import { Extension, Node } from "@tiptap/core"
import { Fragment, Slice, type ResolvedPos } from "@tiptap/pm/model"
import { closeHistory, redoDepth, undoDepth } from "@tiptap/pm/history"
import { type Editor, EditorContent, useEditor, useEditorState } from "@tiptap/react"
import StarterKit from "@tiptap/starter-kit"
import LinkExtension from "@tiptap/extension-link"
import ImageExtension from "@tiptap/extension-image"
import TextAlign from "@tiptap/extension-text-align"
import Placeholder from "@tiptap/extension-placeholder"
import { BackgroundColor, Color, FontFamily, FontSize } from "@tiptap/extension-text-style"
import {
  CalendarDays,
  ChevronDown,
  CircleAlert,
  Eye,
  FileText,
  Image,
  Link,
  Paperclip,
  Plus,
  Redo2,
  Replace,
  RotateCcw,
  Signature,
  Smile,
  Trash2,
  Type,
  Undo2,
} from "lucide-react"
import { uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { toast } from "@/hooks/use-toast"
import type { Mailbox } from "@/lib/api"
import { MAX_ATTACHMENT_COUNT, MAX_TOTAL_ATTACHMENT_BYTES } from "@/lib/mail-size"
import { originalDraftFile } from "@/lib/draft-file-name"
import { cn, formatBytes } from "@/lib/utils"
import { ActionLabel } from "@/components/action-label"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Badge } from "@/components/ui/badge"
import { Dialog, DialogContent } from "@/components/ui/dialog"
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
import { applyComposeLink } from "@/lib/compose-link"
import { editableQuoteClass } from "@/lib/compose-draft-body"
import { ComposerTextStyle } from "@/lib/composer-text-style"
import {
  type InsertDialogState,
  type InsertDialogValue,
  activeToolClass,
  toolbarIconClass,
  toolbarTextClass,
  ComposerDialogHeading,
  ComposerSkeleton,
  InsertContentDialog,
  RenameAttachmentDialog,
  ToolbarButton,
  ToolbarTextButton,
} from "@/components/mail-composer-parts"

const loadFormat = () => import("@/components/mail-composer-format")
const loadSchedule = () => import("@/components/mail-composer-schedule")
const loadTemplate = () => import("@/lib/compose-template-dialog")
const loadFrame = () => import("@/components/mail-html-frame")
const loadAttachments = () => import("@/components/mail-attachment")

// 只保留成功加载的模块。失败时留在写信窗口，下次打开工具时重新请求。
function useComposerModule<T extends object>(
  load: () => Promise<T>,
  enabled: boolean,
  onFailure: () => void
) {
  const [loaded, setLoaded] = React.useState<T>()
  const fail = React.useEffectEvent(onFailure)
  React.useEffect(() => {
    if (!enabled || loaded) return
    let active = true
    void load().then(
      (module) => {
        if (active) setLoaded(module)
      },
      () => {
        if (active) fail()
      }
    )
    return () => {
      active = false
    }
  }, [load, enabled, loaded])
  return loaded
}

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

// 逐段回复中的原信和用户新建的引用都在编辑器内。保留两者的区别，
// 避免保存草稿后，模板把原信当成自写内容插入下一封邮件。
const QuoteOrigin = Extension.create({
  name: "quoteOrigin",
  addGlobalAttributes() {
    return [
      {
        types: ["blockquote"],
        attributes: {
          authored: {
            default: true,
            parseHTML: (element) => element.classList.contains(editableQuoteClass),
            renderHTML: ({ authored }) => (authored ? { class: editableQuoteClass } : {}),
          },
        },
      },
    ]
  },
})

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
          "border:1px solid #c8cefa;border-radius:8px;padding:14px 16px;margin:16px 0;background:#f3f4ff;",
      },
      [
        "div",
        { style: "font-weight:600;font-size:16px;margin-bottom:10px;" },
        title || uiText("日程"),
      ],
      ...rows.map(([label, value]) => [
        "div",
        { style: "margin:6px 0;" },
        ["span", { style: "color:#414c94;" }, `${label}：`],
        value,
      ]),
    ]
  },
})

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
        <Undo2 />
      </ToolbarButton>
      <ToolbarButton
        label={uiText("重做")}
        disabled={!canRedo}
        onClick={() => editor.chain().focus().redo().run()}
      >
        <Redo2 />
      </ToolbarButton>
    </>
  )
}

type ComposerDialog =
  | { kind: "template"; target: Pick<Editor["state"], "doc" | "selection"> }
  | { kind: "schedule"; target: Pick<Editor["state"], "doc" | "selection"> }
  | { kind: "preview"; html: string }
  | { kind: "insert"; state: InsertDialogState }

export const MailBodyComposer = React.memo(function MailBodyComposer({
  templateMailbox,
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
  const [emojiOpen, setEmojiOpen] = React.useState(false)
  const emojiInserted = React.useRef(false)
  const [dialog, setDialog] = React.useState<ComposerDialog | null>(null)
  const scheduleTarget = dialog?.kind === "schedule" ? dialog.target : undefined
  const scheduleOpen = !!scheduleTarget
  const insertDialog = dialog?.kind === "insert" ? dialog.state : null
  const templateTarget = dialog?.kind === "template" ? dialog.target : undefined
  const previewHtml = dialog?.kind === "preview" ? dialog.html : null
  const previewOpen = previewHtml !== null
  function closeDialog(kind: ComposerDialog["kind"]) {
    setDialog((current) => (current?.kind === kind ? null : current))
  }
  const [empty, setEmpty] = React.useState(!defaultValue.trim())
  const [failedTool, setFailedTool] = React.useState<string>()
  const FormatToolbar = useComposerModule(loadFormat, formatOpen, () => {
    setFormatOpen(false)
    setFailedTool("格式")
  })?.default
  const TemplateDialog = useComposerModule(loadTemplate, !!templateTarget, () => {
    closeDialog("template")
    setFailedTool("模板")
  })?.default
  const ScheduleDialog = useComposerModule(loadSchedule, scheduleOpen, () => {
    closeDialog("schedule")
    setFailedTool("日程")
  })?.default
  const [frameFailed, setFrameFailed] = React.useState(false)
  const MailHtmlFrame = useComposerModule(
    loadFrame,
    (!!quotedHtml || previewOpen) && !frameFailed,
    () => setFrameFailed(true)
  )?.MailHtmlFrame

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
  // 编辑器无法表示表格等排版。正文第一次实际编辑之前，预览和保存都沿用
  // prepareDraftBody 已净化、已拆出文末引用的原稿。
  const syncBody = React.useCallback(
    (editor: Editor) => {
      const next =
        !dirtyRef.current && initialDraftBody ? initialDraftBody : composerValueFromEditor(editor)
      onChange(next)
      setEmpty(!next.html)
    },
    [initialDraftBody, onChange]
  )
  const editor = useEditor({
    // 等 React 提交后再创建编辑器。首次加载时渲染可能被丢弃，提前创建会
    // 重复解析整份草稿，并让废弃实例的 onCreate 回写正文。
    immediatelyRender: false,
    extensions: [
      StarterKit.configure({ link: false }),
      QuoteOrigin,
      ComposerTextStyle,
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
    content: initialBody,
    parseOptions: { preserveWhitespace: true },
    editorProps: {
      attributes: {
        class:
          "mail-html min-h-[240px] min-w-0 flex-1 overflow-y-auto px-4 py-4 text-base leading-7 outline-none sm:min-h-[280px] sm:px-6 sm:py-5",
        "aria-label": uiText("正文"),
      },
      // 外部拖放和粘贴共用 ProseMirror 的 HTML 解析入口。内部拖动直接移动节点。
      transformPastedHTML(html) {
        const container = new DOMParser().parseFromString(
          sanitizeComposerHtml(html),
          "text/html"
        ).body
        container.querySelectorAll("blockquote").forEach((quote) => {
          quote.classList.add(editableQuoteClass)
        })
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
    onCreate({ editor }) {
      if (!dirtyRef.current) syncBody(editor)
    },
    onUpdate({ editor, transaction }) {
      // 切换语言或选区时，StarterKit 也可能自动补一个末尾空段落。
      if (!transaction.docChanged) return
      dirtyRef.current = true
      onUserEdit?.()
      syncBody(editor)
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
      syncBody(editor)
      if (previewOpen) {
        const html = initialDraftBody?.html ?? editor.getHTML()
        setDialog((current) => (current?.kind === "preview" ? { ...current, html } : current))
      }
    }
  }, [editor, initialBody, initialDraftBody, previewOpen, syncBody])

  function openInsertDialog(kind: InsertDialogState["kind"]) {
    if (!editor) return
    if (kind === "link") {
      const attrs = editor.getAttributes("link") as { href?: string }
      setDialog({
        kind: "insert",
        state: {
          kind,
          selectedText: editorTextSelection(editor),
          url: attrs.href || "",
          editing: Boolean(attrs.href),
        },
      })
      return
    }
    const imageAttrs = selectedImageAttributes(editor)
    setDialog({
      kind: "insert",
      state: {
        kind,
        selectedText: "",
        url: imageAttrs?.src || "",
        alt: imageAttrs?.alt || "",
        editing: Boolean(imageAttrs?.src),
      },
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
    if (!editor || editor.isDestroyed || !scheduleTarget) return false
    const { doc, selection } = scheduleTarget
    if (doc !== editor.state.doc) {
      toast({ title: uiText("正文已变化，请关闭日程并重新选择插入位置。") })
      return false
    }
    return onPickFiles([file], () =>
      editor
        .chain()
        .focus()
        .command(({ tr }) => {
          tr.setSelection(selection)
          return true
        })
        .insertContent({ type: "scheduleCard", attrs })
        .run()
    )
  }

  function insertEmoji(emoji: string) {
    emojiInserted.current =
      !!editor && !editor.isDestroyed && editor.chain().focus().insertContent(emoji).run()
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
    editor.commands.focus()
    return true
  }

  function handlePickedFiles(event: React.ChangeEvent<HTMLInputElement>) {
    const nextFiles = Array.from(event.currentTarget.files || [])
    if (nextFiles.length > 0) onPickFiles(nextFiles)
    event.currentTarget.value = ""
  }

  if (!editor) return <ComposerSkeleton />

  const frameError = frameFailed && (
    <div className="bg-card">
      <ComposerAlert>
        {uiText("邮件预览加载失败。")}
        <Button
          type="button"
          variant="outline"
          size="sm"
          className={cn("min-w-0 max-w-full", toolbarIconClass)}
          onClick={() => setFrameFailed(false)}
        >
          <ActionLabel icon={RotateCcw}>{uiText("重试")}</ActionLabel>
        </Button>
      </ComposerAlert>
    </div>
  )

  return (
    <div className="@container/composer flex min-h-[330px] min-w-0 flex-auto shrink-0 flex-col bg-background sm:min-h-[420px]">
      <Input
        ref={fileInputRef}
        type="file"
        multiple
        className="hidden"
        onChange={handlePickedFiles}
      />
      {/* 先收紧间距，再按编辑区可用宽度显示文字，保留 32px 的图标按钮。 */}
      <div className="flex min-h-12 shrink-0 items-center overflow-x-auto border-b bg-background px-1 py-2 @[22rem]/composer:gap-0.5 @[22rem]/composer:px-2 @2xl/composer:gap-1 @2xl/composer:px-5 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
        <HistoryButtons editor={editor} />
        <Separator
          orientation="vertical"
          className="h-5 @[22rem]/composer:mx-0.5 @2xl/composer:mx-2"
        />
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className={cn(
                "group/tool shrink-0 gap-1 px-1.5 data-[state=open]:bg-secondary data-[state=open]:text-secondary-foreground @xl/composer:px-2",
                toolbarIconClass
              )}
              onMouseDown={(event) => event.preventDefault()}
              title={uiText("插入")}
              aria-label={uiText("插入")}
            >
              <Plus aria-hidden="true" />
              <span className="hidden @xl/composer:inline">{uiText("插入")}</span>
              <ChevronDown aria-hidden="true" className="group-data-[state=open]/tool:rotate-180" />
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
          icon={<FileText />}
          active={!!templateTarget}
          onClick={() => {
            setFailedTool(undefined)
            const { doc, selection } = editor.state
            setDialog({ kind: "template", target: { doc, selection } })
          }}
        />
        <ToolbarTextButton
          label={uiText("日程")}
          icon={<CalendarDays />}
          onClick={() => {
            setFailedTool(undefined)
            const { doc, selection } = editor.state
            setDialog({ kind: "schedule", target: { doc, selection } })
          }}
        />
        <DropdownMenu
          open={emojiOpen}
          onOpenChange={(open) => {
            if (open) emojiInserted.current = false
            setEmojiOpen(open)
          }}
        >
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              variant={emojiOpen ? "secondary" : "ghost"}
              size="sm"
              className={cn(
                toolbarTextClass,
                toolbarIconClass,
                emojiOpen
                  ? activeToolClass
                  : "text-icon-muted hover:text-icon-hover focus-visible:text-icon-hover"
              )}
              onMouseDown={(event) => event.preventDefault()}
              title={uiText("表情")}
              aria-label={uiText("表情")}
            >
              <Smile aria-hidden="true" />
              <span className="hidden truncate @xl/composer:inline">{uiText("表情")}</span>
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent
            align="start"
            className="w-[min(94vw,19rem)] p-2"
            onCloseAutoFocus={(event) => {
              if (!emojiInserted.current) return
              emojiInserted.current = false
              if (editor.isDestroyed || !editor.isEditable) return
              event.preventDefault()
              editor.commands.focus()
            }}
          >
            <div className="grid grid-cols-8 gap-1">
              {composerEmojiOptions.map((emoji) => (
                <DropdownMenuItem key={emoji} asChild onSelect={() => insertEmoji(emoji)}>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="h-8 w-full min-w-0 p-0 text-lg"
                  >
                    {emoji}
                  </Button>
                </DropdownMenuItem>
              ))}
            </div>
          </DropdownMenuContent>
        </DropdownMenu>
        <ToolbarTextButton
          label={uiText("格式")}
          icon={<Type />}
          active={formatOpen}
          onClick={() => {
            setFailedTool(undefined)
            setFormatOpen((value) => !value)
          }}
        />
        <Separator
          orientation="vertical"
          className="h-5 @[22rem]/composer:mx-0.5 @2xl/composer:mx-2"
        />
        <div className="ml-auto flex shrink-0 items-center gap-[inherit]">
          <ToolbarTextButton
            label={uiText("预览")}
            icon={<Eye />}
            active={previewOpen}
            onClick={() => {
              setFrameFailed(false)
              const original = dirtyRef.current ? undefined : initialDraftBody
              setDialog({ kind: "preview", html: original?.html ?? editor.getHTML() })
            }}
          />
          <ToolbarTextButton
            label={uiText("签名")}
            icon={<Signature />}
            onClick={insertSignature}
            disabled={!signatureText.trim()}
          />
        </div>
      </div>
      {failedTool && (
        <ComposerAlert>{uiText("「{0}」加载失败，请重新打开。", [failedTool])}</ComposerAlert>
      )}
      {formatOpen &&
        (FormatToolbar ? (
          <FormatToolbar editor={editor} />
        ) : (
          <div
            className="flex min-h-12 shrink-0 gap-2 border-b bg-muted/45 px-3 py-2 sm:px-6"
            aria-busy="true"
          >
            <Skeleton className="h-8 w-28" />
            <Skeleton className="h-8 w-20" />
            <Skeleton className="h-8 w-32" />
          </div>
        ))}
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
          "dark:[&_.ProseMirror_.composer-light-highlight]:text-primary-foreground",
          empty && "[&_.ProseMirror]:caret-brand-strong"
        )}
      >
        <EditorContent editor={editor} className="flex min-h-0 min-w-0 flex-1" />
      </div>
      {quotedHtml && (
        <div className="border-b border-border/70 bg-muted/40">
          <div className="flex min-w-0 flex-wrap items-center justify-between gap-2 px-3 py-1.5 text-xs leading-5 text-muted-foreground sm:px-6">
            <span className="min-w-0 flex-1 wrap-anywhere">
              {uiText("以下是原邮件，发送时原样附带（只读）")}
            </span>
            {onRemoveQuote && (
              <Button
                size="sm"
                type="button"
                variant="destructive"
                className="min-w-0 max-w-full shrink-0 px-2"
                onClick={onRemoveQuote}
              >
                <ActionLabel icon={Trash2}>{uiText("删除")}</ActionLabel>
              </Button>
            )}
          </div>
          <div className="max-h-[360px] overflow-y-auto overflow-x-hidden border-t border-border/70 bg-white px-2 py-2 sm:px-4">
            {MailHtmlFrame ? (
              <MailHtmlFrame
                key={quotedHtml.slice(0, 64)}
                bodyHtml={quotedHtml}
                bodyText={quotedText || ""}
                minHeight={60}
              />
            ) : (
              frameError || <Skeleton className="min-h-[60px]" aria-busy="true" />
            )}
          </div>
        </div>
      )}
      {missingAttachments.length > 0 && (
        <ComposerAlert>
          {missingAttachments.length} 个附件无法加载，发送时不会包含：
          {missingAttachments.map((name, index) => (
            <React.Fragment key={index}>
              {index > 0 && "、"}
              <bdi className="font-medium">{name}</bdi>
            </React.Fragment>
          ))}
          。请重新添加后再发送。
        </ComposerAlert>
      )}
      {attachmentsDetailUnavailable && (
        <ComposerAlert>
          原邮件有附件，但附件明细尚未加载，发送时不会包含这些附件。请重新添加后再发送。
        </ComposerAlert>
      )}
      {(files.length > 0 || removedFiles) && (
        <ComposeAttachments
          files={files}
          maxAttachmentBytes={maxAttachmentBytes}
          messageSizeWarning={messageSizeWarning}
          onRenameFile={onRenameFile}
          onReplaceFile={onReplaceFile}
          replacement={replacement}
          removedFiles={removedFiles}
          onRemoveFile={onRemoveFile}
          onUndoFileRemoval={onUndoFileRemoval}
        />
      )}
      {templateTarget && TemplateDialog && (
        <TemplateDialog
          key={templateMailbox?.id ?? ""}
          mailbox={templateMailbox}
          currentDraftId={currentDraftId}
          replacing={!templateTarget.selection.empty}
          onInsert={insertTemplate}
          onClose={() => closeDialog("template")}
        />
      )}
      <InsertContentDialog
        state={insertDialog}
        onOpenChange={(open) => {
          if (!open) closeDialog("insert")
        }}
        onConfirm={confirmInsert}
      />
      {/* 首次成功加载后保持挂载，取消时保留表单选项。 */}
      {ScheduleDialog && (
        <ScheduleDialog
          open={scheduleOpen}
          onOpenChange={(open) => {
            if (!open) closeDialog("schedule")
          }}
          onConfirm={insertSchedule}
        />
      )}
      <Dialog open={previewOpen} onOpenChange={(open) => !open && closeDialog("preview")}>
        <DialogContent className="w-[min(94vw,44rem)] max-w-none gap-3 bg-card p-3 sm:p-5">
          <ComposerDialogHeading icon={<Eye />}>{uiText("邮件预览")}</ComposerDialogHeading>
          {/* 预览必须走 iframe：引用进来的恶意邮件可以带 <style>，
              直接 innerHTML 会把样式作用到整个应用（伪装登录框）。 */}
          <div className="max-h-[60vh] min-w-0 overflow-y-auto rounded-lg border bg-white p-2 sm:p-4">
            {previewHtml !== null &&
              (MailHtmlFrame ? (
                <MailHtmlFrame
                  bodyHtml={sanitizeComposerHtml(previewHtml + (quotedHtml || "")) || "<p></p>"}
                  bodyText={stripHtml(previewHtml)}
                  minHeight={240}
                />
              ) : (
                frameError || <Skeleton className="min-h-[240px]" aria-busy="true" />
              ))}
          </div>
        </DialogContent>
      </Dialog>
    </div>
  )
})

function ComposerAlert({ children }: { children: React.ReactNode }) {
  return (
    <div
      role="alert"
      className="flex gap-2 border-b border-destructive/20 bg-destructive/5 px-3 py-2.5 text-sm leading-6 text-destructive sm:px-6"
    >
      <CircleAlert aria-hidden="true" className="mt-1 size-4 shrink-0" />
      <p className="min-w-0 [overflow-wrap:anywhere]">{children}</p>
    </div>
  )
}

function AttachmentFilename({ file }: { file: File }) {
  return (
    <bdi className="min-w-0 max-w-48 truncate" title={file.name}>
      {file.name}
    </bdi>
  )
}

// 有附件才需要阅读器的预览模块。加载中或加载失败时仍能核对名称、移除和撤销。
function ComposeAttachmentName({ file }: { file: File }) {
  const [failedFile, setFailedFile] = React.useState<File>()
  const AttachmentName = useComposerModule(loadAttachments, failedFile !== file, () =>
    setFailedFile(file)
  )?.ComposeAttachmentName
  if (AttachmentName) return <AttachmentName file={file} />
  if (failedFile !== file) return <AttachmentFilename file={file} />
  return (
    <Button
      type="button"
      size="sm"
      variant="outline"
      className={cn("min-w-0 shrink", toolbarIconClass)}
      aria-label={uiText("附件预览加载失败，点击重试：{0}", [file.name])}
      title={uiText("附件预览加载失败，点击重试")}
      onClick={() => setFailedFile(undefined)}
    >
      <RotateCcw aria-hidden="true" />
      <AttachmentFilename file={file} />
    </Button>
  )
}

const ComposeAttachments = React.memo(function ComposeAttachments({
  maxAttachmentBytes,
  messageSizeWarning,
  files,
  onRenameFile,
  onReplaceFile,
  replacement,
  removedFiles,
  onRemoveFile,
  onUndoFileRemoval,
}: {
  files: File[]
  maxAttachmentBytes: number
  messageSizeWarning?: string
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
      <div className="mb-2 flex min-w-0 max-w-full flex-wrap items-center justify-between gap-x-2 gap-y-1 text-xs">
        <p
          role="status"
          className="flex min-w-0 items-center gap-1.5 font-medium wrap-anywhere tabular-nums text-muted-foreground"
        >
          <Paperclip aria-hidden="true" className="size-3.5 shrink-0 text-icon-muted" />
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
            variant="destructive"
            className="ml-auto min-w-0 max-w-full px-2"
            onClick={() => removeFiles("all")}
          >
            <ActionLabel icon={Trash2}>{uiText("移除全部附件")}</ActionLabel>
          </Button>
        )}
      </div>
      {!!files.length && messageSizeWarning && (
        <p role="status" className="mb-2 text-xs text-destructive">
          {messageSizeWarning}
        </p>
      )}
      {removedFiles && (
        <div className="mb-2 flex min-w-0 max-w-full flex-wrap items-center gap-x-2 gap-y-1 rounded-md border border-brand/15 bg-brand-soft px-2 py-1 text-xs">
          <span className="min-w-0 flex-1 basis-40 truncate text-muted-foreground" role="status">
            {removedFiles.length === 1 ? (
              <>
                {uiText(replacement ? "已替换附件" : "已移除附件")}{" "}
                <bdi title={removedFiles[0].name}>{removedFiles[0].name}</bdi>
                {replacement && (
                  <>
                    {" "}
                    → <bdi title={replacement.name}>{replacement.name}</bdi>
                  </>
                )}
              </>
            ) : (
              uiText("已移除 {0} 个附件", [removedFiles.length])
            )}
          </span>
          <Button
            ref={undoFileRef}
            type="button"
            variant="outline"
            size="sm"
            className={cn("ml-auto min-w-0 max-w-full", toolbarIconClass)}
            onKeyDown={(event) => {
              if (event.key === "Enter" && event.repeat) event.preventDefault()
            }}
            onClick={() => {
              restoreFocus.current = true
              onUndoFileRemoval()
            }}
          >
            <ActionLabel icon={Undo2}>{uiText(replacement ? "撤销替换" : "撤销移除")}</ActionLabel>
          </Button>
        </div>
      )}
      <div className="@container flex flex-wrap gap-2">
        {files.map((file, index) => (
          <Badge
            key={`${originalDraftFile(file).name}-${file.size}-${index}`}
            variant="outline"
            className="min-h-10 min-w-0 max-w-full gap-1 bg-card pr-1 pl-2.5 font-normal shadow-[var(--control-shadow)] focus-within:border-brand/50 hover:border-brand/30 @max-3xs:flex-wrap"
          >
            <div className="flex min-w-0 items-center gap-2 @max-3xs:basis-full">
              <React.Suspense fallback={<AttachmentFilename file={file} />}>
                <ComposeAttachmentName file={file} />
              </React.Suspense>
              {maxAttachmentBytes > 0 && file.size > maxAttachmentBytes ? (
                <span className="shrink-0 tabular-nums text-destructive">
                  {uiText("{0} · 超限", [formatBytes(file.size)])}
                </span>
              ) : (
                <span className="shrink-0 tabular-nums text-muted-foreground">
                  {formatBytes(file.size)}
                </span>
              )}
            </div>
            <RenameAttachmentDialog
              file={file}
              onRename={(name) => onRenameFile(index, file, name)}
            />
            {onReplaceFile && (
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className="size-8"
                aria-label={uiText("替换附件 {0}", [file.name])}
                title={uiText("替换附件")}
                onClick={() => {
                  replaceIndex.current = index
                  picker.current?.click()
                }}
              >
                <Replace aria-hidden="true" />
              </Button>
            )}
            <Button
              type="button"
              variant="destructive"
              size="icon"
              className="size-8"
              aria-label={uiText("移除附件 {0}", [file.name])}
              onClick={() => removeFiles(index)}
            >
              <Trash2 aria-hidden="true" />
            </Button>
          </Badge>
        ))}
      </div>
    </div>
  )
})
