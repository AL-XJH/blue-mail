import { test } from "node:test"
import assert from "node:assert/strict"
import { input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { default: BlockedSection } = await import("@/components/profile-blocked")
const ready = { isPending: false, isError: false, isFetching: false, refetch: async () => {} }
const empty = []
const noop = () => {}
const search = () => document.querySelector('[aria-label="搜索拦截名单"]')
const rows = () => [...document.querySelectorAll('ul[aria-label="拦截名单"] li')]

function mount(t) {
  const client = new QueryClient()
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  return async (items, mailboxes = empty, allowedItems = empty) =>
    act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(BlockedSection, {
            items,
            allowedItems,
            blockedStatus: ready,
            allowedStatus: ready,
            mailboxes,
            mailboxId: "all",
            onMailboxChange: noop,
            allowedMailboxId: "all",
            onAllowedMailboxChange: noop,
          })
        )
      )
    )
}

const rule = (id, mailboxId, reason) => ({
  id,
  mailboxId,
  email: id + "@example.org",
  reason,
  createdAt: "2026-11-01T00:00:00Z",
})

test("continuous sender search reads each rule's text only once", async (t) => {
  const render = mount(t)
  let reads = 0
  const items = Array.from({ length: 4000 }, (_, i) => ({
    ...rule(String(i), "retired", ""),
    get reason() {
      reads++
      return "Newsletter"
    },
  }))
  await render(items)
  const before = reads
  const start = performance.now()
  for (const term of ["z", "zz", "zzz", "zzzz", "zzzzz"]) {
    await input(search(), term)
    assert.equal(rows().length, 0)
  }
  const elapsed = (performance.now() - start).toFixed(1)
  t.diagnostic(
    reads - before + " rule reason reads across five input events in " + elapsed + " ms (JSDOM)"
  )
  assert.equal(reads - before, items.length)
})

test("sender search combines fields and refreshes mailbox labels and rules", async (t) => {
  const render = mount(t)
  const items = [rule("global", "", "Newsletter"), rule("scoped", "inbox", "Newsletter")]
  const allowedItems = [rule("allowed", "inbox", "Weekly digest")]
  await render(items, [{ id: "inbox", address: "old@example.org" }], allowedItems)
  await input(search(), "  SCOPED   newsletter old@example.org ")
  assert.equal(rows().length, 1)
  assert.match(rows()[0].textContent, /scoped@example.org/)
  await input(document.querySelector('[aria-label="搜索白名单"]'), "digest old@example.org")
  assert.equal(document.querySelectorAll('ul[aria-label="白名单"] li').length, 1)
  await render(items, [{ id: "inbox", address: "new@example.org" }], allowedItems)
  assert.equal(rows().length, 0)
  assert.equal(document.querySelectorAll('ul[aria-label="白名单"] li').length, 0)
  await input(search(), "newsletter new@example.org")
  assert.equal(rows().length, 1)
  await render([items[0], rule("scoped", "inbox", "Updated")])
  assert.equal(rows().length, 0)
  await input(search(), "updated 未知邮箱")
  assert.equal(rows().length, 1)
  const scope = document.querySelector('[aria-label="筛选拦截名单适用范围"]')
  await act(async () => {
    scope.value = ""
    scope.dispatchEvent(new Event("change", { bubbles: true }))
  })
  assert.equal(rows().length, 0)
  await input(search(), "全部邮箱 newsletter")
  assert.equal(rows().length, 1)
  assert.match(rows()[0].textContent, /global@example.org/)
  await input(search(), "   ")
  assert.equal(rows().length, 1)
})
