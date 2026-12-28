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
