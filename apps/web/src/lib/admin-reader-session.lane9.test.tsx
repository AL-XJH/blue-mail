// node --import ./scripts/dom/setup.mjs --test src/lib/admin-reader-session.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { MemoryRouter } from "react-router-dom"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { AuthGuard } from "../components/auth-guard"
import { AdminPage } from "../pages/admin"
import { persistQueryCache, restoreQueryCache, MESSAGE_DETAIL_QUERY_KEY } from "./query-cache"

Object.assign(globalThis, { DOMParser: window.DOMParser })
window.matchMedia = () =>
  Object.assign(new window.EventTarget(), { matches: true }) as MediaQueryList
after(() => window.close())

async function waitFor(label: string, ready: () => boolean) {
  const end = performance.now() + 5000
  while (!ready()) {
    if (performance.now() > end) assert.fail("Timed out waiting for " + label)
    await act(async () => delay(10))
  }
}
function button(label: string) {
  return [...document.querySelectorAll("button")].find((b) => b.textContent === label)
}
async function click(label: string) {
  const b = button(label)
  assert.ok(b && !b.disabled, label)
  await act(async () => b.click())
}

// The same delegated administrator retains the summary list throughout. Recheck
// /me through the active observers so the real route guard owns the remount.
test("admin reader closes on permission loss and discards a late body during revalidation", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root")!)
  let resume!: () => void
  const paused = new Promise<void>((resolve) => {
    resume = resolve
  })
  t.after(async () => {
    resume()
    await act(async () => root.unmount())
    client.clear()
  })
  const permissions = ["admin.messages.view", "admin.messages.read", "admin.messages.attachments"]
  const user = {
    id: "desk",
    displayName: "Help desk",
    email: "desk@example.test",
    role: "user",
    permissions,
  }
  const path = "/api/admin/messages"
  const summary = {
    id: "letter",
    mailboxId: "box",
    isRead: false,
    isStarred: false,
    from: "sender@example.test",
    folder: "Inbox",
    mailboxAddress: "reader@example.test",
    receivedAt: "2026-04-15T00:00:00Z",
  }
  const attachment = {
    id: "part+one",
    messageId: summary.id,
    filename: "private-map.png",
    contentType: "image/png",
    contentId: "Map@Example",
    sizeBytes: 70,
  }
  let lists = 0,
    details = 0
  let reading: AbortSignal | null | undefined
  const unexpected: string[] = []
  t.mock.method(globalThis, "fetch", async (url: string, init: RequestInit) => {
    if (url === "/api/me") return Response.json({ user, preferences: { showRemoteImages: false } })
    if (url === "/api/public/settings") return Response.json({ siteTitle: "LapisMail" })
    if (url === path)
      return Response.json({ items: [{ ...summary, subject: "Summary " + ++lists }] })
    if (url === path + "/letter") {
      const n = ++details
      const response = Response.json({
        ...summary,
        subject: "Review",
        bodyHtml:
          "<p>Private body " +
          n +
          '</p><img alt="map" src="cid:map%40example"><img alt="remote" src="https://images.example.test/logo">',
        attachments: [attachment],
      })
      // The HTTP response headers arrived before the permission change. Simulate
      // a body reader that finishes even if the transport has been cancelled.
      if (n === 3) {
        const read = response.text.bind(response)
        response.text = async () => {
          reading = init.signal
          await paused
          return read()
        }
      }
      return response
    }
    unexpected.push(url)
    return Response.json({ error: "unexpected request" }, { status: 404 })
  })
  persistQueryCache(client)
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/admin?section=messages"]}>
          <AuthGuard>
            <AdminPage />
          </AuthGuard>
        </MemoryRouter>
      </QueryClientProvider>
    )
  )
  const dialog = () => document.querySelector('[role="dialog"]')
  const frame = () => dialog()?.querySelector("iframe")
  const link = () => dialog()?.querySelector("a[download]")
  const hasRow = (n: number) =>
    !!document.querySelector("tbody")?.textContent?.includes("Summary " + n)
  const cachedBodies = () =>
    client
      .getQueriesData({ queryKey: [MESSAGE_DETAIL_QUERY_KEY] })
      .filter(([, data]) => data !== undefined)
  const snapshot = () => {
    window.dispatchEvent(new window.Event("pagehide"))
    return window.sessionStorage.getItem("blue-mail:query-cache") || ""
  }
  async function downgrade(permission: string, n: number) {
    assert.equal(permissions.pop(), permission)
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["me"], exact: true })
    })
    await waitFor("fresh summary " + n, () => hasRow(n) && !dialog())
    assert.deepEqual(cachedBodies(), [])
    const saved = snapshot()
    assert.ok(saved.includes("Summary " + n))
    assert.ok(!saved.includes("Summary " + (n - 1)))
    assert.ok(!saved.includes(permission))
  }
  await waitFor("first summary", () => hasRow(1))
  await click("查看")
  await waitFor("deferred reader", () => !!frame()?.srcdoc.includes("Private body 1"))
  const href = "/api/admin/attachments/part%2Bone"
  assert.equal(link()?.getAttribute("href"), href)
  assert.equal(link()?.getAttribute("download"), attachment.filename)
  assert.ok(frame()?.srcdoc.includes(href + "?inline=1"))
  assert.ok(!frame()?.srcdoc.includes("images.example.test"))
  assert.equal(cachedBodies().length, 1)
  const saved = snapshot()
  assert.ok(saved.includes("Summary 1"))
  assert.ok(!saved.includes("Private body") && !saved.includes(attachment.filename))
  const restored = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } })
  restoreQueryCache(restored)
  assert.equal(restored.getQueriesData({ queryKey: ["admin", "messages"] }).length, 1)
  assert.deepEqual(restored.getQueriesData({ queryKey: [MESSAGE_DETAIL_QUERY_KEY] }), [])
  restored.clear()
  await downgrade("admin.messages.attachments", 2)
  await click("查看")
  await waitFor("body without download rights", () => !!frame()?.srcdoc.includes("Private body 2"))
  assert.equal(link(), null)
  assert.ok(!frame()?.srcdoc.includes("/attachments/"))
  assert.ok(!dialog()?.textContent?.includes(attachment.filename))
  await click("关闭")
  await waitFor("detail eviction", () => !dialog() && !cachedBodies().length)
  await click("查看")
  await waitFor("response body read", () => !!reading)
  assert.equal(reading?.aborted, false)
  await downgrade("admin.messages.read", 3)
  assert.equal(reading?.aborted, true)
  await act(async () => resume())
  assert.equal(button("查看"), undefined)
  assert.equal(dialog(), null)
  assert.equal(details, 3)
  assert.deepEqual(cachedBodies(), [])
  assert.ok(!snapshot().includes("Private body"))
  assert.deepEqual(unexpected, [])
})
