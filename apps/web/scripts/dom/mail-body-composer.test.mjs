import { test } from "node:test"
import { registerHooks } from "node:module"
import assert from "node:assert/strict"
import { button, click } from "./setup.mjs"
import { act, createElement } from "react"
import { createRoot } from "react-dom/client"

for (const key of [
  "DOMParser",
  "HTMLImageElement",
  "HTMLTextAreaElement",
  "HTMLDivElement",
  "HTMLAnchorElement",
  "KeyboardEvent",
  "MouseEvent",
  "Range",
])
  globalThis[key] = window[key]
globalThis.ClipboardEvent = window.ClipboardEvent || window.Event
Range.prototype.getClientRects = () => []
Range.prototype.getBoundingClientRect = () => new DOMRect()
const { MailBodyComposer } = await import("@/components/mail-body-composer")

async function mountComposer(t, overrides = {}) {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
  })
  const props = {
    defaultValue: "original",
    files: [],
    missingAttachments: [],
    signatureText: "",
    maxAttachmentText: "25 MB",
    onChange() {},
    onPickFiles() {},
    onRemoveFile() {},
    onUndoFileRemoval() {},
    ...overrides,
  }
  await act(async () => root.render(createElement(MailBodyComposer, props)))
  const node = document.querySelector(".ProseMirror")
  const editor = node.editor
  const transfer = (html, text) => ({
    files: [],
    types: ["text/plain", "text/html"],
    getData: (type) => (type === "text/html" ? html : type === "text/plain" ? text : ""),
  })
  function paste(html, text = "") {
    return act(async () => {
      const event = new Event("paste", { bubbles: true, cancelable: true })
      Object.defineProperty(event, "clipboardData", { value: transfer(html, text) })
      node.dispatchEvent(event)
    })
  }
  function drop(html) {
    return act(async () => {
      t.mock.method(editor.view, "posAtCoords", () => ({ pos: 1, inside: 0 }))
      const event = new MouseEvent("drop", { bubbles: true, cancelable: true })
      Object.defineProperty(event, "dataTransfer", { value: transfer(html, "") })
      node.dispatchEvent(event)
    })
  }
  return {
    editor,
    paste,
    drop,
    rerender: (next) =>
      act(async () => root.render(createElement(MailBodyComposer, { ...props, ...next }))),
  }
}

const remote = '<img src="https://images.example.org/pixel.png">'

test("filtered paste keeps the selection or inserts the clipboard text fallback", async (t) => {
  const { editor, paste } = await mountComposer(t)
  await act(async () => {
    editor.commands.selectAll()
  })
  await paste(remote)
  assert.equal(editor.getText(), "original")
  await paste("<p>" + remote + "</p>", "<fallback>")
  assert.equal(editor.getText(), "<fallback>")
  assert.equal(editor.getHTML().includes("<img"), false)
})

test("external HTML drops filter remote images and retain formatted text", async (t) => {
  const { editor, drop } = await mountComposer(t)
  await drop("<strong>note</strong>" + remote)
  assert.equal(editor.getHTML().includes("<img"), false)
  assert.ok(editor.getHTML().includes("<strong>note</strong>"))
})

test("rich paste keeps supported images, formatting and literal plain text", async (t) => {
  const { editor, paste } = await mountComposer(t)
  await act(async () => {
    editor.commands.selectAll()
  })
  await paste(
    "<b>note</b>" + remote + '<img src="cid:photo" srcset="https://images.example.org/2x.png 2x">',
    "alternate"
  )
  const html = editor.getHTML()
  assert.ok(html.includes("<strong>note</strong>"))
  assert.ok(html.includes('src="cid:photo"'))
  assert.equal(html.includes("images.example.org"), false)
  await act(async () => {
    editor.commands.selectAll()
  })
  await paste("", "a <b> b")
  assert.equal(editor.getText(), "a <b> b")
})

test("schedule cards keep visible details in plain text and when draft data attributes are removed", async (t) => {
  const { editor } = await mountComposer(t)
  const attrs = {
    title: "Meet <team> & plan",
    time: "2030-01-10 15:00",
    duration: "1小时",
    reminder: "准时",
    repeat: "每周",
    location: "",
    description: "Room A & B",
  }
  await act(async () => {
    editor.commands.insertContent({ type: "scheduleCard", attrs })
  })
  const html = editor.getHTML()
  const text = editor.getText()
  assert.ok(text.includes("original"))
  for (const value of Object.values(attrs)) assert.ok(text.includes(value), value)
  const doc = new DOMParser().parseFromString(html, "text/html")
  const card = doc.querySelector("[data-schedule-card]")
  card.removeAttribute("data-schedule-card")
  card.setAttribute("title", "tooltip")
  for (const saved of [html, doc.body.innerHTML]) {
    await act(async () => {
      editor.commands.setContent(saved)
    })
    const node = editor.getJSON().content.find((node) => node.type === "scheduleCard")
    assert.deepEqual({ ...node.attrs }, attrs)
    assert.equal(editor.getText(), text)
  }
})

