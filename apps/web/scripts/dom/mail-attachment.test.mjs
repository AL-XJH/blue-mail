import assert from "node:assert/strict"
import { test } from "node:test"
import { button, click, input } from "./setup.mjs"
import { act, createElement } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient } from "@tanstack/react-query"

const { startAuthSession } = await import("@/lib/auth-session")
const { MessageAttachments } = await import("@/components/mail-attachment")

async function mount(t, contentType = "text/plain") {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(async () => root.unmount()))
  const attachments = Array.from({ length: 10 }, (_, i) => ({
    messageId: "mail",
    id: "file" + i,
    filename: "notes" + i + ".txt",
    sizeBytes: 5,
    contentType,
  }))
  const render = (allowed, id = "mail", externalAccountId) =>
    act(async () =>
      root.render(
        createElement(MessageAttachments, {
          id,
          externalAccountId,
          attachments: attachments.map((item) => ({ ...item, messageId: id })),
          storedLocally: true,
          allowed,
        })
      )
    )
  await render(true)
  return render
}

function response(body) {
  return new Response(body, { headers: { "Content-Disposition": "attachment" } })
}

const step = (direction) => document.querySelector('button[aria-label="' + direction + '一个附件"]')

test("preview navigation follows the filtered list, skips unsupported files and aborts stale downloads", async (t) => {
  const gate = Promise.withResolvers()
  const fetch = t.mock.method(globalThis, "fetch", async (href) => {
    if (href.endsWith("/b")) return gate.promise
    return response(href.endsWith("/a") ? "first" : "third")
  })
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(async () => root.unmount()))
  const attachments = [
    ["a", "memo-a.txt"], ["other", "other.txt"], ["large", "memo-big.txt", 2 ** 21],
    ["zip", "memo.zip"], ["b", "memo-b.txt"], ["c", "memo-c.txt"],
  ].map(([id, filename, sizeBytes = 5]) => ({
    id, filename, messageId: "mail", sizeBytes, contentType: "application/octet-stream",
  }))
  const render = (items) => act(async () => root.render(createElement(MessageAttachments, {
    id: "mail", attachments: items, storedLocally: true, allowed: true,
  })))
  await render(attachments)
  await input(document.querySelector('[role="searchbox"]'), "memo")
  const trigger = button("预览")
  await click(trigger)
  const dialog = () => document.querySelector('[role="dialog"]')
  const initial = dialog()
  assert.equal(fetch.mock.callCount(), 1)
  assert.ok(initial.textContent.includes("1 / 3"))
  await click(step("下"))
  assert.ok(dialog() === initial)
  assert.equal(dialog().querySelector("pre"), null)
  assert.match(dialog().textContent, /memo-b.txt/)
  await click(step("下"))
  assert.ok(fetch.mock.calls[1].arguments[1].signal.aborted)
  await act(async () => gate.resolve(response("stale")))
  assert.equal(dialog().querySelector("pre").textContent, "third")
  assert.equal(dialog().querySelector("a[download]").download, "memo-c.txt")
  assert.equal(dialog().querySelector("a[download]").pathname, "/api/mail/attachments/c")
  assert.deepEqual(fetch.mock.calls.map((call) => call.arguments[0].split("/").pop()), ["a", "b", "c"])
  await click(step("下"))
  assert.equal(dialog().querySelector("pre").textContent, "first")
  await click(step("上"))
  assert.equal(dialog().querySelector("pre").textContent, "third")
  await render(attachments.map((row) => ({ ...row })))
  assert.equal(fetch.mock.callCount(), 3)
  await render(attachments.map((row) => row.id === "c" ? { ...row, filename: "memo-changed.txt" } : row))
  assert.equal(dialog(), null)
  await render(attachments)
  assert.equal(dialog(), null)
  assert.equal(fetch.mock.callCount(), 3)
  assert.equal(trigger.getAttribute("aria-expanded"), "false")
})

test("the open preview retains only the three most recently viewed stored text attachments", async (t) => {
  const fetch = t.mock.method(globalThis, "fetch", async () => response("hello"))
  const read = t.mock.method(Blob.prototype, "arrayBuffer")
  const render = await mount(t)
  await click(button("预览"))
  await click(step("下"))
  await click(step("上"))
  assert.equal(read.mock.callCount(), 2)
  await click(step("下"))
  await click(step("下"))
  await click(step("下"))
  await click(step("下"))
  await click(step("上"))
  assert.equal(document.querySelector("pre").textContent, "hello")
  await click(step("上"))
  await click(step("上"))
  assert.deepEqual(fetch.mock.calls.map(({ arguments: [href] }) => href.split("/").at(-1)), [
    "file0", "file1", "file2", "file3", "file4", "file1",
  ])
  await render(false)
  assert.equal(document.querySelector('[role="dialog"]'), null)
  await render(true)
  await click(button("预览"))
  assert.equal(fetch.mock.callCount(), 7)
})

