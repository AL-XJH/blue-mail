import type { Editor } from "@tiptap/core"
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

import { ToolbarButton } from "@/components/mail-composer-parts"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Separator } from "@/components/ui/separator"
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

export default function FormatToolbar({ editor }: { editor: Editor | null }) {
  const textStyleAttributes = editor?.getAttributes("textStyle") as
    { fontFamily?: string; fontSize?: string; color?: string; backgroundColor?: string } | undefined
  const activeFont = normalizeFontName(textStyleAttributes?.fontFamily || "")
  const activeFontSize = normalizeFontSize(textStyleAttributes?.fontSize || "") || "3"
  const activeColor = textStyleAttributes?.color || ""
  const activeHighlight = textStyleAttributes?.backgroundColor || ""

  function applyFont(font: string) {
    editor?.chain().focus().setFontFamily(font).run()
  }

  function applyFontSize(size: string) {
    const value = composerFontSizeValueByKey[size]
    if (value) editor?.chain().focus().setFontSize(value).run()
  }

  return (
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
  )
}
