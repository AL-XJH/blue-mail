import type { Editor } from "@tiptap/core"
import { useEditorState } from "@tiptap/react"
import { useMemo } from "react"
import {
  AlignCenter,
  AlignLeft,
  AlignRight,
  Bold,
  Check,
  ChevronDown,
  Code2,
  Eraser,
  Highlighter,
  IndentDecrease,
  IndentIncrease,
  Italic,
  List,
  ListOrdered,
  Minus,
  Quote,
  Strikethrough,
  Type,
  Underline,
} from "lucide-react"

import { activeToolClass, ToolbarButton } from "@/components/mail-composer-parts"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  composerFontOptions,
  composerFontSizeOptions,
  composerFontSizeValueByKey,
  composerHighlightColors,
  composerMenuItemClass,
  composerTextColors,
  fontLabel,
  fontSizeLabel,
  normalizeFontName,
  normalizeFontSize,
} from "@/lib/composer-helpers"
import { uiText } from "@/lib/language"
import { cn } from "@/lib/utils"

const defaultTextColor = "#111827"
const noHighlight = "transparent"

function useColorPreset(
  value: string,
  presets: typeof composerTextColors | typeof composerHighlightColors
) {
  return useMemo(() => {
    if (presets.some(([color]) => color === value)) return value

    // 粘贴和重开草稿会保留原始 CSS 写法。只比较浏览器序列化的颜色，不改写正文。
    const { style } = document.createElement("span")
    style.color = value
    const normalized = style.color
    if (!normalized) return undefined
    if (/^rgba\(\d+,\s*\d+,\s*\d+,\s*0\)$/.test(normalized)) return noHighlight
    return presets.find(([color]) => {
      style.color = color
      return style.color === normalized
    })?.[0]
  }, [value, presets])
}

// 面板挂载期间才订阅选区。一次读取供比较和渲染共用，避免重复遍历大选区。
function selectedFormat({ editor }: { editor: Editor }) {
  const style = editor.getAttributes("textStyle")
  const commands = editor.can()
  return {
    activeFont: normalizeFontName(style.fontFamily || ""),
    activeFontSize: normalizeFontSize(style.fontSize || "") || "3",
    activeColor: style.color || "",
    activeHighlight: style.backgroundColor || "",
    canLift: commands.liftListItem("listItem"),
    canSink: commands.sinkListItem("listItem"),
    bold: editor.isActive("bold"),
    italic: editor.isActive("italic"),
    underline: editor.isActive("underline"),
    strike: editor.isActive("strike"),
    bulletList: editor.isActive("bulletList"),
    orderedList: editor.isActive("orderedList"),
    left: editor.isActive({ textAlign: "left" }),
    center: editor.isActive({ textAlign: "center" }),
    right: editor.isActive({ textAlign: "right" }),
    blockquote: editor.isActive("blockquote"),
    codeBlock: editor.isActive("codeBlock"),
  }
}