test("listing and filtering do not download files, text search reuses the selected attachment", async (t) => {
  const fetch = t.mock.method(globalThis, "fetch", async () => response("hello"))
  const render = await mount(t)
  await input(document.querySelector("[role=searchbox]"), "notes3")
  assert.equal(fetch.mock.callCount(), 0)
  const trigger = [...document.querySelectorAll("button[aria-haspopup=dialog]")].find(
    (el) => !el.closest("[hidden]")
  )
  await click(trigger)
  assert.equal(fetch.mock.calls[0].arguments[0], "/api/mail/attachments/file3")
  assert.equal(document.querySelector("pre").textContent, "hello")
  HTMLElement.prototype.scrollIntoView = () => {}
  t.after(() => {
    delete HTMLElement.prototype.scrollIntoView
  })
  await input(document.querySelector("input[type=search]"), "el")
  assert.equal(document.querySelector("mark").textContent, "el")
  assert.equal(fetch.mock.callCount(), 1)
  await click(button("关闭"))
  // Radix schedules its focus restoration after unmount.
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0))
  })
  assert.ok(document.activeElement === trigger)
  await click(trigger)
  assert.equal(fetch.mock.callCount(), 2)
  await render(false)
  assert.equal(document.querySelector("[role=dialog], a[download]"), null)
  await render(true)
  assert.equal(fetch.mock.callCount(), 2)
})

test("copying a search hit's line follows the active match without changing full-text copy", async (t) => {
  const text = "hit\r\n\r\n  HIT\ttwo\rhit last"
  const fetch = t.mock.method(globalThis, "fetch", async () => response(text))
  const copied = []
  HTMLElement.prototype.scrollIntoView = () => {}
  document.execCommand = (action) => {
    if (action !== "copy") return false
    copied.push(document.activeElement.value)
    return true
  }
  t.after(() => {
    delete HTMLElement.prototype.scrollIntoView
    delete document.execCommand
  })
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(async () => root.unmount()))
  await act(async () => root.render(createElement(MessageAttachments, {
    id: "mail", allowed: true, storedLocally: true,
    attachments: [{ id: "log", messageId: "mail", filename: "app.log", contentType: "text/plain", sizeBytes: text.length }],
  })))
  await click(button("预览"))
  const search = document.querySelector("input[type=search]")
  const copy = () => document.querySelector('button[aria-label^="复制第 "]')
  assert.equal(copy(), null)
  await input(search, "hit")
  assert.equal(copy().getAttribute("aria-label"), "复制第 1 行")
  await click(document.querySelector('[aria-label="下一个匹配项"]'))
  assert.equal(copy().getAttribute("aria-label"), "复制第 3 行")
  await click(copy())
  await click(button("自动换行"))
  await click(document.querySelector('[aria-label="区分大小写"]'))
  await click(document.querySelector('[aria-label="下一个匹配项"]'))
  await click(copy())
  await input(search, "absent")
  assert.equal(copy(), null)
  await click(button("复制文本"))
  assert.deepEqual(copied, ["  HIT\ttwo", "hit last", text.replace(/\r\n?/g, "\n")])
  assert.equal(fetch.mock.callCount(), 1)
})

test("PDF validation, retry and URL cleanup survive deferred dialog mounting", async (t) => {
  let body = "wrong"
  t.mock.method(globalThis, "fetch", async () => response(body))
  const revoke = t.mock.method(URL, "revokeObjectURL")
  await mount(t, "application/pdf")
  await click(button("预览"))
  assert.equal(document.querySelector("iframe"), null)
  body = "%PDF-"
  await click(button("重试"))
  const url = document.querySelector("iframe").src
  assert.ok(url.startsWith("blob:"))
  await click(button("关闭"))
  assert.deepEqual(
    revoke.mock.calls.map((call) => call.arguments[0]),
    [url]
  )
})

test("image controls mount on demand and closing a pending preview cancels its download", async (t) => {
  const gate = Promise.withResolvers()
  let request
  t.mock.method(globalThis, "fetch", async (_href, { signal }) => {
    if (request) return response("image")
    request = signal
    return gate.promise
  })
  const create = t.mock.method(URL, "createObjectURL")
  const revoke = t.mock.method(URL, "revokeObjectURL")
  await mount(t, "image/png")
  const trigger = button("预览")
  await click(trigger)
  assert.equal(trigger.getAttribute("aria-controls"), document.querySelector('[role="dialog"]').id)
  await click(button("关闭"))
  assert.ok(request.aborted)
  await act(async () => gate.resolve(response("image")))
  assert.equal(create.mock.callCount(), 0)
  await click(trigger)
  assert.equal(create.mock.calls[0].arguments[0].type, "image/png")
  assert.ok(document.querySelector('button[aria-label="放大图片"]'))
  const url = document.querySelector('img[alt="notes0.txt"]').src
  await click(button("关闭"))
  assert.deepEqual(
    revoke.mock.calls.map((call) => call.arguments[0]),
    [url]
  )
})

