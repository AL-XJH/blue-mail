// From apps/web with the optional jsdom runtime, run
// node --import ./scripts/dom/setup.mjs --test src/lib/miniapp-pagination.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { MiniAppPage } from "../pages/miniapp"

after(() => window.close())

function button(label: string) {
  const found = [...document.querySelectorAll("button")].find(
    (node) => node.textContent.trim() === label || node.getAttribute("aria-label") === label
  )
  assert.ok(found, "missing button " + label)
  return found
}

async function click(label: string) {
  const target = button(label)
  assert.equal(target.disabled, false, label)
  await act(async () => target.click())
}

test("Mini App retries an overlapping search page and discards a late page after switching mailboxes", async (t) => {
  const boxes = [
    { id: "primary", address: "primary@example.test", access: "owner" },
    { id: "shared", address: "shared@example.test", access: "read" },
  ]
  const mail = (mailboxId: string, id: string, subject: string) => ({
    mailboxId,
    id,
    subject,
    from: "desk@example.test",
    folder: "Inbox",
    snippet: "",
    receivedAt: "2026-01-05T08:00:00Z",
    to: [],
    cc: [],
    isRead: true,
    isStarred: false,
  })
  const term = "quarter + invoice"
  const retryCursor = "eyJwYWdlIjoyfQ+/="
  const lateCursor = "eyJwYWdlIjozfQ+/="
  const first = mail("primary", "a", "Current invoice")
  const second = mail("primary", "b", "Older invoice")
  const replacement = mail("shared", "c", "Shared mailbox welcome")
  const stale = mail("primary", "d", "Late invoice")
  let resolveLate!: (response: Response) => void
  const late = new Promise<Response>((resolve) => {
    resolveLate = resolve
  })
  let lateSignal: AbortSignal | null | undefined
  const requests: { mailboxId: string | null; q: string | null; cursor: string | null }[] = []
  let attempts = 0
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    const { pathname, searchParams } = new URL(path, window.location.href)
    if (pathname === "/api/public/settings") return Response.json({})
    if (pathname === "/api/mail/mailboxes") return Response.json({ items: boxes })
    assert.equal(pathname, "/api/mail/messages")
    const mailboxId = searchParams.get("mailboxId")
    const q = searchParams.get("q")
    const cursor = searchParams.get("cursor")
    requests.push({ mailboxId, q, cursor })
    if (mailboxId === "shared") return Response.json({ items: [replacement] })
    if (cursor === "") {
      return Response.json({ items: [first], nextCursor: q ? retryCursor : "" })
    }
    if (cursor === retryCursor) {
      if (++attempts === 1) return Response.json({}, { status: 503 })
      const outdated = { ...first, subject: "Outdated invoice", isRead: false }
      return Response.json({ items: [outdated, second], nextCursor: lateCursor })
    }
    assert.equal(cursor, lateCursor)
    lateSignal = init.signal
    // The transport can finish even after cancellation. Deliver the response only after
    // the replacement mailbox has rendered to check both cancellation and isolation.
    return late
  })

  window.localStorage.clear()
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => root.unmount())
    resolveLate(Response.json({ items: [] }))
    client.clear()
  })
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <MiniAppPage />
      </QueryClientProvider>
    )
  )

  const search = document.querySelector<HTMLInputElement>('[role="searchbox"]')!
  assert.ok(search)
  await act(async () => {
    Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value")!.set!.call(
      search,
      term
    )
    search.dispatchEvent(new Event("input", { bubbles: true }))
  })
  await click("搜索")
  const subjects = () =>
    [...document.querySelectorAll("main button p:first-child")].map((p) => p.textContent)
  assert.deepEqual(subjects(), [first.subject])
  await click("加载更多")
  assert.deepEqual(subjects(), [first.subject])
  assert.equal(document.querySelector('[role="alert"]')?.textContent, "加载失败")
  await click("重试")
  assert.deepEqual(subjects(), [first.subject, second.subject])
  assert.equal(document.querySelector('[role="alert"]'), null)

  await click("加载更多")
  assert.equal(button("加载中…").disabled, true)
  assert.deepEqual(subjects(), [first.subject, second.subject])
  assert.equal(lateSignal?.aborted, false)
  const picker = document.querySelector<HTMLSelectElement>('select[aria-label="选择邮箱"]')!
  assert.ok(picker)
  await act(async () => {
    picker.value = "shared"
    picker.dispatchEvent(new Event("change", { bubbles: true }))
  })
  assert.equal(lateSignal?.aborted, true)
  assert.deepEqual(subjects(), [replacement.subject])
  assert.equal(document.querySelector<HTMLInputElement>('[role="searchbox"]')?.value, "")
  await act(async () => resolveLate(Response.json({ items: [stale], nextCursor: retryCursor })))
  assert.deepEqual(subjects(), [replacement.subject])
  assert.equal(document.querySelector('[role="alert"]'), null)
  assert.ok(
    ![...document.querySelectorAll("main button")].some((b) => b.textContent === "加载更多")
  )
  assert.deepEqual(requests, [
    { mailboxId: "primary", q: "", cursor: "" },
    { mailboxId: "primary", q: term, cursor: "" },
    { mailboxId: "primary", q: term, cursor: retryCursor },
    { mailboxId: "primary", q: term, cursor: retryCursor },
    { mailboxId: "primary", q: term, cursor: lateCursor },
    { mailboxId: "shared", q: "", cursor: "" },
  ])
})