test("undo after an automatic sender change cannot resurrect the old default signature", async (t) => {
  const { editor, rerender } = await mountComposer(t)
  await rerender({ defaultValue: "\n\n-- \nWork signature" })
  await rerender({ defaultValue: "\n\n-- \nPersonal signature" })
  const initial = editor.getText()
  assert.ok(initial.includes("Personal signature"))
  assert.equal(editor.can().undo(), false)
  await act(async () => {
    editor.commands.insertContent("message")
  })
  assert.equal(editor.can().undo(), true)
  await act(async () => {
    editor.commands.undo()
  })
  assert.equal(editor.getText(), initial)
  await act(async () => {
    editor.commands.clearContent()
  })
  await rerender({ defaultValue: "late signature" })
  assert.equal(editor.getText(), "")
})

test("plain-text paste keeps consecutive blank lines and indentation", async (t) => {
  const { editor, paste } = await mountComposer(t)
  await act(async () => {
    editor.commands.selectAll()
  })
  await paste("", "first\r\n\r\n\r\n  second")
  assert.equal(editor.getText({ blockSeparator: "\n" }), "first\n\n\n  second")
})

const spacedText = "first\n\n\n  second   <tag>\n\tthird"
test("plain-text prefill and late defaults preserve blank lines and indentation as literal text", async (t) => {
  const { editor, rerender } = await mountComposer(t, {
    defaultValue: spacedText.replaceAll("\n", "\r\n"),
  })
  assert.equal(editor.getText({ blockSeparator: "\n" }), spacedText)
  await rerender({ defaultValue: "new\n" + spacedText })
  assert.equal(editor.getText({ blockSeparator: "\n" }), "new\n" + spacedText)
  assert.equal(editor.can().undo(), false)
})

test("draft HTML retains pasted indentation after reopening and editing", async (t) => {
  const html = "<p>first</p><p></p><p></p><p>  second   &lt;tag&gt;</p><p>\tthird</p>"
  const { editor } = await mountComposer(t, { initialDraftBody: { text: spacedText, html } })
  await act(async () => {
    editor.commands.setTextSelection(editor.state.doc.content.size - 1)
    editor.commands.insertContent("!")
  })
  assert.equal(editor.getText({ blockSeparator: "\n" }), spacedText + "!")
})

test("selection updates formatting without revisiting attachments and history follows edits", async (t) => {
  let nameReads = 0
  const file = {
    get name() {
      nameReads++
      return "sample.txt"
    },
    size: 3,
  }
  const { editor } = await mountComposer(t, {
    initialDraftBody: { text: "bold plain", html: "<p><strong>bold</strong> plain</p>" },
    files: [file],
  })
  const control = (label) => document.querySelector('button[aria-label="' + label + '"]')
  const select = (position) =>
    act(async () => {
      editor.commands.setTextSelection(position)
    })
  assert.ok(control("撤销").disabled && control("重做").disabled)
  await act(async () => control("格式").click())
  await select(8)
  assert.ok(nameReads > 0)
  nameReads = 0
  await select(2)
  assert.equal(control("加粗").getAttribute("aria-pressed"), "true")
  await select(9)
  assert.equal(control("加粗").getAttribute("aria-pressed"), null)
  assert.equal(nameReads, 0)
  await act(async () => control("格式").click())
  await select(2)
  await act(async () => control("格式").click())
  assert.equal(control("加粗").getAttribute("aria-pressed"), "true")
  await act(async () => {
    editor.commands.insertContent("x")
  })
  assert.equal(control("撤销").disabled, false)
  await act(async () => {
    editor.commands.undo()
  })
  assert.equal(control("撤销").disabled, true)
  assert.equal(control("重做").disabled, false)
  await act(async () => {
    editor.commands.redo()
  })
  assert.equal(control("重做").disabled, true)
})

