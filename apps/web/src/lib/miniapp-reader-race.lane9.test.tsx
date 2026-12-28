// From apps/web with jsdom on NODE_PATH, run
// node --import ./scripts/dom/setup.mjs --test src/lib/miniapp-reader-race.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { MiniAppPage } from "../pages/miniapp"

globalThis.DOMParser = window.DOMParser
after(() => window.close())

function clickTarget(label: string) {
  const target = [...document.querySelectorAll("button")].find(
    (button) =>
      button.getAttribute("aria-label") === label ||
      button.querySelector("p")?.textContent === label
  )
  assert.ok(target, "missing button " + label)
  assert.equal(target.disabled, false, label)
  return target
}

async function click(label: string) {
  const target = clickTarget(label)
  await act(async () => target.click())
}

function delayedJSON() {
  let stream!: ReadableStreamDefaultController<Uint8Array>
  let settled = false
  const response = new Response(
    new ReadableStream<Uint8Array>({
      start(controller) {
        stream = controller
      },
    })
  )
  return {
    response,
    finish(body: unknown) {
      if (settled) return
      settled = true
      stream.enqueue(new TextEncoder().encode(JSON.stringify(body)))
      stream.close()
    },
  }
}

test("Mini App ignores delayed refresh and abandoned reader bodies after opening another message", async (t) => {
  const box = { id: "mine", address: "reader@example.test", access: "owner" }
  const first = {
    id: "first",
    mailboxId: box.id,
    from: "desk@example.test",
    folder: "Inbox",
    snippet: "",
    receivedAt: "2026-01-05T08:00:00Z",
    subject: "First message",
    to: [box.address],
    cc: [],
    isRead: false,
    isStarred: false,
  }
  const second = { ...first, id: "second", subject: "Second message" }
  const oldList = delayedJSON()
  const abandoned = delayedJSON()
  const signals = new Map<string, AbortSignal>()
  const requests: string[] = []
  let lists = 0
  let serverFirst = first
  const serverSecond = { ...second, isRead: true, isStarred: true }
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    const { pathname, search } = new URL(path, window.location.href)
    if (pathname === "/api/public/settings") return Response.json({})
    if (pathname === "/api/mail/mailboxes") return Response.json({ items: [box] })
    if (pathname === "/api/me") {
      return Response.json({ user: { id: "reader" }, preferences: { showRemoteImages: false } })
    }
    requests.push(pathname)
    assert.ok(init.signal)
    signals.set(pathname, init.signal)
    if (pathname === "/api/mail/messages") {
      const params = new URLSearchParams(search)
      assert.equal(params.get("mailboxId"), box.id)
      assert.equal(params.get("folder"), "Inbox")
      if (++lists === 2) return oldList.response
      return Response.json({ items: lists === 1 ? [first, second] : [serverFirst, serverSecond] })
    }
    if (pathname === "/api/mail/messages/first") {
      // The server can persist the read flag before the body reaches the reader.
      serverFirst = { ...first, isRead: true }
      return abandoned.response
    }
    assert.equal(pathname, "/api/mail/messages/second")
    return Response.json(serverSecond)
  })
  window.localStorage.clear()
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => {
      root.unmount()
      oldList.finish({ items: [] })
      abandoned.finish(serverFirst)
    })
    client.clear()
  })
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <MiniAppPage />
      </QueryClientProvider>
    )
  )

  await click("刷新")
  assert.equal(oldList.response.bodyUsed, true, "refresh is waiting on its response body")
  await click(first.subject)
  assert.equal(signals.get("/api/mail/messages")?.aborted, true)
  assert.equal(abandoned.response.bodyUsed, true, "first detail is waiting on its response body")
  await click("返回")
  // Keep a pending read receipt alive when leaving the reader.
  assert.equal(signals.get("/api/mail/messages/first")?.aborted, false)
  await click(second.subject)
  assert.equal(document.querySelector("article h2")?.textContent, second.subject)
  assert.equal(clickTarget("星标").getAttribute("aria-pressed"), "true")
  await act(async () => {
    abandoned.finish(serverFirst)
    oldList.finish({ items: [{ ...first, subject: "Stale refresh" }, second] })
  })
  assert.equal(document.querySelector("article h2")?.textContent, second.subject)
  assert.equal(clickTarget("星标").getAttribute("aria-pressed"), "true")
  assert.equal(document.querySelector('[role="alert"]'), null)
  await click("返回")
  assert.ok(clickTarget(first.subject))
  assert.ok(clickTarget(second.subject).querySelector(".lucide-star"))
  assert.doesNotMatch(document.querySelector("main")!.textContent, /Stale refresh/)
  const list = "/api/mail/messages"
  assert.deepEqual(requests, [list, list, "/api/mail/messages/first", "/api/mail/messages/second"])
  await click("刷新")
  assert.equal(requests.at(-1), list)
  assert.equal(clickTarget(first.subject).classList.contains("bg-brand-soft/50"), false)
  assert.ok(clickTarget(second.subject).querySelector(".lucide-star"))
})
