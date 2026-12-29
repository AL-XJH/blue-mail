// node --import ./scripts/dom/setup.mjs --test src/lib/admin-activity-render.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { act, Profiler } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider, type InfiniteData } from "@tanstack/react-query"
import { AdminMessagesSection } from "../components/admin-messages"
import { AdminSendAuditSection } from "../components/admin-send-audit"

const viewport = Object.assign(new window.EventTarget(), { matches: true })
window.matchMedia = () => viewport as MediaQueryList
after(() => window.close())

async function waitFor(label: string, ready: () => boolean) {
  const end = performance.now() + 3000
  while (!ready()) {
    if (performance.now() > end) assert.fail("timed out waiting for " + label)
    await act(async () => delay(10))
  }
}
function button(text: string) {
  return [...document.querySelectorAll("button")].find((b) => b.textContent === text)
}
async function click(text: string) {
  const target = button(text)
  assert.ok(target && !target.disabled, text)
  await act(async () => target.click())
}
function activity(i: number) {
  const stamp = "2026-03-02T11:00:00Z"
  return {
    id: "item-" + i,
    mailboxAddress: "box-" + i + "@example.test",
    from: "sender@example.test",
    subject: "Report " + i,
    snippet: "",
    to: [],
    cc: [],
    isRead: false,
    isStarred: false,
    receivedAt: stamp,
    folder: "Inbox",
    createdAt: stamp,
    event: "delivered",
    recipients: ["reader@example.test"],
  }
}

for (const section of ["messages", "send-audit"]) {
  test(
    section + " preserves 50 rendered rows during page failure, retry and search input",
    async (t) => {
      const client = new QueryClient({
        defaultOptions: { queries: { gcTime: Infinity, retry: false, staleTime: Infinity } },
      })
      const root = createRoot(document.getElementById("root")!)
      t.after(async () => {
        await act(async () => root.unmount())
        client.clear()
        viewport.matches = true
      })
      const requests: string[] = []
      const path = "/api/admin/" + section
      const next = path + "?cursor=A%2BB%26C"
      const rows = Array.from({ length: 50 }, (_, i) => activity(i))
      let resume!: (response: Response) => void
      const pending = new Promise<Response>((resolve) => {
        resume = resolve
      })
      t.mock.method(globalThis, "fetch", async (url: string) => {
        requests.push(url)
        if (url === path) return Response.json({ items: rows, nextCursor: "A+B&C" })
        if (url === next)
          return requests.length === 2 ? Response.json({ error: "busy" }, { status: 503 }) : pending
        return Response.json({ items: [activity(99)] })
      })
      let duration = 0
      let commits = 0
      await act(async () =>
        root.render(
          <QueryClientProvider client={client}>
            <Profiler
              id={section}
              onRender={(_id, _phase, ms) => {
                duration += ms
                commits++
              }}
            >
              {section === "messages" ? (
                <AdminMessagesSection userId="admin" canRead={false} canDownload={false} />
              ) : (
                <AdminSendAuditSection />
              )}
            </Profiler>
          </QueryClientProvider>
        )
      )
      const count = () => document.querySelectorAll("tbody tr").length
      await waitFor("first page", () => count() === 50)
      assert.deepEqual(requests, [path])
      // Observe reads on the actual cached objects without replacing the array or
      // changing identity. Both layouts display the mailbox for each row.
      const data = client.getQueriesData<InfiniteData<{ items: ReturnType<typeof activity>[] }>>({
        queryKey: ["admin", section],
      })
      assert.equal(data.length, 1)
      const touched = new Set<string>()
      for (const item of data[0][1]!.pages[0].items) {
        const address = item.mailboxAddress
        Object.defineProperty(item, "mailboxAddress", {
          get() {
            touched.add(item.id)
            return address
          },
        })
      }
      async function resize(desktop: boolean) {
        await act(async () => {
          viewport.matches = desktop
          viewport.dispatchEvent(new window.Event("change"))
        })
      }
      // A real layout switch is the positive control for the row counter.
      await resize(false)
      assert.equal(count(), 0)
      assert.deepEqual(touched, new Set(rows.map((row) => row.id)))
      touched.clear()
      await resize(true)
      assert.equal(count(), 50)
      assert.equal(touched.size, 50)
      touched.clear()
      commits = duration = 0
      await click("加载更多")
      await waitFor("retry action", () => !!button("重试加载更多"))
      assert.equal(count(), 50)
      assert.equal(touched.size, 0)
      await click("重试加载更多")
      await waitFor(
        "pending page",
        () => !!document.querySelector('button[aria-label="刷新"]:disabled')
      )
      assert.deepEqual(requests, [path, next, next])
      assert.equal(touched.size, 0)
      t.diagnostic(
        "Failure and pending retry took " +
          commits +
          " commits, " +
          duration.toFixed(2) +
          " ms React render time"
      )
      await act(async () => resume(Response.json({ items: [activity(50)] })))
      await waitFor("appended row", () => count() === 51)
      assert.ok(document.body.textContent?.includes(activity(50).mailboxAddress))
      t.diagnostic("Appending one result read " + touched.size + " existing rows")
      assert.ok(!button("加载更多"))
      touched.clear()
      commits = duration = 0
      const input = document.querySelector<HTMLInputElement>("input:not([type=date])")!
      for (const value of ["a", "ab", "abc", "abc+d"]) {
        await act(async () => {
          Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(
            input,
            value
          )
          input.dispatchEvent(new Event("input", { bubbles: true }))
        })
        assert.equal(input.value, value)
      }
      t.diagnostic(
        commits +
          " commits for typing, " +
          touched.size +
          " existing rows read, " +
          duration.toFixed(2) +
          " ms React render time"
      )
      assert.ok(commits >= 4)
      assert.equal(touched.size, 0)
      assert.equal(count(), 51)
      assert.deepEqual(requests, [path, next, next])
      await waitFor("debounced result", () => count() === 1)
      const filter = section === "messages" ? "q" : "messageId"
      assert.deepEqual(requests, [path, next, next, path + "?" + filter + "=abc%2Bd"])
      assert.ok(document.body.textContent?.includes(activity(99).mailboxAddress))
    }
  )
}
