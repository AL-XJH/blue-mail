import { after, test } from "node:test"
import assert from "node:assert/strict"
import "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
const { useAddressList } = await import("@/hooks/use-admin-address-list")
after(() => window.close())

async function mount(t, items, domains) {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  let current
  function Directory({ items, domains }) {
    current = useAddressList(items, domains)
    return h("output", null, current.filters.count)
  }
  const render = (items, domains) => act(async () => root.render(h(Directory, { items, domains })))
  await render(items, domains)
  return {
    render,
    search: (text) => act(async () => current.filters.onSearch(text)),
    filter: (status) => act(async () => current.filters.onStatusChange(status)),
    rows: () => current.slice.rows.map((row) => row.id),
    count: () => current.filters.count,
  }
}

test("alias searches reuse the directory until a domain or row changes", async (t) => {
  let reads = 0
  const items = Array.from({ length: 10000 }, (_, index) => ({
    id: String(index),
    source: "team" + index + "@example.org",
    domainId: "domain",
    enabled: index % 2 === 0,
    get destination() {
      reads++
      return "Member" + index + "@Example.net"
    },
  }))
  const domains = new Map([["domain", "Alias.Example.org"]])
  const list = await mount(t, items, domains)
  await list.filter("disabled")
  assert.equal(list.count(), 5000)
  assert.equal(reads, 0)
  await list.search("member9")
  reads = 0
  const start = performance.now()
  for (const keyword of [
    "member99",
    "member999",
    "member9999",
    "alias.example",
    "example.orgmember",
    "member9999",
  ]) {
    await list.search(keyword)
    if (keyword === "example.orgmember") assert.equal(list.count(), 0)
  }
  t.diagnostic(
    "6 searches in 10k aliases, ms=" +
      (performance.now() - start).toFixed(1) +
      ", destination reads=" +
      reads
  )
  assert.deepEqual(list.rows(), ["9999"])
  await list.filter("active")
  assert.equal(list.count(), 0)
  assert.equal(reads, 0)
  await list.search("renamed")
  assert.equal(list.count(), 0)
  const renamed = new Map([["domain", "Renamed.example.org"]])
  await list.render(items, renamed)
  assert.equal(list.count(), 5000)
  await list.render([{ ...items[0], domainId: "other" }], renamed)
  assert.equal(list.count(), 0)
})

test("domain diagnostics and mailbox owners are searchable beyond the first page", async (t) => {
  const items = Array.from({ length: 101 }, (_, index) => ({
    id: String(index),
    name: "site" + index + ".example.org",
    status: "active",
    dkimSelector: "Key" + index,
    dnsStatus: index === 100 ? "error" : "ok",
  }))
  const list = await mount(t, items)
  for (const word of ["key100", "error", "未通过"]) {
    await list.search(word)
    assert.deepEqual(list.rows(), ["100"])
  }
  await list.render([
    {
      id: "m",
      address: "info@example.org",
      userId: "Owner-ID",
      userEmail: "Staff@example.org",
      displayName: "Sales",
      status: "active",
    },
  ])
  for (const word of ["owner-id", "staff", "sales", "info"]) {
    await list.search(word)
    assert.deepEqual(list.rows(), ["m"])
  }
})
