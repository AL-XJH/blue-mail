// Run with jsdom on NODE_PATH and node --import ./scripts/dom/setup.mjs --test.
import assert from "node:assert/strict"
import { test } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { MemoryRouter } from "react-router-dom"
import { ProfilePage } from "../pages/profile"
import type { Contact } from "./api-types"
import { contactSuggestions } from "./compose-recipients"

function responseGate() {
  let release!: (response: Response) => void
  const pending = new Promise<Response>((resolve) => (release = resolve))
  return { pending, release }
}

function button(label: string) {
  const node = [...document.querySelectorAll("button")].find(
    (b) => b.textContent === label || b.getAttribute("aria-label") === label
  )
  assert.ok(node, label)
  return node
}
async function click(label: string) {
  const node = button(label)
  assert.ok(!node.matches(":disabled"), label)
  await act(async () => node.click())
}

test("a late save cannot replace a recreated contact or transfer selection to its new ID", async (t) => {
  const old: Contact = {
    id: "former",
    name: "Dispatch",
    email: "desk@example.test",
    note: "Morning",
    createdAt: "2026-01-01T00:00:00Z",
  }
  const retained = { ...old, id: "field", name: "Field", email: "field@example.test" }
  const submitted = { name: "Late edit", email: old.email, note: "Old shift" }
  const replacement = {
    ...old,
    id: "new",
    name: "Reception",
    note: "New shift",
    createdAt: "2026-01-02T00:00:00Z",
  }
  const final = { ...replacement, name: "Weekend reception" }
  const save = responseGate()
  const reconcile = responseGate()
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, gcTime: Infinity },
      mutations: { gcTime: Infinity },
    },
  })
  const desktop = Object.assign(new window.EventTarget(), { matches: true })
  Object.defineProperty(window, "matchMedia", { configurable: true, value: () => desktop })
  const root = createRoot(document.getElementById("root")!)
  const original = globalThis.FormData
  globalThis.FormData = window.FormData
  const directory = () => client.getQueryData<{ items: Contact[] }>(["contacts"])?.items ?? []
  const observed: string[][] = []
  const stop = client.getQueryCache().subscribe(({ query }) => {
    if (query.queryKey[0] === "contacts") observed.push(directory().map((item) => item.id))
  })
  t.after(async () => {
    stop()
    await act(async () => root.unmount())
    client.clear()
    globalThis.FormData = original
    window.close()
  })
  const writes: unknown[] = []
  let reads = 0
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    if (path === "/api/me")
      return Response.json({
        user: {
          id: "u",
          role: "user",
          displayName: "Desk",
          email: "operator@example.test",
          permissions: ["mail.access", "mail.contacts.manage"],
        },
      })
    if (path === "/api/public/settings") return Response.json({})
    if (path !== "/api/me/contacts") return Response.json({}, { status: 404 })
    if (init.method === "POST") {
      writes.push(JSON.parse(String(init.body)))
      return save.pending
    }
    reads++
    if (reads === 1) return Response.json({ items: [old, retained] })
    if (reads === 2) return Response.json({ items: [retained, replacement] })
    return reconcile.pending
  })
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/profile?tab=contacts"]}>
          <ProfilePage />
        </MemoryRouter>
      </QueryClientProvider>
    )
  )
  const waitFor = (check: () => void) =>
    t.waitFor(async () => {
      await act(async () => delay(0))
      check()
    })
  const select = (item: Contact) => "选择联系人 " + item.email
  await waitFor(() => button(select(old)))
  await click(select(old))
  await click(select(retained))
  assert.deepEqual(contactSuggestions(directory(), "dis"), [old])
  await click("编辑联系人 " + old.email)
  const form = document.querySelector<HTMLFormElement>('[role="dialog"] form')!
  form.querySelector<HTMLInputElement>('[name="name"]')!.value = submitted.name
  form.querySelector<HTMLTextAreaElement>('[name="note"]')!.value = submitted.note
  await click("保存修改")
  await waitFor(() => assert.deepEqual(writes, [submitted]))

  // A refresh sees another client's DELETE + POST before our original 201 arrives.
  await act(async () => {
    await client.invalidateQueries({ queryKey: ["contacts"] })
  })
  await waitFor(() =>
    assert.equal(button(select(replacement)).getAttribute("aria-checked"), "false")
  )
  assert.deepEqual(contactSuggestions(directory(), "rec"), [replacement])
  observed.length = 0
  await act(async () => save.release(Response.json({ ...old, ...submitted }, { status: 201 })))
  await waitFor(() => {
    assert.equal(reads, 3)
    assert.equal(document.querySelector('[role="dialog"]'), null)
    assert.equal(button("导出已选").disabled, true)
  })
  assert.deepEqual(directory(), [retained, replacement])
  await act(async () => reconcile.release(Response.json({ items: [retained, final] })))
  await waitFor(() => assert.equal(button("导出已选").disabled, false))
  assert.ok(observed.length > 0)
  for (const ids of observed)
    assert.deepEqual(ids, [retained.id, final.id], "no transient return of the old ID")
  assert.deepEqual(contactSuggestions(directory(), "late"), [])
  assert.deepEqual(contactSuggestions(directory(), "week"), [final])
  assert.equal(button(select(retained)).getAttribute("aria-checked"), "true")
  assert.equal(button(select(final)).getAttribute("aria-checked"), "false")
  const files: Blob[] = []
  t.mock.method(URL, "createObjectURL", (file: Blob) => {
    files.push(file)
    return "blob:selection"
  })
  t.mock.method(window.HTMLAnchorElement.prototype, "click", () => {})
  await click("导出已选")
  await click("下载 vCard (.vcf)")
  assert.equal(files.length, 1)
  assert.deepEqual(
    (await files[0].text()).split("\r\n").filter((line) => line.startsWith("EMAIL:")),
    ["EMAIL:" + retained.email]
  )
  assert.equal(reads, 3)
  assert.deepEqual(writes, [submitted])
})