test("filters stay with a single message and are discarded on permission loss", async (t) => {
  const render = await mount(t)
  const filter = () => document.querySelector('[role="searchbox"]')
  await input(filter(), "notes3")
  await render(true)
  assert.equal(filter().value, "notes3")
  await render(true, "next")
  assert.equal(filter().value, "")
  await input(filter(), "notes4")
  await render(true, "next", "external")
  assert.equal(filter().value, "")
  await input(filter(), "notes5")
  await render(false, "next", "external")
  await render(true, "next", "external")
  assert.equal(filter().value, "")
  assert.equal(document.querySelectorAll("[hidden] a[download]").length, 0)
})

test("Escape during a legacy IME composition does not clear the attachment filter", async (t) => {
  const render = await mount(t)
  const filter = document.querySelector('[role="searchbox"]')
  await input(filter, "notes3")
  await act(async () => {
    filter.dispatchEvent(
      new window.KeyboardEvent("keydown", { key: "Escape", keyCode: 229, bubbles: true })
    )
  })
  assert.equal(filter.value, "notes3")
  await act(async () => {
    filter.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }))
  })
  assert.equal(filter.value, "")
  await render(true)
})

for (const pending of [true, false]) {
  test(
    "switching accounts releases the old preview and download controls, pending=" + pending,
    async (t) => {
      const gate = Promise.withResolvers()
      let signal
      t.mock.method(globalThis, "fetch", async (_href, options) => {
        signal = options.signal
        return pending ? gate.promise : response("image")
      })
      const revoke = t.mock.method(URL, "revokeObjectURL")
      const render = await mount(t, "image/png")
      await click(button("预览"))
      const url = document.querySelector('img[alt="notes0.txt"]')?.src
      assert.equal(!!url, !pending)
      await act(async () => startAuthSession(new QueryClient()))
      if (pending) {
        const canceled = signal.aborted
        await act(async () => gate.resolve(response("image")))
        assert.ok(canceled)
      } else {
        assert.deepEqual(
          revoke.mock.calls.map((call) => call.arguments[0]),
          [url]
        )
      }
      assert.equal(document.querySelector('[role="dialog"], a[download]'), null)
      await render(true, "next")
      assert.ok(button("预览"))
      assert.equal(document.querySelector('[role="dialog"]'), null)
    }
  )
}

test("refreshing a reused part ID cannot open changed file metadata under an old preview", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(() => act(async () => root.unmount()))
  const fetch = t.mock.method(globalThis, "fetch", async () => response("hello"))
  const render = (filename, sizeBytes = 5) =>
    act(async () =>
      root.render(
        createElement(MessageAttachments, {
          id: "mail",
          externalAccountId: "external",
          attachments: [
            { id: "1", messageId: "mail", filename, sizeBytes, contentType: "text/plain" },
          ],
          storedLocally: false,
          allowed: true,
        })
      )
    )
  await render("notes.txt")
  await click(button("预览"))
  await render("notes.txt")
  assert.equal(document.querySelector("pre").textContent, "hello")
  await render("other.txt")
  assert.equal(fetch.mock.callCount(), 1)
  assert.equal(document.querySelector('[role="dialog"]'), null)
  await click(button("预览"))
  await render("other.txt", 8)
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.equal(fetch.mock.callCount(), 2)
})

test("attachment search waits for IME commit and keeps the current hit on cancel", async (t) => {
  const fetch = t.mock.method(globalThis, "fetch", async () => response("hello"))
  const scroll = t.mock.fn()
  HTMLElement.prototype.scrollIntoView = scroll
  t.after(() => {
    delete HTMLElement.prototype.scrollIntoView
  })
  await mount(t)
  await click(button("预览"))
  const field = document.querySelector("input[type=search]")
  const compose = (type) =>
    act(async () => {
      field.dispatchEvent(new window.CompositionEvent(type, { bubbles: true }))
    })
  const key = (key) =>
    act(async () => {
      field.dispatchEvent(new window.KeyboardEvent("keydown", { key, bubbles: true }))
    })
  await compose("compositionstart")
  await act(async () => {
    field.dispatchEvent(
      new window.KeyboardEvent("keydown", {
        key: "Escape",
        keyCode: 229,
        bubbles: true,
        cancelable: true,
      })
    )
  })
  assert.ok(field.isConnected)
  await compose("compositionend")
  await input(field, "l")
  await key("Enter")
  const hit = () => document.querySelector("mark").previousSibling.textContent
  assert.equal(hit(), "hel")
  const initial = scroll.mock.callCount()
  await compose("compositionstart")
  await input(field, "e")
  await key("Enter")
  assert.equal(hit(), "hel")
  await input(field, "l")
  await compose("compositionend")
  assert.equal(hit(), "hel")
  assert.equal(scroll.mock.callCount(), initial)
  await compose("compositionstart")
  await input(field, "e")
  await input(field, "el")
  // A final input event is not guaranteed after compositionend.
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(field, "ello")
  await compose("compositionend")
  assert.equal(document.querySelector("mark").textContent, "ello")
  assert.equal(scroll.mock.callCount(), initial + 1)
  await key("Escape")
  assert.equal(field.value, "")
  assert.equal(document.querySelector("mark"), null)
  assert.equal(fetch.mock.callCount(), 1)
})