test("composer previews exactly the selected local file without fetching or editing", async (t) => {
  const fetch = t.mock.method(globalThis, "fetch", async () => {
    throw new Error("unexpected request")
  })
  const edit = t.mock.fn()
  const files = ["first", "other"].map((text) => new File([text], "notes.txt"))
  const { rerender } = await mountComposer(t, { files, onUserEdit: edit })
  const controls = () => document.querySelectorAll('button[aria-label="预览附件 notes.txt"]')
  assert.equal(document.querySelector("pre"), null)
  await click(controls()[1])
  assert.equal(document.querySelector("pre").textContent, "other")
  assert.ok(document.querySelector("input[type=search]"))
  assert.equal(document.querySelector("a[download]"), null)
  await click(button("关闭"))
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
  assert.ok(document.activeElement === controls()[1])
  await click(controls()[0])
  assert.equal(document.querySelector("pre").textContent, "first")
  await rerender({ files: [files[1]] })
  assert.equal(document.querySelector('[role="dialog"]'), null)
  await rerender({ files })
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.equal(fetch.mock.callCount(), 0)
  assert.equal(edit.mock.callCount(), 0)
})

test("local preview navigation distinguishes namesakes, releases images and ignores keys in search", async (t) => {
  const fetch = t.mock.method(globalThis, "fetch", async () => assert.fail())
  const revoke = t.mock.method(URL, "revokeObjectURL")
  const edit = t.mock.fn()
  const files = [
    new File(["first"], "same.txt"),
    new File(["icon"], "icon.svg", { type: "image/svg+xml" }),
    new File(["third"], "same.txt"),
    new File(["photo"], "photo.jpg"),
  ]
  const { rerender } = await mountComposer(t, { files, onUserEdit: edit })
  await click(button("same.txt"))
  const next = document.querySelector('[aria-label="下一个附件"]')
  const right = (target, options = {}) => act(async () => {
    target.dispatchEvent(new KeyboardEvent("keydown", {
      key: "ArrowRight", bubbles: true, cancelable: true, ...options,
    }))
  })
  await right(document.querySelector("input[type=search]"))
  await right(next, { keyCode: 229 })
  await right(next, { altKey: true })
  assert.equal(document.querySelector("pre").textContent, "first")
  await right(button("自动换行"))
  assert.ok(document.activeElement === next)
  assert.equal(document.querySelector("pre").textContent, "third")
  await click(next)
  const url = document.querySelector('img[alt="photo.jpg"]').src
  await click(document.querySelector('[aria-label="上一个附件"]'))
  assert.deepEqual(revoke.mock.calls.map((call) => call.arguments[0]), [url])
  assert.equal(document.querySelector("pre").textContent, "third")
  assert.equal(document.querySelector("a[download]"), null)
  await rerender({ files: files.with(2, new File(["other"], "same.txt")) })
  assert.equal(document.querySelector('[role="dialog"]'), null)
  await rerender({ files })
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.equal(fetch.mock.callCount(), 0)
  assert.equal(edit.mock.callCount(), 0)
})

test("composer applies preview limits, rejects invalid PDFs and revokes local image URLs", async (t) => {
  const revoke = t.mock.method(URL, "revokeObjectURL")
  const create = t.mock.method(URL, "createObjectURL")
  await mountComposer(t, {
    files: [
      new File(["html"], "page.png", { type: "text/html" }),
      new File(["svg"], "icon.svg", { type: "image/svg+xml" }),
      new File([new Uint8Array(1024 * 1024 + 1)], "large.txt"),
      new File(["bad"], "file.pdf"),
      new File(["photo"], "photo.jpg", { type: "application/octet-stream" }),
    ],
  })
  assert.equal(document.querySelectorAll('button[aria-label^="预览附件"]').length, 2)
  await click(button("file.pdf"))
  assert.ok(document.querySelector('[role="alert"]'))
  assert.equal(document.querySelector("iframe"), null)
  assert.equal(create.mock.callCount(), 0)
  await click(button("关闭"))
  await click(button("photo.jpg"))
  assert.equal(create.mock.calls[0].arguments[0].type, "image/jpeg")
  const url = document.querySelector('img[alt="photo.jpg"]').src
  await click(button("关闭"))
  assert.deepEqual(
    revoke.mock.calls.map((call) => call.arguments[0]),
    [url]
  )
})

