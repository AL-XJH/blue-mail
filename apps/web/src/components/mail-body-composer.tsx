import * as React from "react"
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
  Signature,
  Smile,
  Strikethrough,
  Type,
  Underline,
  Undo2,
  X,
} from "lucide-react"
import { type Language, uiText, useLanguage as useUiLanguage } from "@/lib/language"
import { MAX_ATTACHMENT_COUNT, MAX_TOTAL_ATTACHMENT_BYTES } from "@/lib/mail-size"
import { cn, formatBytes } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Badge } from "@/components/ui/badge"
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Separator } from "@/components/ui/separator"
import {
  type ComposerValue,
  plainTextComposerValue,
  plainTextToHtml,
  plainTextToHtmlFragment,
  sanitizeComposerHtml,
} from "@/components/mail-content"
import {
  type ScheduleDraft,
  durationLabel,
  normalizeSchedule,
  reminderLabel,
  repeatLabel,
  scheduleToFile,
  scheduleTimeLabel,
} from "@/components/mail-schedule-utils"
import { MailHtmlFrame } from "@/components/mail-html-frame"
import { stripHtml } from "@/lib/mail-html-text"
import {
  composerFontOptions,
  composerFontSizeOptions,
  composerFontSizeValueByKey,
  composerEmojiOptions,
  composerMenuItemClass,
  composerHighlightColors,
  composerTextColors,
  composerValueFromEditor,
  editorTextSelection,
  fontLabel,
  fontSizeLabel,
  normalizeFontName,
  normalizeFontSize,
  normalizeInsertUrl,
  selectedImageAttributes,
} from "@/lib/composer-helpers"
import { applyComposeLink } from "@/lib/compose-link"
import {
  type InsertDialogState,
  type InsertDialogValue,
  InsertContentDialog,
  ToolbarTextButton,
} from "@/components/mail-composer-parts"

const ScheduleDialog = React.lazy(() => import("@/components/mail-composer-schedule"))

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

