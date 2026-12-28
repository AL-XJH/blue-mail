// From apps/web with the optional jsdom setup in scripts/README.md, run
// node --import ./scripts/dom/setup.mjs --test src/lib/miniapp-delivery.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test, type TestContext } from "node:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { MiniAppPage } from "../pages/miniapp"
import type { SendPayload } from "./api"

globalThis.DOMParser = window.DOMParser
after(() => window.close())

const shared = { id: "shared", address: "group@example.test", access: "read" }
const owner = { id: "mine", address: "me@example.test", access: "owner" }
const letter = {
  id: "ticket",
  subject: "Re: Shipping",
  from: "robot@example.test",
  folder: "Inbox",
  snippet: "",
  receivedAt: "2026-01-05T08:00:00Z",
  replyTo: "Support <support@example.test>",
  to: [shared.address],
  cc: null,
  isRead: false,
  isStarred: false,
  messageId: "<ticket@example.test>",
  references: "<parent@example.test>",
}
function pendingResponse() {
  let resolve!: (response: Response) => void
  const promise = new Promise<Response>((done) => {
    resolve = done
  })
  return { promise, resolve }
}
function button(label: string) {
  const found = [...document.querySelectorAll("button")].find(
    (node) => node.textContent.trim() === label || node.getAttribute("aria-label") === label
  )
  assert.ok(found, "missing button " + label)
  return found
}
async function click(node: HTMLButtonElement) {
  assert.equal(node.disabled, false)
  await act(async () => node.click())
}
async function openItem() {
  const row = [...document.querySelectorAll<HTMLButtonElement>("main button")].find((b) =>
    b.textContent.includes(letter.subject)
  )
  assert.ok(row, "missing ticket")
  await click(row)
}
async function mount(t: TestContext) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  window.localStorage.clear()
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    delete window.Telegram
  })
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <MiniAppPage />
      </QueryClientProvider>
    )
  )
}

test("a shared Mini App reply survives an incomplete acknowledgement and refreshes only the sending mailbox", async (t) => {
  const lists: string[] = []
  const sent: SendPayload[] = []
  const first = pendingResponse()
  const feedback: string[] = []
  window.Telegram = {
    WebApp: {
      initData: "",
      ready: () => {},
      expand: () => {},
      HapticFeedback: {
        impactOccurred(style) {
          feedback.push(style)
          throw new Error("bridge closed")
        },
      },
    },
  }
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    const url = new URL(path, window.location.href)
    switch (url.pathname) {
      case "/api/public/settings":
        return Response.json({})
      case "/api/mail/mailboxes":
        return Response.json({ items: [shared, owner] })
      case "/api/mail/messages": {
        const box = url.searchParams.get("mailboxId")!
        lists.push(box)
        return Response.json({ items: box === shared.id ? [{ ...letter, mailboxId: box }] : [] })
      }
      case "/api/mail/messages/ticket":
        return Response.json({ ...letter, mailboxId: shared.id, isRead: true })
      case "/api/mail/send":
        sent.push(JSON.parse(String(init.body)))
        if (sent.length === 1) return first.promise
        return Response.json(
          { ...sent[1], id: "saved", folder: "Sent", bodyText: sent[1].text },
          { status: 201 }
        )
      default:
        throw new Error("unexpected request " + path)
    }
  })
  await mount(t)
  await openItem()
  assert.equal(button("星标").disabled, true)
  await click(button("回复"))
  const body = document.querySelector("textarea")!
  const text = "Please confirm."
  await act(async () => {
    Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, "value")!.set!.call(
      body,
      text
    )
    body.dispatchEvent(new Event("input", { bubbles: true }))
  })
  const submit = button("发送")
  await act(async () => {
    submit.click()
    submit.click()
  })
  assert.equal(sent.length, 1)
  assert.equal(body.disabled, true)
  assert.equal(button("返回").disabled, true)
  const { clientToken, ...payload } = sent[0]
  assert.ok(clientToken)
  assert.deepEqual(payload, {
    mailboxId: owner.id,
    from: owner.address,
    to: ["support@example.test"],
    cc: [],
    bcc: [],
    subject: letter.subject,
    text,
    html: "",
    attachments: [],
    inReplyTo: letter.messageId,
    references: letter.references + " " + letter.messageId,
  })
  await act(async () => first.resolve(Response.json({}, { status: 201 })))
  assert.ok(document.querySelector("[role=alert]"))
  assert.equal(document.querySelector("textarea")?.value, text)
  assert.deepEqual(lists, [shared.id])
  assert.deepEqual(feedback, [])
  await click(button("发送"))
  assert.equal(sent.length, 2)
  assert.deepEqual(sent[1], sent[0])
  assert.deepEqual(lists, [shared.id, owner.id])
  assert.deepEqual(feedback, ["medium"])
  assert.ok(!document.querySelector("textarea"))
  assert.equal(
    document.querySelector<HTMLSelectElement>('select[aria-label="选择邮箱"]')?.value,
    owner.id
  )
})

for (const confirmed of [false, true]) {
  test(
    "Mini App reopening during a pending star preserves the " +
      (confirmed ? "confirmed" : "rolled back") +
      " value over late detail",
    async (t) => {
      const star = pendingResponse()
      const detail = pendingResponse()
      const writes: unknown[] = []
      let opens = 0
      const item = { ...letter, mailboxId: owner.id, to: [owner.address] }
      t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
        switch (path.split("?")[0]) {
          case "/api/public/settings":
            return Response.json({})
          case "/api/mail/mailboxes":
            return Response.json({ items: [owner] })
          case "/api/mail/messages":
            return Response.json({ items: [item] })
          case "/api/mail/messages/ticket":
            if (++opens === 1) return Response.json({ ...item, isRead: true })
            return detail.promise
          case "/api/mail/messages/ticket/star":
            writes.push(JSON.parse(String(init.body)))
            return star.promise
          default:
            throw new Error("unexpected request " + path)
        }
      })
      await mount(t)
      await openItem()
      await click(button("星标"))
      assert.equal(button("星标").getAttribute("aria-pressed"), "true")
      assert.equal(button("星标").disabled, true)
      await click(button("返回"))
      await openItem()
      assert.equal(opens, 2)
      // A 200 that echoes the opposite flag must roll back the in-flight edit.
      await act(async () => star.resolve(Response.json({ ok: true, starred: confirmed })))
      await act(async () =>
        detail.resolve(Response.json({ ...item, isRead: true, isStarred: !confirmed }))
      )
      assert.deepEqual(writes, [{ starred: true }])
      assert.equal(button("星标").getAttribute("aria-pressed"), String(confirmed))
      assert.equal(button("星标").disabled, false)
      assert.equal(!!document.querySelector("[role=alert]"), !confirmed)
      await click(button("返回"))
      assert.ok(!document.querySelector("[role=alert]"))
    }
  )
}