test("draft reload keeps an authored blockquote in place alongside a read-only reply", async (t) => {
  const { prepareDraftBody } = await import("@/lib/compose-draft-body")
  const { editor } = await mountComposer(t)
  await act(async () => {
    editor.commands.setContent("<p>before</p><p>selected</p><p>after</p>")
    editor.commands.setTextSelection(10)
    editor.commands.toggleBlockquote()
  })
  const authored = editor.getHTML()
  assert.ok(authored.includes("<blockquote"))
  const reply =
    "<blockquote><p>--- Original Message ---</p><blockquote>nested</blockquote></blockquote>"
  for (const original of ["", reply]) {
    const draft = prepareDraftBody(authored + original)
    assert.equal(draft.quotedHtml, original)
    assert.deepEqual(draft.body.text.split(/\s+/), ["before", "selected", "after"])
    await act(async () => editor.commands.setContent(draft.body.html))
    assert.equal(editor.getHTML(), authored)
    assert.equal(editor.getJSON().content[1].type, "blockquote")
  }
  const forwarded = prepareDraftBody("<p>reply</p><blockquote>" + authored + "</blockquote>")
  assert.equal(forwarded.body.text, "reply")
  assert.ok(forwarded.quotedHtml.includes(authored))
})

test("undo after a non-previewable namesake cannot reopen a dismissed local preview", async (t) => {
  const original = new File(["first"], "notes.txt", { type: "text/plain" })
  const other = new File(["other"], "notes.txt", { type: "text/html" })
  const { rerender } = await mountComposer(t, { files: [original, other] })
  await click(button("notes.txt"))
  assert.equal(document.querySelector("pre").textContent, "first")
  await rerender({ files: [other] })
  assert.equal(document.querySelectorAll('[role="dialog"]').length, 0)
  assert.equal(button("notes.txt"), undefined)
  await rerender({ files: [original, other] })
  assert.equal(document.querySelectorAll('[role="dialog"]').length, 0)
  assert.equal(button("notes.txt").getAttribute("aria-expanded"), "false")
  await click(button("notes.txt"))
  assert.equal(document.querySelector("pre").textContent, "first")
})

test("format toggles leave all attachment rows untouched and removal uses the current list", async (t) => {
  let reads = 0
  const files = Array.from({ length: 20 }, (_, i) => ({
    get name() {
      reads++
      return i + ".txt"
    },
    size: i + 1,
    type: "text/plain",
  }))
  const { rerender } = await mountComposer(t, { files })
  assert.ok(button("19.txt"))
  const format = document.querySelector('[aria-label="格式"]')
  reads = 0
  await click(format)
  await click(format)
  assert.equal(reads, 0)
  const remove = t.mock.fn()
  await rerender({ files: files.slice(1), onRemoveFile: remove })
  assert.equal(button("0.txt"), undefined)
  await click(document.querySelector('[aria-label="移除附件 19.txt"]'))
  assert.deepEqual(remove.mock.calls[0].arguments, [18])
})

async function editTemplate(value) {
  const area = document.getElementById("compose-template-text")
  await act(async () => {
    Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, "value").set.call(
      area,
      value
    )
    area.dispatchEvent(new Event("input", { bubbles: true }))
  })
}

test("template import failure keeps the editor and selection intact for retry", async (t) => {
  let loads = 0
  const hook = registerHooks({
    resolve(specifier, context, next) {
      if (specifier === "@/lib/compose-template-dialog" && ++loads === 1)
        throw new Error("template chunk unavailable")
      return next(specifier, context)
    },
  })
  t.after(() => hook.deregister())
  const { editor } = await mountComposer(t)
  await act(async () => editor.commands.insertContentAt(9, " note"))
  await act(async () => editor.commands.setTextSelection({ from: 10, to: 14 }))
  assert.equal(loads, 0)
  const trigger = document.querySelector('[aria-label="模板"]')
  await click(trigger)
  assert.match(document.querySelector('[role="alert"]').textContent, /模板加载失败/)
  assert.equal(editor.getText(), "original note")
  await click(button("重试"))
  assert.equal(loads, 2)
  await click(document.querySelector('[aria-label="会议纪要"]'))
  await editTemplate("recovered")
  await click(button("替换选中文本"))
  assert.equal(editor.getText(), "original recovered")
  await act(async () => editor.commands.undo())
  assert.equal(editor.getText(), "original note")
})

