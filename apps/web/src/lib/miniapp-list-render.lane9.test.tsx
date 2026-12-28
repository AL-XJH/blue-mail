// NODE_PATH=<jsdom dependencies> node --import ./scripts/dom/setup.mjs --test src/lib/miniapp-list-render.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, Profiler } from "react"
import { createRoot } from "react-dom/client"
import { MiniAppPage } from "../pages/miniapp"
import { api } from "./api"

after(() => window.close())

function message(id: number) {
  return {
    id: String(id),
    mailboxId: "mine",
    subject: "Letter " + id,
    from: "desk@example.test",
    folder: "Inbox",
    snippet: "",
    to: [],
    cc: [],
    receivedAt: "2026-01-05T08:00:00Z",
    isRead: true,
    isStarred: false,
  }
}

function page(start: number) {
  return Array.from({ length: 50 }, (_, index) => message(start + index))
}

function button(text: string) {
  const target = [...document.querySelectorAll("button")].find((node) => node.textContent === text)
  assert.ok(target, "missing button " + text)
  return target
}

test("Mini App search edits and pending pagination avoid rereading rendered mail rows", async (t) => {
  let finish!: (value: Response) => void
  const nextPage = new Promise<Response>((resolve) => {
    finish = resolve
  })
  const trace: [string | null, string | null][] = []
  t.mock.method(globalThis, "fetch", async (path: string) => {
    const { pathname, searchParams } = new URL(path, window.location.href)
    if (pathname === "/api/public/settings") return Response.json({})
    if (pathname === "/api/mail/mailboxes") {
      return Response.json({
        items: [{ id: "mine", address: "reader@example.test", access: "owner" }],
      })
    }
    assert.equal(pathname, "/api/mail/messages")
    const cursor = searchParams.get("cursor")
    trace.push([searchParams.get("q"), cursor])
    assert.equal(searchParams.get("limit"), "50")
    assert.equal(searchParams.get("mailboxId"), "mine")
    return cursor ? nextPage : Response.json({ items: page(1), nextCursor: "second-page" })
  })
  const rendered: string[] = []
  const readMessages = api.messages
  t.mock.method(api, "messages", async (...args: Parameters<typeof api.messages>) => {
    const result = await readMessages(...args)
    // The row reads the timestamp after response validation. Exclude the first
    // read used to validate its type, and count all subsequent reads.
    for (const item of result.items) {
      const receivedAt = item.receivedAt
      let validated = false
      Object.defineProperty(item, "receivedAt", {
        get() {
          if (validated) rendered.push(item.id)
          validated = true
          return receivedAt
        },
      })
    }
    return result
  })
  window.localStorage.clear()
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => {
      root.unmount()
      finish(Response.json({ items: [] }))
    })
    client.clear()
  })
  let ms = 0
  let commits = 0
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <Profiler
          id="miniapp"
          onRender={(_id, _phase, duration) => {
            commits++
            ms += duration
          }}
        >
          <MiniAppPage />
        </Profiler>
      </QueryClientProvider>
    )
  )
  const rows = () => [...document.querySelectorAll("main button p:first-child")]
  const initial = page(1)
  const added = page(51)
  assert.deepEqual(
    rendered.splice(0),
    initial.map(({ id }) => id)
  )
  const firstRows = rows()
  assert.deepEqual(
    firstRows.map((row) => row.textContent),
    initial.map(({ subject }) => subject)
  )
  const input = document.querySelector<HTMLInputElement>('[role="searchbox"]')!
  assert.ok(input)
  const setInput = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!
  ms = commits = 0
  for (const value of ["L", "Le", "Let", "Lett", "Lette", "Letter"]) {
    await act(async () => {
      setInput.call(input, value)
      input.dispatchEvent(new Event("input", { bubbles: true }))
    })
  }
  assert.equal(input.value, "Letter")
  assert.ok(commits >= 6, "edits reached the controlled search field")
  assert.deepEqual(trace, [["", ""]])
  assert.deepEqual(rendered, [])
  t.diagnostic("Six edits: " + commits + " commits, " + ms.toFixed(2) + " ms, 0 rows rendered")

  ms = commits = 0
  const more = button("加载更多")
  await act(async () => more.click())
  assert.equal(button("加载中…").disabled, true)
  assert.deepEqual(rendered, [], "loading indicator leaves the first page alone")
  assert.deepEqual(trace, [
    ["", ""],
    ["", "second-page"],
  ])
  await act(async () => finish(Response.json({ items: added, nextCursor: "" })))
  assert.deepEqual(
    rendered,
    added.map(({ id }) => id)
  )
  const allRows = rows()
  assert.ok(
    firstRows.every((row, index) => row === allRows[index]),
    "old DOM nodes stay mounted"
  )
  assert.deepEqual(
    allRows.map((row) => row.textContent),
    initial.concat(added).map(({ subject }) => subject)
  )
  t.diagnostic("Append: " + commits + " commits, " + ms.toFixed(2) + " ms, 50 new rows rendered")
})