export default function FormatToolbar({ editor }: { editor: Editor }) {
  const format = useEditorState({ editor, selector: selectedFormat })
  const { activeFont, activeFontSize, activeColor, activeHighlight } = format
  const textPreset = useColorPreset(activeColor || defaultTextColor, composerTextColors)
  const highlightPreset = useColorPreset(activeHighlight || noHighlight, composerHighlightColors)

  function applyFont(font: string) {
    editor.chain().focus().setFontFamily(font).run()
  }

  function applyFontSize(size: string) {
    const value = composerFontSizeValueByKey[size]
    if (value) editor.chain().focus().setFontSize(value).run()
  }

  return (
    <div className="grid min-h-12 shrink-0 gap-1 border-b bg-muted/45 px-3 py-2 min-[520px]:grid-cols-2 sm:px-6 lg:flex lg:gap-3">
      <div className="flex items-center gap-1">
        <ToolbarButton
          label={uiText("清除格式")}
          onClick={() => editor.chain().focus().unsetAllMarks().clearNodes().run()}
        >
          <Eraser className="h-4 w-4" />
        </ToolbarButton>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              type="button"
              variant="ghost"
              size="sm"
              className={cn(
                "h-8 w-28 justify-between px-2 font-normal",
                activeFont
                  ? activeToolClass
                  : "border-border bg-card text-foreground hover:border-brand/40 data-[state=open]:border-brand/50"
              )}
              onMouseDown={(event) => event.preventDefault()}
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
                "h-8 w-20 justify-between px-2 font-normal",
                activeFontSize !== "3"
                  ? activeToolClass
                  : "border-border bg-card text-foreground hover:border-brand/40 data-[state=open]:border-brand/50"
              )}
              onMouseDown={(event) => event.preventDefault()}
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
      </div>
      <div className="flex items-center gap-1 lg:border-l lg:pl-3">
        <ToolbarButton
          label={uiText("加粗")}
          active={format.bold}
          onClick={() => editor.chain().focus().toggleBold().run()}
        >
          <Bold className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("斜体")}
          active={format.italic}
          onClick={() => editor.chain().focus().toggleItalic().run()}
        >
          <Italic className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("下划线")}
          active={format.underline}
          onClick={() => editor.chain().focus().toggleUnderline().run()}
        >
          <Underline className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("删除线")}
          active={format.strike}
          onClick={() => editor.chain().focus().toggleStrike().run()}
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
                "relative size-8 data-[state=open]:border-brand/40 data-[state=open]:bg-brand-soft",
                activeColor
                  ? activeToolClass
                  : "border-transparent text-muted-foreground hover:border-border hover:bg-accent hover:text-foreground hover:shadow-[var(--control-shadow)]"
              )}
              title={uiText("文字颜色")}
              aria-label={uiText("文字颜色")}
              onMouseDown={(event) => event.preventDefault()}
            >
              <Type className="size-4" />
              {activeColor && (
                <span
                  aria-hidden="true"
                  className="absolute bottom-0.5 h-1 w-4 rounded-sm ring-1 ring-foreground/15"
                  style={{ backgroundColor: activeColor }}
                />
              )}
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start" className="w-36">
            {composerTextColors.map(([color, label]) => (
              <DropdownMenuItem
                key={color}
                className={composerMenuItemClass}
                onSelect={() =>
                  color === defaultTextColor
                    ? editor.chain().focus().unsetColor().run()
                    : editor.chain().focus().setColor(color).run()
                }
              >
                <Check
                  className={cn("h-4 w-4", textPreset === color ? "opacity-100" : "opacity-0")}
                />
                <span
                  className="size-4 rounded-sm border border-foreground/20"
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
                "relative size-8 data-[state=open]:border-brand/40 data-[state=open]:bg-brand-soft",
                activeHighlight
                  ? activeToolClass
                  : "border-transparent text-muted-foreground hover:border-border hover:bg-accent hover:text-foreground hover:shadow-[var(--control-shadow)]"
              )}
              title={uiText("高亮")}
              aria-label={uiText("高亮")}
              onMouseDown={(event) => event.preventDefault()}
            >
              <Highlighter className="size-4" />
              {activeHighlight && (
                <span
                  aria-hidden="true"
                  className="absolute bottom-0.5 h-1 w-4 rounded-sm ring-1 ring-foreground/15"
                  style={{ backgroundColor: activeHighlight }}
                />
              )}
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start">
            {composerHighlightColors.map(([color, label]) => (
              <DropdownMenuItem
                key={color}
                className={composerMenuItemClass}
                onSelect={() =>
                  color === noHighlight
                    ? editor.chain().focus().unsetBackgroundColor().run()
                    : editor.chain().focus().setBackgroundColor(color).run()
                }
              >
                <Check
                  className={cn("h-4 w-4", highlightPreset === color ? "opacity-100" : "opacity-0")}
                />
                <span
                  className="size-4 rounded-sm border border-foreground/20"
                  style={{ backgroundColor: color }}
                />
                {uiText(label)}
              </DropdownMenuItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      <div className="flex items-center gap-1 lg:border-l lg:pl-3">
        <ToolbarButton
          label={uiText("无序列表")}
          active={format.bulletList}
          onClick={() => editor.chain().focus().toggleBulletList().run()}
        >
          <List className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("有序列表")}
          active={format.orderedList}
          onClick={() => editor.chain().focus().toggleOrderedList().run()}
        >
          <ListOrdered className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("减少缩进")}
          disabled={!format.canLift}
          onClick={() => editor.chain().focus().liftListItem("listItem").run()}
        >
          <IndentDecrease className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("增加缩进")}
          disabled={!format.canSink}
          onClick={() => editor.chain().focus().sinkListItem("listItem").run()}
        >
          <IndentIncrease className="h-4 w-4" />
        </ToolbarButton>
      </div>
      <div className="flex items-center gap-1 lg:border-l lg:pl-3">
        <ToolbarButton
          label={uiText("左对齐")}
          active={format.left}
          onClick={() => editor.chain().focus().setTextAlign("left").run()}
        >
          <AlignLeft className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("居中")}
          active={format.center}
          onClick={() => editor.chain().focus().setTextAlign("center").run()}
        >
          <AlignCenter className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("右对齐")}
          active={format.right}
          onClick={() => editor.chain().focus().setTextAlign("right").run()}
        >
          <AlignRight className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("引用")}
          active={format.blockquote}
          onClick={() => editor.chain().focus().toggleBlockquote().run()}
        >
          <Quote className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("代码块")}
          active={format.codeBlock}
          onClick={() => editor.chain().focus().toggleCodeBlock().run()}
        >
          <Code2 className="h-4 w-4" />
        </ToolbarButton>
        <ToolbarButton
          label={uiText("分隔线")}
          onClick={() => editor.chain().focus().setHorizontalRule().run()}
        >
          <Minus className="h-4 w-4" />
        </ToolbarButton>
      </div>
    </div>
  )
}
