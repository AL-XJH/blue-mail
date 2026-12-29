import { registerHooks } from "node:module"
import { after, test } from "node:test"
import assert from "node:assert/strict"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

globalThis.DOMParser = window.DOMParser
const { createMailBodyFinder } = await import("@/lib/mail-body-finder")
const { stripHtml } = await import("@/lib/mail-html-text")
const { MailHtmlFrame } = await import("@/components/mail-html-frame")
const { buildMailFrameSrcDoc } = await import("@/components/mail-frame-document")
const { quotedHtmlComposerValue, htmlContainsMeaningfulContent } =
  await import("@/components/mail-content")

test("reader and plain reply text omit embedded styles without changing formatted mail", () => {
  const style = "<style>.header { color: red }</style>"
  const html = "<p>你好<br>世界</p>" + style + "<p>正文</p>"
  assert.equal(stripHtml(html), "你好\n世界\n正文")
  assert.equal(htmlContainsMeaningfulContent("<div>" + style + "</div>"), false)
  const quote = quotedHtmlComposerValue("reply", html, "")
  assert.equal(quote.text, "\n\nreply\n\n> 你好\n> 世界\n> 正文")
  assert.ok(quote.html.includes(style))
})

test("frame documents enforce image and link policy before the load event", () => {
  const html =
    '<html><head><style>p {color: red}</style></head><body><a href="https://example.org">external</a><a href="#section">jump</a><a href="/local">local</a><a href="">empty</a><map><area href="mailto:test@example.org"></map><svg><a xlink:href="https://example.org/path">svg</a></svg></body></html>'
  for (const allowRemote of [false, true]) {
    const doc = new DOMParser().parseFromString(
      buildMailFrameSrcDoc(html, "", "zh-CN", {}, allowRemote),
      "text/html"
    )
    const policy = doc.head.firstElementChild
    assert.equal(policy.httpEquiv, "Content-Security-Policy")
    assert.equal(policy.content.includes("https:"), allowRemote)
    assert.ok(policy.content.includes("default-src 'none'"))
    const [external, jump, local, empty, area, svg] = doc.querySelectorAll("a,area")
    for (const link of [external, area, svg]) {
      assert.equal(link.getAttribute("target"), "_blank")
      assert.equal(link.getAttribute("rel"), "noopener noreferrer")
    }
    assert.equal(svg.getAttribute("href"), "https://example.org/path")
    assert.equal(svg.hasAttribute("xlink:href"), false)
    assert.equal(jump.getAttribute("href"), "#section")
    assert.equal(jump.hasAttribute("target"), false)
    for (const link of [local, empty]) assert.equal(link.hasAttribute("href"), false)
  }
})

test("remote filtering visits the message once and keeps local resources and links", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  client.setQueryData(["me"], { user: { id: "u" } })
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const remote = "https://example.invalid/pixel"
  const bodyHtml = `<html><head><style>p{background:url(${remote})}</style></head>
    <body background="${remote}"><p style="color:red;background:url(${remote})">Hello</p>
    <picture><source src="${remote}" srcset="cid:logo 1x, ${remote} 2x">
    <img src="cid:logo" srcset="data:image/png;base64,AA 1x, ${remote} 2x"></picture>
    <svg><image href="${remote}" xlink:href="${remote}"/><use href="${remote}"/>
    <filter><feImage xlink:href="${remote}"/></filter></svg>
    <input type="IMAGE" src="${remote}"><video poster="${remote}" src="${remote}">
    <track src="${remote}"></video><audio src="${remote}"></audio>
    <object data="${remote}"></object><iframe src="${remote}"></iframe><embed src="${remote}">
    <a href="https://example.org/">More</a></body></html>`
  const parse = DOMParser.prototype.parseFromString
  let original
  let scans
  let walks
  t.mock.method(DOMParser.prototype, "parseFromString", function (...args) {
    const doc = parse.apply(this, args)
    if (args[0] === bodyHtml && !original) {
      original = doc
      scans = t.mock.method(doc, "querySelectorAll")
      walks = t.mock.method(doc, "createTreeWalker")
    }
    return doc
  })
  await act(async () =>
    root.render(h(QueryClientProvider, { client }, h(MailHtmlFrame, { bodyHtml })))
  )
  const frame = document.querySelector("iframe")
  const blocked = new DOMParser().parseFromString(frame.srcdoc, "text/html")
  assert.equal(blocked.documentElement.outerHTML.includes(remote), false)
  assert.equal(blocked.querySelector("img").getAttribute("src"), "cid:logo")
  assert.equal(original.querySelector("img").getAttribute("srcset"), "data:image/png;base64,AA 1x")
  assert.equal(blocked.querySelector("source").getAttribute("srcset"), "cid:logo 1x")
  assert.equal(blocked.querySelector("a").getAttribute("href"), "https://example.org/")
  assert.ok(blocked.querySelector("p").getAttribute("style").includes("color:red"))
  // DOMPurify 会另行删除部分标签，核对进入净化器之前的整份文档。
  assert.equal(original.documentElement.outerHTML.includes(remote), false)
  assert.equal(scans.mock.callCount() + walks.mock.callCount(), 1)
  await click(button("显示远程图片"))
  assert.ok(frame.srcdoc.includes(remote))
})

