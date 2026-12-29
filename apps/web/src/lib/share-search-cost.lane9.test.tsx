// NODE_PATH=<jsdom dependencies> node --import ./scripts/dom/setup.mjs --test src/lib/share-search-cost.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, Profiler } from "react"
import { createRoot } from "react-dom/client"
import { MailboxSharingSection } from "../components/profile-sharing"
import { api, type Mailbox, type MailboxShare } from "./api"

window.matchMedia = () =>
  Object.assign(new window.EventTarget(), { matches: true }) as MediaQueryList
after(() => window.close())

const box: Mailbox = {
  id: "work",
  userId: "owner",
  domainId: "domain",
  localPart: "work",
  displayName: "Work",
  address: "work@example.test",
  quotaMb: 1024,
  status: "active",
  createdAt: "2026-01-01T00:00:00Z",
}
const grants: MailboxShare[] = Array.from({ length: 64 }, (_, i) => ({
  id: "grant-" + i,
  mailboxId: box.id,
  mailboxAddress: box.address,
  ownerUserId: box.userId,
  ownerEmail: "owner@example.test",
  ownerName: "Owner",
  sharedWithUserId: "reader-" + i,
  sharedWithEmail: "reader-" + i + "@example.test",
  sharedWithName: "Reader " + i,
  scope: "all",
  folderIds: [],
  folderNames: [],
  labelIds: [],
  labelNames: [],
  includeStarred: false,
  allowAttachments: true,
  status: "active",
  version: 1,
  createdAt: box.createdAt,
}))

test("recipient typing debounces directory reads and leaves existing share cards untouched", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root")!)
  let release!: (response: Response) => void
  const stale = new Promise<Response>((resolve) => (release = resolve))
  t.after(async () => {
    release(Response.json({ items: [] }))
    await act(async () => root.unmount())
    client.clear()
  })
  const calls: string[] = []
  const searches: string[] = []
  let signal: AbortSignal | null | undefined
  const current = { id: "new", email: "desk+east@example.test", displayName: "East desk" }
  const previous = { id: "old", email: "desk@example.test", displayName: "Old desk" }
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    if (path.startsWith("/api/me/share-users?")) {
      const query = new URL(path, "http://localhost").searchParams.get("q")!
      searches.push(query)
      if (query === "desk") {
        signal = init.signal
        return stale
      }
      return Response.json({ items: query === "desk+east" ? [current] : [] })
    }
    calls.push(path)
    if (path === "/api/me/mailbox-shares") return Response.json({ items: grants })
    if (path === "/api/me/notifications") return Response.json({ items: [], unreadCount: 0 })
    return Response.json({}, { status: 404 })
  })
  // Accessors on the parsed response catch React work even if reconciliation
  // leaves the DOM identical. Check the probe against the initial render first.
  const touched = new Set<string>()
  const list = api.mailboxShares
  t.mock.method(api, "mailboxShares", async () => {
    const result = await list()
    for (const grant of result.items) {
      const name = grant.sharedWithName
      Object.defineProperty(grant, "sharedWithName", {
        get() {
          touched.add(grant.id)
          return name
        },
      })
    }
    return result
  })
  let commits = 0,
    ms = 0
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <Profiler
          id="sharing"
          onRender={(_id, _phase, duration) => {
            commits++
            ms += duration
          }}
        >
          <MailboxSharingSection mailboxes={[box]} />
        </Profiler>
      </QueryClientProvider>
    )
  )
  const cards = () => [...document.querySelectorAll('button[title="查看审计"]')]
  await t.waitFor(async () => {
    await act(async () => delay(10))
    assert.equal(cards().length, grants.length)
  })
  assert.equal(touched.size, grants.length)
  const initial = cards()
  touched.clear()
  commits = ms = 0
  const field = document.querySelector<HTMLInputElement>('input[placeholder="搜索用户名或邮箱"]')!
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!
  const type = async (value: string) => {
    await act(async () => {
      set.call(field, value)
      field.dispatchEvent(new Event("input", { bubbles: true }))
    })
    assert.equal(field.value, value)
  }
  const button = (text: string) =>
    [...document.querySelectorAll("button")].find((b) => b.textContent?.includes(text))
  const submit = button("创建共享")!
  t.mock.timers.enable({ apis: ["setTimeout"] })
  const tick = async (n: number) =>
    act(async () => {
      t.mock.timers.tick(n)
    })
  await type("d")
  await tick(500)
  assert.deepEqual(searches, [])
  for (const query of ["de", "des", "desk"]) {
    await type(query)
    await tick(100)
  }
  await tick(199)
  assert.deepEqual(searches, [])
  await tick(1)
  assert.deepEqual(searches, ["desk"])
  assert.equal(signal?.aborted, false)
  for (const query of ["desk+", "desk+e", "desk+ea", "desk+eas", "desk+east"]) await type(query)
  assert.equal(signal?.aborted, true)
  await tick(300)
  await tick(1)
  assert.deepEqual(searches, ["desk", "desk+east"])
  const choice = button(current.email)
  assert.ok(choice)
  await act(async () => {
    release(Response.json({ items: [previous] }))
  })
  await tick(500)
  assert.equal(button(previous.email), undefined)
  assert.equal(button(current.email), choice)
  assert.equal(submit.disabled, true)
  assert.ok(commits >= 9)
  t.diagnostic(
    "9 edits, " +
      commits +
      " React commits, " +
      ms.toFixed(2) +
      " ms, " +
      touched.size +
      " existing cards read, " +
      searches.length +
      " requests"
  )
  assert.equal(touched.size, 0)
  assert.ok(cards().every((card, i) => card === initial[i]) && cards().length === initial.length)
  await act(async () => choice.click())
  await tick(500)
  assert.equal(field.value, current.email)
  assert.equal(submit.disabled, false)
  assert.equal(button(current.email), undefined)
  assert.deepEqual(searches, ["desk", "desk+east"], "selecting a result must not search its email")
  assert.deepEqual(calls.sort(), ["/api/me/mailbox-shares", "/api/me/notifications"])
})
