// NODE_PATH=<jsdom dependencies> node --import ./scripts/dom/setup.mjs --test src/lib/contact-directory-cost.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, Profiler } from "react"
import { createRoot } from "react-dom/client"
import { MemoryRouter } from "react-router-dom"
import { ProfilePage } from "../pages/profile"
import { api } from "./api"

const desktop = Object.assign(new window.EventTarget(), { matches: true })
Object.defineProperty(window, "matchMedia", { configurable: true, value: () => desktop })
after(() => window.close())

test("profile search reuses indexed contact text and only reads names for changed rows", async (t) => {
  const items = Array.from({ length: 2048 }, (_, index) => {
    const id = String(index).padStart(4, "0")
    return {
      id,
      email: "desk" + id + "@example.test",
      name: "Desk " + id,
      note: (index < 1024 ? "night" : "day") + (index % 2 ? " east" : " west"),
      createdAt: "2026-01-01T00:00:00Z",
    }
  })
  let requests = 0
  t.mock.method(globalThis, "fetch", async (url: string) => {
    if (url === "/api/public/settings") return Response.json({})
    if (url === "/api/me")
      return Response.json({
        user: {
          id: "reader",
          displayName: "Reader",
          email: "reader@example.test",
          role: "user",
          permissions: ["mail.access", "mail.contacts.manage"],
        },
        preferences: {},
      })
    assert.equal(url, "/api/me/contacts")
    requests++
    return Response.json({ items })
  })
  const reads: string[] = []
  const load = api.contacts
  t.mock.method(api, "contacts", async () => {
    const directory = await load()
    // Count reads after the real API parser. Rebuilding the search text touches
    // every name, while rendering a changed row only touches its own name.
    for (const entry of directory.items) {
      const name = entry.name
      Object.defineProperty(entry, "name", {
        get() {
          reads.push(entry.id)
          return name
        },
      })
    }
    return directory
  })

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  let commits = 0
  let duration = 0
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/profile?tab=contacts"]}>
          <Profiler
            id="directory"
            onRender={(_id, _phase, ms) => {
              commits++
              duration += ms
            }}
          >
            <ProfilePage />
          </Profiler>
        </MemoryRouter>
      </QueryClientProvider>
    )
  )
  const rows = () => [
    ...document.querySelectorAll<HTMLButtonElement>('[role="checkbox"][aria-label^="选择联系人 "]'),
  ]
  await t.waitFor(async () => {
    await act(async () => delay(10))
    assert.equal(rows().length, 50)
  })
  assert.equal(requests, 1)
  const initial = rows()
  const input = document.querySelector<HTMLInputElement>('input[aria-label="搜索联系人"]')!
  const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!
  async function search(value: string) {
    await act(async () => {
      setValue.call(input, value)
      input.dispatchEvent(new Event("input", { bubbles: true }))
    })
    assert.equal(input.value, value)
  }

  reads.length = commits = duration = 0
  for (const query of ["n", "ni", "nig", "nigh", "night"]) await search(query)
  assert.ok(document.querySelector("main")?.textContent?.includes("1,024 / 2,048 人"))
  assert.ok(commits >= 5)
  t.diagnostic(
    "5 search edits, " +
      commits +
      " React commits, " +
      duration.toFixed(2) +
      " ms, " +
      reads.length +
      " name reads"
  )
  assert.equal(reads.length, 0)
  assert.equal(rows().length, initial.length)
  assert.ok(rows().every((row, i) => row === initial[i]))

  await act(async () => initial[0].click())
  assert.equal(initial[0].getAttribute("aria-checked"), "true")
  assert.deepEqual(reads.splice(0), [items[0].id])
  await search("night west")
  const west = items.filter((item) => item.note === "night west")
  const filtered = rows()
  assert.equal(filtered.length, 50)
  assert.deepEqual(
    filtered.map((row) => row.getAttribute("aria-label")),
    west.slice(0, 50).map((item) => "选择联系人 " + item.email)
  )
  assert.equal(filtered[0], initial[0])
  assert.equal(filtered[0].getAttribute("aria-checked"), "true")
  assert.deepEqual(
    reads.splice(0),
    west.slice(25, 50).map((item) => item.id)
  )
  const next = [
    ...document.querySelectorAll<HTMLButtonElement>('nav[aria-label="联系人分页"] button'),
  ].find((button) => button.textContent === "下一页")
  assert.ok(next)
  await act(async () => next.click())
  assert.deepEqual(
    reads,
    west.slice(50, 100).map((item) => item.id)
  )
  assert.equal(rows().length, 50)
  assert.equal(requests, 1)
})
