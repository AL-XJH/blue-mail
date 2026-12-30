import assert from "node:assert/strict"
import { test } from "node:test"
import { button, click, input } from "../../scripts/dom/setup.mjs"
import { act, createElement } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

const { window, document } = globalThis
globalThis.localStorage = window.localStorage
globalThis.EventSource = class extends window.EventTarget {
  close() {}
}
window.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} })
window.HTMLElement.prototype.scrollTo = () => {}
const { authApi } = await import("@/lib/auth-api")
const { MailPage } = await import("@/pages/mail")
const { api } = await import("@/lib/api")

async function until(check) {
  for (let i = 0; i < 100; i++) {
    if (check()) return
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 10))
    })
  }
  assert.fail("Unexpected mail state: " + document.body.textContent.slice(0, 200))
}

test("empty results can clear the restored search and filter together in the same mailbox", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity, staleTime: Infinity } },
  })
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    window.close()
  })
  window.localStorage.setItem("blue-mail:selected-mailbox", "box")
  window.localStorage.setItem(
    "blue-mail:mail-navigation",
    JSON.stringify({
      mailboxId: "box",
      mailView: "folder",
      folder: "Sent",
      query: "  needle  ",
      mailFilter: "unread",
    })
  )
  const user = {
    id: "user",
    email: "me@example.org",
    role: "user",
    permissions: ["mail.access", "mail.messages.read"],
  }
  const box = { id: "box", userId: user.id, address: user.email, status: "active" }
  const message = {
    id: "one",
    mailboxId: box.id,
    from: user.email,
    folder: "Sent",
    subject: "A needle",
    snippet: "",
    isRead: true,
    isStarred: false,
    receivedAt: "2026-01-01T10:00:00Z",
  }
  const requests = []
  t.mock.method(authApi, "me", async () => ({ user }))
  t.mock.method(authApi, "publicSettings", async () => ({}))
  for (const [name, value] of Object.entries({
    myMailboxes: { items: [box] },
    folders: { items: [{ id: "sent", name: "Sent" }] },
    labels: { items: [] },
    sendQueue: { items: [] },
  })) {
    t.mock.method(api, name, async () => value)
  }
  t.mock.method(api, "messages", async (folder, q, cursor, id, _limit, filter) => {
    requests.push([folder, q, cursor, id, filter])
    return q === "missing" ? { items: [], totalCount: 0 } : { items: [message], totalCount: 1 }
  })
  await act(async () =>
    root.render(
      createElement(
        QueryClientProvider,
        { client },
        createElement(MemoryRouter, null, createElement(MailPage))
      )
    )
  )
  await until(() => button("清除搜索和筛选"))
  assert.ok(!document.body.textContent.includes("可翻到下一页"))
  assert.deepEqual(requests.at(-1), ["Sent", "needle", "", "box", "unread"])
  await click(button("清除搜索和筛选"))
  await until(() => document.querySelector("[data-mail-row-id]"))
  const field = document.querySelector('[data-mail-list] input[aria-label="搜索邮件"]')
  assert.ok(field, "mail search input is present")
  assert.ok(document.activeElement === field, "clearing the filters returns focus to search")
  assert.equal(field.value, "")
  assert.deepEqual(requests.at(-1), ["Sent", "", "", "box", "all"])
  await input(field, "needle")
  assert.ok(document.querySelector("[data-mail-row-id]").closest("[inert]"))
  await act(async () => {
    field.dispatchEvent(
      new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })
    )
  })
  await until(() => document.querySelector("[data-mail-row-id] mark"))
  assert.deepEqual(requests.at(-1), ["Sent", "needle", "", "box", "all"])
  assert.equal(document.querySelector("mark").textContent, "needle")
  await input(field, "missing")
  await act(async () => {
    field.dispatchEvent(
      new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })
    )
  })
  await until(() => button("清除搜索条件"))
  assert.equal(document.querySelector("[data-mail-row-id]"), null)
  await click(button("清除搜索条件"))
  await until(() => document.querySelector("[data-mail-row-id]"))
  assert.equal(field.value, "")
  const restored = JSON.parse(window.localStorage.getItem("blue-mail:mail-navigation"))
  assert.equal(restored.folder, "Sent")
  assert.equal(restored.mailboxId, "box")
  assert.equal(restored.query, "")
  assert.equal(restored.mailFilter, "all")
})
