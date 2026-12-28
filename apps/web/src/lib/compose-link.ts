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
  const replacement = label.trim()
  const insert = editor.state.selection.empty && !editing
  return editor.commands.command(({ tr, chain }) => {
    const edit = chain()
    if (editing) edit.extendMarkRange("link")
    const replace = insert || (!!replacement && replacement !== selectedText)
    if (replace) {
      const text = replacement || href
      const start = tr.selection.from
      tr.insertText(text)
      edit.setTextSelection({ from: start, to: start + text.length })
    }
    edit.setLink(attrs)
    if (replace) edit.setTextSelection(tr.selection.to)
    // 混合选区中只要有一处可加链接，预检就会通过。替换后的落点可能在
    // 代码块里，命令失败时必须阻止外层事务提交已经发生的文本替换。
    const applied = edit.run()
    if (!applied) tr.setMeta("preventDispatch", true)
    return applied
  })
}
