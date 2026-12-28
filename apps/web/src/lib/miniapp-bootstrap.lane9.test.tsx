// From apps/web with jsdom available on NODE_PATH:
// node --import ./scripts/dom/setup.mjs --test src/lib/miniapp-bootstrap.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test, type TestContext } from "node:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, StrictMode } from "react"
import { createRoot } from "react-dom/client"
import { MiniAppPage } from "../pages/miniapp"
import { authSessionGeneration } from "./auth-session"

const launch = "bootstrap-fixture"
const personal = { id: "personal", address: "personal@example.test", access: "owner" }
const shared = { id: "shared", address: "shared@example.test", access: "read" }
const routes = {
  settings: "/api/public/settings",
  session: "/api/telegram/miniapp/session",
  mailboxes: "/api/mail/mailboxes",
  messages: "/api/mail/messages",
}

after(() => window.close())

async function setup(t: TestContext, respond: (pathname: string) => Response | Promise<Response>) {
  const requests: string[] = []
  window.localStorage.clear()
  window.Telegram = { WebApp: { initData: launch, ready() {}, expand() {} } }
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    const { pathname, searchParams } = new URL(path, window.location.href)
    requests.push(pathname === routes.messages ? pathname + "?" + searchParams : pathname)
    assert.equal(init.method ?? "GET", pathname === routes.session ? "POST" : "GET")
    if (pathname === routes.session)
      assert.deepEqual(JSON.parse(String(init.body)), { initData: launch })
    return respond(pathname)
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    delete window.Telegram
  })
  await act(async () =>
    root.render(
      <StrictMode>
        <QueryClientProvider client={client}>
          <MiniAppPage />
        </QueryClientProvider>
      </StrictMode>
    )
  )
  return requests
}

async function retry() {
  const button = [...document.querySelectorAll("button")].find(
    (node) => node.textContent === "重试"
  )
  assert.ok(button && !button.disabled)
  await act(async () => button.click())
}

function inboxRequest(mailboxId: string) {
  return (
    routes.messages +
    "?" +
    new URLSearchParams({ folder: "Inbox", q: "", cursor: "", limit: "50", mailboxId })
  )
}

test("Mini App retries fresh settings after being disabled before exchanging its launch data", async (t) => {
  let settings = 0
  const generation = authSessionGeneration()
  const requests = await setup(t, (path) => {
    if (path === routes.settings) return Response.json({ telegramMiniAppEnabled: ++settings > 1 })
    if (path === routes.session) return Response.json({ ok: true, user: { id: "reader" } })
    if (path === routes.mailboxes) return Response.json({ items: [personal] })
    if (path === routes.messages) return Response.json({ items: [] })
    assert.fail("unexpected route " + path)
  })
  assert.deepEqual(requests, [routes.settings])
  assert.equal(authSessionGeneration(), generation)
  assert.match(document.body.textContent, /已被管理员关闭/)
  assert.equal(document.querySelector("main"), null)

  await retry()
  assert.deepEqual(requests, [
    routes.settings,
    routes.settings,
    routes.session,
    routes.mailboxes,
    inboxRequest(personal.id),
  ])
  assert.equal(authSessionGeneration(), generation + 1)
  assert.equal(document.querySelector("h1")?.textContent, "收件箱")
  assert.match(document.querySelector("header")!.textContent, /personal@example\.test/)
  assert.doesNotMatch(document.body.textContent, /已被管理员关闭/)
})

test("Mini App recovers from a mailbox outage without replaying its successful session exchange", async (t) => {
  let mailboxAttempts = 0
  let complete!: (value: Response) => void
  const retryDirectory = new Promise<Response>((resolve) => {
    complete = resolve
  })
  const generation = authSessionGeneration()
  const requests = await setup(t, (path) => {
    if (path === routes.settings) return Response.json({ telegramMiniAppEnabled: true })
    if (path === routes.session) return Response.json({ ok: true, user: { id: "reader" } })
    if (path === routes.mailboxes)
      return ++mailboxAttempts === 1 ? new Response(null, { status: 503 }) : retryDirectory
    if (path === routes.messages) return Response.json({ items: [] })
    assert.fail("unexpected route " + path)
  })
  const firstBoot = [routes.settings, routes.session, routes.mailboxes]
  assert.deepEqual(requests, firstBoot)
  assert.equal(authSessionGeneration(), generation + 1)
  assert.match(document.body.textContent, /打不开邮箱/)
  assert.equal(document.querySelector("main"), null)

  window.localStorage.setItem("blue-mail.mini.mailbox", shared.id)
  await retry()
  const waiting = [...firstBoot, routes.settings, routes.mailboxes]
  assert.deepEqual(requests, waiting)
  assert.match(document.body.textContent, /正在打开邮箱…/)
  assert.doesNotMatch(document.body.textContent, /打不开邮箱/)
  assert.equal(document.querySelector("main"), null)
  await act(async () => complete(Response.json({ items: [personal, shared] })))

  assert.deepEqual(requests, [...waiting, inboxRequest(shared.id)])
  assert.equal(authSessionGeneration(), generation + 1)
  assert.equal(
    document.querySelector<HTMLSelectElement>('select[aria-label="选择邮箱"]')?.value,
    shared.id
  )
  assert.doesNotMatch(document.body.textContent, /正在打开邮箱…|打不开邮箱/)
})