export const MailBodyComposer = React.memo(function MailBodyComposer({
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
  onChange,
  onUserEdit,
  onPickFiles,
  onRemoveFile,
}: {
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
  onChange: (value: ComposerValue) => void
  onUserEdit?: () => void
  onPickFiles: (files: File[]) => void
  onRemoveFile: (index: number) => void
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
  const [previewHtml, setPreviewHtml] = React.useState<string | null>(null)
  const previewOpen = previewHtml !== null
  const [empty, setEmpty] = React.useState(!defaultValue.trim())
  const [selectionVersion, setSelectionVersion] = React.useState(0)
  const toolbarStateRef = React.useRef("")

  const initialBody = React.useMemo(
    () => initialDraftBody ?? plainTextComposerValue(defaultValue),
    [defaultValue, initialDraftBody]
  )
  const lastDefaultRef = React.useRef(initialBody)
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
    content: initialBody.html || "<p></p>",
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
      setEmpty(!next.html)
    },
    onUpdate({ editor }) {
      dirtyRef.current = true
      onUserEdit?.()
      const next = composerValueFromEditor(editor)
      onChange(next)
      setEmpty(!next.html)
    },
    onTransaction({ editor: current, transaction }) {
      if (
        !transaction.docChanged &&
        !transaction.selectionSet &&
        !transaction.storedMarksSet
      ) {
        return
      }

      // 收起格式栏时只显示撤销和重做。isActive 在大选区上会反复遍历文档，
      // 移动光标不改历史，也不需要为隐藏的格式按钮触发渲染。
      if (!formatOpen && !transaction.docChanged) return
      const history = current.can()
      const historyState = [history.undo(), history.redo()]
      if (!formatOpen) {
        const state = historyState.join("|")
        if (state !== toolbarStateRef.current) {
          toolbarStateRef.current = state
          setSelectionVersion((value) => value + 1)
        }
        return
      }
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
        ...historyState,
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
    if (initialBody === lastDefaultRef.current) return
    lastDefaultRef.current = initialBody
    // 用户主动删空正文也属于编辑，迟到的默认签名不能再填回去。
    if (!dirtyRef.current) {
      editor.commands.setContent(initialBody.html || "<p></p>", { emitUpdate: false })
      onChange(initialBody)
      setEmpty(!initialBody.text.trim() && !initialBody.html)
    }
  }, [editor, initialBody, onChange])

  const textStyleAttributes = (formatOpen ? editor?.getAttributes("textStyle") : undefined) as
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
                  ? "border border-brand/30 bg-brand-soft text-brand hover:bg-brand-soft/80 hover:text-brand"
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
          onClick={() => {
            // 收起期间光标可能已移到其他格式，不能复用上次展开时的比较基线。
            toolbarStateRef.current = ""
            setFormatOpen((value) => !value)
          }}
        />
        <Separator orientation="vertical" className="mx-1 h-6 shrink-0 sm:mx-2" />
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
                    ? "border-brand/30 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80 hover:text-brand"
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
                    ? "border-brand/30 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80 hover:text-brand"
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
                    ? "border-brand/30 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80 hover:text-brand"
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
                    ? "border-brand/30 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80 hover:text-brand"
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
        onPasteCapture={(event) => {
          // 截图和文件复用附件校验。复制富文本时，避免把系统提供的图片副本也发出去。
          const clipboard = event.clipboardData
          if (!clipboard.files.length || clipboard.getData("text/plain").trim()) return
          event.preventDefault()
          event.stopPropagation()
          onPickFiles(Array.from(clipboard.files))
        }}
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
          <p role="status" className="mb-2 text-xs text-muted-foreground">
            {uiText("附件 {0}/{1} · 合计 {2}/{3}", [
              files.length,
              MAX_ATTACHMENT_COUNT,
              formatBytes(files.reduce((total, file) => total + file.size, 0)),
              formatBytes(MAX_TOTAL_ATTACHMENT_BYTES),
            ])}
          </p>
          <div className="flex flex-wrap gap-2">
            {files.map((file, index) => (
              <Badge
                key={`${file.name}-${file.size}-${index}`}
                variant="outline"
                className="h-8 gap-2 rounded-lg border-border/70 bg-muted/30 px-2 font-normal"
              >
                <Paperclip className="h-3.5 w-3.5" />
                <span className="max-w-48 truncate" title={file.name}>
                  {file.name}
                </span>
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
      {scheduleOpen !== null && (
        <React.Suspense fallback={null}>
          <ScheduleDialog
            open={scheduleOpen}
            onOpenChange={setScheduleOpen}
            onConfirm={(schedule) => {
              insertSchedule(schedule)
              setScheduleOpen(false)
            }}
          />
        </React.Suspense>
      )}
      <Dialog open={previewOpen} onOpenChange={(open) => !open && setPreviewHtml(null)}>
        <DialogContent className="w-[min(92vw,44rem)] max-w-none">
          <DialogHeader>
            <DialogTitle>{uiText("邮件预览")}</DialogTitle>
          </DialogHeader>
          {/* 预览必须走 iframe：引用进来的恶意邮件可以带 <style>，
              直接 innerHTML 会把样式作用到整个应用（伪装登录框）。 */}
          <div className="max-h-[60vh] overflow-y-auto rounded-lg border bg-background p-2">
            {previewHtml !== null && (
              <MailHtmlFrame
                bodyHtml={sanitizeComposerHtml(previewHtml + (quotedHtml || "")) || "<p></p>"}
                bodyText={stripHtml(previewHtml)}
                minHeight={240}
              />
            )}
          </div>
        </DialogContent>
      </Dialog>
    </div>
  )
})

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
          ? "border-brand/30 bg-brand-soft text-brand shadow-[var(--control-shadow)] hover:bg-brand-soft/80 hover:text-brand"
          : "border-transparent hover:border-border hover:bg-accent hover:text-foreground hover:shadow-[var(--control-shadow)]"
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