test("collapsed details expose only the visible summary and separate surrounding paragraphs", (t) => {
  const frame = document.body.appendChild(document.createElement("iframe"))
  t.after(() => frame.remove())
  const doc = frame.contentDocument
  doc.body.innerHTML =
    'left<details>hidden<summary>Subject <b>line</b></summary>secret<summary>second</summary></details>right<p style="opacity:0">invisible</p>'
  const closed = createMailBodyFinder(doc)
  assert.equal(closed("subject line").ranges[0]?.toString(), "Subject line")
  for (const term of ["hidden", "secret", "second", "leftright", "invisible"]) {
    assert.equal(closed(term).ranges.length, 0, term)
  }
  doc.querySelector("details").open = true
  const expanded = createMailBodyFinder(doc)
  assert.equal(expanded("secret").ranges.length, 1)
  assert.equal(expanded("second").ranges.length, 1)
})

test("body find follows collapsed HTML spaces while retaining source offsets and preformatted text", (t) => {
  const frame = document.body.appendChild(document.createElement("iframe"))
  t.after(() => frame.remove())
  const doc = frame.contentDocument
  doc.body.innerHTML =
    '<p>   🔍 Team\n    <b> \t Blue</b>   Mail  today</p><pre>Team   Blue</pre><p style="white-space:pre-wrap">Team  Blue</p><p style="white-space:pre-line">Team\nBlue</p>'
  const find = createMailBodyFinder(doc)
  const hits = find("team blue").ranges
  assert.equal(hits.length, 1)
  assert.equal(hits[0].toString(), "Team\n     \t Blue")
  assert.equal(hits[0].startOffset, 6)
  assert.equal(hits[0].endContainer.parentNode.localName, "b")
  assert.equal(find("blue mail today").ranges[0]?.toString(), "Blue   Mail  today")
  assert.equal(find("today").ranges[0]?.toString(), "today")
  for (const term of ["Team   Blue", "Team  Blue", "Team\nBlue"]) {
    assert.deepEqual(
      find(term).ranges.map((range) => range.toString()),
      [term]
    )
  }
})

test("body find matches nonbreaking spaces from HTML and pasted terms without merging rendered gaps", (t) => {
  const frame = document.body.appendChild(document.createElement("iframe"))
  t.after(() => frame.remove())
  const doc = frame.contentDocument
  doc.body.innerHTML =
    "<p>Team&nbsp;<b>Blue</b> Mail</p><p>Team&nbsp;<b> Blue</b></p><pre>Team&#8239;Blue</pre>"
  const find = createMailBodyFinder(doc)
  const singleSpace = find("Team Blue").ranges
  assert.deepEqual(
    singleSpace.map((range) => range.toString()),
    ["Team\u00a0Blue", "Team\u202fBlue"]
  )
  assert.equal(singleSpace[0].startOffset, 0)
  assert.equal(singleSpace[0].endContainer.parentElement.localName, "b")
  assert.equal(find("Blue\u00a0Mail").ranges[0]?.toString(), "Blue Mail")
  assert.deepEqual(
    find("Team  Blue").ranges.map((range) => range.toString()),
    ["Team\u00a0 Blue"]
  )
})