test("template edits survive IME cancellation and accidental dismissals until explicitly discarded", async (t) => {
  const edits = t.mock.fn()
  const { editor } = await mountComposer(t, { onUserEdit: edits })
  await click(document.querySelector('[aria-label="模板"]'))
  await click(document.querySelector('[aria-label="确认收悉"]'))
  const area = document.getElementById("compose-template-text")
  const original = area.value
  const escape = (options = {}) => act(async () => {
    area.dispatchEvent(new KeyboardEvent("keydown", {
      key: "Escape", bubbles: true, cancelable: true, ...options,
    }))
  })
  await escape({ isComposing: true })
  await escape({ keyCode: 229 })
  assert.ok(area.isConnected)
  await editTemplate("work in progress")
  await escape()
  assert.ok(button("放弃修改"))
  await click(button("继续编辑"))
  assert.equal(area.value, "work in progress")
  assert.ok(document.activeElement === area)
  await click(button("还原模板"))
  await click(button("确认还原"))
  assert.equal(area.value, original)
  await editTemplate("temporary")
  await editTemplate(original)
  await click(button("返回列表"))
  assert.ok(!area.isConnected)
  await click(document.querySelector('[aria-label="跟进进度"]'))
  await editTemplate("")
  await click(button("关闭"))
  await click(button("放弃修改"))
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.equal(editor.getText(), "original")
  assert.equal(edits.mock.callCount(), 0)
})

test("a reviewed template replaces only the original selection as literal text and undoes separately", async (t) => {
  const edits = t.mock.fn()
  const { editor } = await mountComposer(t, { defaultValue: "before old after", onUserEdit: edits })
  await act(async () => editor.commands.setTextSelection({ from: 8, to: 11 }))
  await click(document.querySelector('[aria-label="模板"]'))
  await click(document.querySelector('[aria-label="会议纪要"]'))
  assert.ok(document.getElementById("compose-template-text").value.includes("讨论要点"))
  await editTemplate("   ")
  assert.equal(button("替换选中文本").disabled, true)
  await editTemplate("<img src=x>\n\n  next")
  assert.equal(edits.mock.callCount(), 0)
  await click(button("替换选中文本"))
  assert.equal(editor.getText({ blockSeparator: "\n" }), "before <img src=x>\n\n  next after")
  assert.equal(document.querySelector(".ProseMirror img"), null)
  assert.equal(edits.mock.callCount(), 1)
  await act(async () => editor.commands.undo())
  assert.equal(editor.getText(), "before old after")
})

test("late defaults invalidate a template selection instead of overwriting the new body", async (t) => {
  const { editor, rerender } = await mountComposer(t)
  await click(document.querySelector('[aria-label="模板"]'))
  await click(document.querySelector('[aria-label="确认收悉"]'))
  await click(button("返回列表"))
  await click(document.querySelector('[aria-label="跟进进度"]'))
  await rerender({ defaultValue: "late signature" })
  await click(button("插入正文"))
  assert.equal(editor.getText(), "late signature")
  assert.ok(document.querySelector('[role="alert"]').textContent.includes("重新选择插入位置"))
})

test("templates inserted within a link keep surrounding links separate and undo independently of typing", async (t) => {
  const { editor } = await mountComposer(t)
  await act(async () => editor.commands.setContent('<p><a href="https://example.org">AB</a></p>'))
  await act(async () => editor.commands.setTextSelection(2))
  await click(document.querySelector('[aria-label="模板"]'))
  await click(document.querySelector('[aria-label="确认收悉"]'))
  await editTemplate("plain")
  await click(button("插入正文"))
  assert.equal(editor.getText(), "AplainB")
  const links = [...document.querySelectorAll(".ProseMirror a")]
  assert.deepEqual(
    links.map((link) => link.textContent),
    ["A", "B"]
  )
  await act(async () => editor.commands.insertContent("!"))
  await act(async () => editor.commands.undo())
  assert.equal(editor.getText(), "AplainB")
  await act(async () => editor.commands.undo())
  assert.equal(editor.getText(), "AB")
})

test("toolbar changes and attachment updates leave the editor configuration intact", async (t) => {
  const { editor, rerender } = await mountComposer(t)
  const configure = t.mock.method(editor, "setOptions")
  const updated = t.mock.fn()
  const edit = t.mock.fn()
  const format = document.querySelector('[aria-label="格式"]')
  await click(format)
  await click(format)
  await rerender({
    files: [new File(["content"], "new.txt")],
    onChange: updated,
    onUserEdit: edit,
  })
  assert.equal(configure.mock.callCount(), 0)
  assert.equal(document.querySelector(".ProseMirror").editor, editor)
  await act(async () => editor.commands.insertContent("test"))
  assert.equal(edit.mock.callCount(), 1)
  assert.equal(updated.mock.calls.at(-1).arguments[0].text, "testoriginal")
})
