import assert from "node:assert/strict"
import { test } from "node:test"
import { Editor } from "@tiptap/core"
import StarterKit from "@tiptap/starter-kit"
import { applyComposeLink } from "./compose-link"

const url = "https://example.org/path"
function createEditor() {
  return new Editor({
    element: null,
    extensions: [StarterKit],
    content: {
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text: "a label z" }] }],
    },
  })
}

test("replacing a selected label applies the link exactly to the replacement, including literal markup", (t) => {
  const editor = createEditor()
  t.after(() => editor.destroy())
  editor.commands.setTextSelection({ from: 3, to: 8 })
  assert.ok(applyComposeLink(editor, url, "<b>新😀</b>", "label", false))
  const paragraph = editor.state.doc.firstChild!
  assert.equal(paragraph.textContent, "a <b>新😀</b> z")
  assert.equal(paragraph.child(1).marks[0].attrs.href, url)
  assert.equal(paragraph.child(0).marks.length + paragraph.child(2).marks.length, 0)
  assert.ok(editor.state.selection.empty)
  assert.equal(editor.state.doc.textContent, "a <b>新😀</b> z")
})

test("editing from a cursor inside a link replaces its full label and keeps the surrounding text", (t) => {
  const editor = createEditor()
  t.after(() => editor.destroy())
  editor.commands.setTextSelection({ from: 3, to: 8 })
  assert.ok(applyComposeLink(editor, url, "label", "label", false))
  editor.commands.setTextSelection(5)
  assert.ok(applyComposeLink(editor, "https://example.com", "changed", "", true))
  assert.equal(editor.state.doc.textContent, "a changed z")
  assert.equal(editor.state.doc.firstChild!.child(1).marks[0].attrs.href, "https://example.com")
})

test("a rejected URL leaves the selection intact, and an empty label inserts the URL at the cursor", (t) => {
  const editor = createEditor()
  t.after(() => editor.destroy())
  editor.commands.setTextSelection({ from: 3, to: 8 })
  assert.equal(applyComposeLink(editor, "javascript:bad", "new", "label", false), false)
  assert.equal(editor.state.doc.textContent, "a label z")
  editor.commands.setTextSelection(3)
  assert.ok(applyComposeLink(editor, url, "", "", false))
  assert.equal(editor.state.doc.textContent, "a " + url + "label z")
  assert.equal(editor.state.doc.firstChild!.child(1).marks[0].attrs.href, url)
})

test("a failed replacement across a code block and a paragraph leaves the document and selection intact", (t) => {
  const editor = createEditor()
  t.after(() => editor.destroy())
  editor.commands.setContent({
    type: "doc",
    content: ["codeBlock", "paragraph"].map((type) => ({
      type,
      content: [{ type: "text", text: "first text" }],
    })),
  })
  editor.commands.setTextSelection({ from: 1, to: 14 })
  const { doc, selection } = editor.state
  assert.equal(applyComposeLink(editor, url, "click here", "first text f", false), false)
  assert.ok(editor.state.doc.eq(doc))
  assert.ok(editor.state.selection.eq(selection))
})