test("body matches track DOM offsets across inline markup without matching metadata or joining blocks", (t) => {
  const frame = document.body.appendChild(document.createElement("iframe"))
  t.after(() => frame.remove())
  const doc = frame.contentDocument
  doc.body.innerHTML =
    '<p>İ🔍A<b>+<em>b</em></b>A+B</p><p>ab</p><p>cd<br>ef</p><style>.A+B{}</style><span hidden>A+B</span><div style="display:none">A+B</div><details><summary>quote</summary>A+B</details><a href="https://example.org/A+B">Link</a>'
  const before = doc.body.innerHTML
  const find = createMailBodyFinder(doc)
  const hits = find(" a+b ")
  assert.equal(hits.truncated, false)
  assert.deepEqual(
    hits.ranges.map((hit) => hit.toString()),
    ["A+b", "A+B"]
  )
  assert.equal(hits.ranges[0].startOffset, 3)
  assert.equal(hits.ranges[0].endContainer.parentElement.localName, "em")
  assert.equal(find("bc").ranges.length, 0)
  assert.equal(find("de").ranges.length, 0)
  assert.equal(find(".*").ranges.length, 0)
  assert.equal(doc.body.innerHTML, before)
  doc.querySelector("details").open = true
  assert.equal(createMailBodyFinder(doc)("A+B").ranges.length, 3)
  doc.body.textContent = "好".repeat(501)
  const many = createMailBodyFinder(doc)("好")
  assert.equal(many.ranges.length, 500)
  assert.equal(many.truncated, true)
})

test("reader find moves through visible text, refreshes after toggles and reload, and closes without changing srcDoc", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  client.setQueryData(["me"], { user: { id: "u" } })
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const bodyHtml =
    '<p>One <strong>ONE</strong></p><details><summary>History</summary>one</details><img src="https://example.invalid/mail.png">'
  const render = (findQuery, key) =>
    act(async () =>
      root.render(
        h(QueryClientProvider, { client }, h(MailHtmlFrame, { key, bodyHtml, findQuery }))
      )
    )
  await render(undefined, "preview")
  assert.ok(!button("查找正文"))
  await render("one", "message")
  const frame = document.querySelector("iframe")
  const doc = frame.contentDocument
  // jsdom 不自动解析 srcdoc。把真实净化后的文档装入同一 iframe。
  const source = frame.srcdoc
  doc.open()
  doc.write(source)
  doc.close()
  assert.ok(!frame.getAttribute("sandbox").split(" ").includes("allow-scripts"))
  assert.equal(doc.querySelector("img").hasAttribute("src"), false)
  assert.ok(doc.querySelector('meta[http-equiv="Content-Security-Policy"]'))
  const hook = registerHooks({
    resolve(specifier, context, next) {
      if (specifier === "@/components/mail-body-find") throw new Error("offline")
      return next(specifier, context)
    },
  })
  try {
    await click(button("查找正文"))
    assert.match(document.querySelector("[role=status]").textContent, /查找正文加载失败/)
    await click(button("关闭查找"))
    assert.equal(document.querySelector("iframe").contentDocument, doc)
  } finally {
    hook.deregister()
  }
  await click(button("查找正文"))
  const field = document.querySelector('input[aria-label="查找可见正文"]')
  const status = () => document.querySelector("[role=search] [role=status]").textContent
  const key = (key, options) =>
    act(async () => {
      field.dispatchEvent(new window.KeyboardEvent("keydown", { key, bubbles: true, ...options }))
    })
  assert.equal(field, document.activeElement)
  assert.equal(field.value, "one")
  assert.equal(status(), "1/2")
  assert.equal(doc.getSelection().toString(), "One")
  await key("Enter")
  assert.equal(doc.getSelection().toString(), "ONE")
  await key("Enter")
  assert.equal(status(), "1/2")
  await key("Enter", { shiftKey: true })
  assert.equal(status(), "2/2")
  await key("Escape", { isComposing: true })
  assert.equal(status(), "2/2")
  await act(async () => {
    const details = doc.querySelector("details")
    const toggled = new Promise((resolve) =>
      details.addEventListener("toggle", resolve, { once: true })
    )
    details.open = true
    await toggled
  })
  assert.equal(status(), "1/3")
  await input(field, "<test>")
  await key("Enter")
  assert.equal(status(), "无匹配")
  assert.ok(document.querySelector('[aria-label="下一处"]').disabled)
  assert.equal(doc.getSelection().rangeCount, 0)
  await input(field, "one")
  await key("Enter")
  await act(async () => {
    doc.body.textContent = "one"
    frame.dispatchEvent(new Event("load"))
  })
  assert.equal(status(), "1/1")
  assert.equal(frame.srcdoc, source)
  await key("Escape")
  assert.equal(doc.getSelection().rangeCount, 0)
  assert.ok(button("查找正文"))
  await click(button("查找正文"))
  await render("", "next")
  assert.ok(button("查找正文"))
  assert.ok(!field.isConnected)
})

after(() => window.close())

