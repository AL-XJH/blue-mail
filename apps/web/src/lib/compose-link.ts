import type { Editor } from "@tiptap/core"
import "@tiptap/extension-link"

// 替换文字后光标已经折叠，直接 setLink 只会链接下一次键入的内容。
// 在同一次事务中选中新文字再设置链接，保留扩展的 URL 校验和撤销边界。
export function applyComposeLink(
  editor: Editor,
  href: string,
  label: string,
  selectedText: string,
  editing: boolean
) {
  const attrs = { href, target: "_blank", rel: "noopener noreferrer" }
  if (!href || !editor.can().setLink(attrs)) return false
  const chain = editor.chain()
  if (editing) chain.extendMarkRange("link")
  const replacement = label.trim()
  const insert = editor.state.selection.empty && !editing
  if (!insert && (!replacement || replacement === selectedText)) return chain.setLink(attrs).run()
  const text = replacement || href
  return chain
    .command(({ tr, commands }) => {
      const start = tr.selection.from
      tr.insertText(text)
      return commands.setTextSelection({ from: start, to: start + text.length })
    })
    .setLink(attrs)
    .command(({ tr, commands }) => commands.setTextSelection(tr.selection.to))
    .run()
}