test("choosing a body search phrase supersedes a pending IME composition", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient()
  client.setQueryData(["me"], { user: { id: "u" } })
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  await act(async () =>
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(MailHtmlFrame, {
          bodyHtml: "<p>first second 候选</p>",
          findQuery: "first",
          findTerms: ["first", "second"],
        })
      )
    )
  )
  const frame = document.querySelector("iframe")
  const doc = frame.contentDocument
  doc.open()
  doc.write(frame.srcdoc)
  doc.close()
  await click(button("查找正文"))
  const field = document.querySelector('input[aria-label="查找可见正文"]')
  const composition = (type, data) =>
    field.dispatchEvent(new window.CompositionEvent(type, { bubbles: true, data }))

  await act(async () => composition("compositionstart", ""))
  await input(field, "候选")
  assert.equal(field.value, "候选")
  assert.equal(doc.getSelection().rangeCount, 0)
  const phrase = button("second")
  await click(phrase)
  assert.equal(field.value, "second")
  assert.equal(phrase.getAttribute("aria-current"), "true")

  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(field, "候选")
    composition("compositionend", "候选")
    field.dispatchEvent(
      new window.InputEvent("input", {
        bubbles: true,
        data: "候选",
        inputType: "insertFromComposition",
      })
    )
  })
  assert.equal(field.value, "second")
  assert.equal(phrase.getAttribute("aria-current"), "true")
  assert.equal(doc.getSelection().toString(), "second")

  await input(field, "first")
  await act(async () =>
    field.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  )
  assert.equal(doc.getSelection().toString(), "first")
})

test("body find expands only reader-folded original mail and reindexes after collapse and reload", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  client.setQueryData(["me"], { user: { id: "u" } })
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const history =
    '<blockquote><p>----- Original Message -----<br>From: sender@example.org<br>To: team@example.org<br>Date: 2026-01-02<br>Subject: reply</p><p>receipt<img src="https://example.invalid/tracker"></p></blockquote>'
  const bodyHtml =
    '<p>Reply</p><details class="mail-quoted-history" data-mail-quoted-history><summary>Other details</summary>receipt</details>' +
    history +
    history
  await act(async () =>
    root.render(
      h(QueryClientProvider, { client }, h(MailHtmlFrame, { findQuery: "receipt", bodyHtml }))
    )
  )
  const frame = document.querySelector("iframe")
  const doc = frame.contentDocument
  const source = frame.srcdoc
  doc.open()
  doc.write(source)
  doc.close()
  await click(button("查找正文"))
  const status = () => document.querySelector("[role=search] [role=status]").textContent
  const details = [...doc.querySelectorAll("details")]
  assert.equal(details.length, 3)
  assert.equal(status(), "无匹配")
  await click(button("展开原邮件查找"))
  assert.deepEqual(
    details.map((node) => node.open),
    [false, true, true]
  )
  assert.equal(status(), "1/2")
  assert.equal(doc.getSelection().toString(), "receipt")
  assert.equal(document.activeElement.value, "receipt")
  assert.equal(doc.querySelector("img[src]"), null)
  assert.equal(frame.srcdoc, source)
  await click(button("收起原邮件"))
  assert.equal(status(), "无匹配")
  assert.equal(doc.getSelection().rangeCount, 0)
  await act(async () => {
    doc.body.textContent = "receipt"
    frame.dispatchEvent(new Event("load"))
  })
  assert.equal(status(), "1/1")
  assert.equal(button("展开原邮件查找"), undefined)
})

test("UTF-8 reader keeps decoded text, body attributes, spacers and unmarked quotes intact", () => {
  const text = "مرحبا · こんにちは · 简体字 · café · 👋"
  const parse = (html, plain = "") =>
    new DOMParser().parseFromString(buildMailFrameSrcDoc(html, plain), "text/html")
  for (const encoding of ["GB18030", "Shift_JIS", "windows-1252"]) {
    const doc = parse(
      '<html lang="ar" dir="rtl"><head><meta charset="' +
        encoding +
        '"></head><body bgcolor="#ffeedd"><blockquote>' +
        text +
        '</blockquote><img width="20" height="40" src="cid:badge"></body></html>'
    )
    assert.equal(doc.querySelector("meta[charset]").getAttribute("charset"), "utf-8")
    assert.equal(doc.documentElement.dir, "rtl")
    assert.equal(doc.body.getAttribute("bgcolor"), "#ffeedd")
    assert.equal(doc.querySelector("body>blockquote").textContent, text)
    assert.equal(doc.querySelector("img").height, 40)
    assert.equal(doc.querySelector("img").hasAttribute("data-lq-fluid-image"), false)
  }
  const plain = parse("", text + " <b>plain</b>")
  assert.equal(plain.querySelector("pre").dir, "auto")
  assert.equal(plain.body.textContent, text + " <b>plain</b>")
})
