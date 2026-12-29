// Run with jsdom on NODE_PATH and node --import ./scripts/dom/setup.mjs --test.
import assert from "node:assert/strict"
import { test } from "node:test"
import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { api, type Contact } from "./api"
import { contactSuggestions } from "./compose-recipients"
import { contactsToVCard } from "./contact-vcard"
import { writeContact } from "./profile-cache"
import { persistQueryCache, restoreQueryCache } from "./query-cache"

function deferredResponse() {
  let release!: (response: Response) => void
  const promise = new Promise<Response>((resolve) => (release = resolve))
  return { promise, release }
}

function submittedFields({ name, email, note }: Contact) {
  return { name, email, note }
}

test("out-of-order contact save receipts reconcile suggestions and the saved directory", async (t) => {
  const path = "/api/me/contacts"
  const queryKey = ["contacts"]
  const original: Contact = {
    id: "dispatch",
    email: "dispatch@example.test",
    name: "Dispatch original",
    note: "Old shift",
    createdAt: "2026-01-01T00:00:00Z",
  }
  const earlier = { ...original, name: "Dispatch earlier edit", note: "First change" }
  const newer = { ...original, name: "Dispatch afternoon", note: "Second change" }
  const teammate = { ...original, id: "field", email: "field@example.test", name: "Dispatch field" }
  const oldSave = deferredResponse()
  const newSave = deferredResponse()
  const oldRead = deferredResponse()
  const freshRead = deferredResponse()
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity, gcTime: Infinity } },
  })
  persistQueryCache(client)
  client.setQueryData(queryKey, { items: [original] })
  const writes: unknown[] = []
  let reads = 0
  t.mock.method(globalThis, "fetch", (target: string, init: RequestInit) => {
    assert.equal(target, path)
    if (init.method === "POST") {
      writes.push(JSON.parse(String(init.body)))
      return writes.length === 1 ? oldSave.promise : newSave.promise
    }
    reads++
    assert.ok(reads <= 2, "one background read and one reconciliation read")
    return reads === 1 ? oldRead.promise : freshRead.promise
  })
  const directory = new QueryObserver(client, { queryKey, queryFn: api.contacts })
  const suggestions: string[][] = []
  const unsubscribe = directory.subscribe(({ data }) => {
    suggestions.push(contactSuggestions(data?.items ?? [], "dispatch").map(({ name }) => name))
  })
  t.after(() => {
    for (const { release } of [oldSave, newSave, oldRead, freshRead])
      release(Response.json({}, { status: 503 }))
    unsubscribe()
    client.clear()
    window.close()
  })

  const first = writeContact(client, () => api.createContact(submittedFields(earlier)))
  const second = writeContact(client, () => api.createContact(submittedFields(newer)))
  await t.waitFor(() =>
    assert.deepEqual(writes, [submittedFields(earlier), submittedFields(newer)])
  )
  newSave.release(Response.json(newer, { status: 201 }))
  await second
  assert.deepEqual(directory.getCurrentResult().data?.items, [newer])
  assert.equal(reads, 0, "an uncontended cache merge needs no directory request")
  suggestions.length = 0

  const background = directory.refetch()
  await t.waitFor(() => assert.equal(reads, 1))
  oldSave.release(Response.json(earlier, { status: 201 }))
  await first
  await t.waitFor(() => assert.equal(reads, 2))
  await background
  assert.deepEqual(directory.getCurrentResult().data?.items, [newer])
  freshRead.release(Response.json({ items: [newer, teammate] }))
  await t.waitFor(() =>
    assert.deepEqual(directory.getCurrentResult().data?.items, [newer, teammate])
  )
  oldRead.release(Response.json({ items: [original] }))
  // Let the cancelled HTTP request finish parsing before taking a new snapshot.
  await new Promise<void>((resolve) => setImmediate(resolve))

  assert.ok(suggestions.length > 0)
  for (const names of suggestions) {
    assert.ok(names.includes(newer.name), "the confirmed suggestion must remain visible")
    assert.ok(!names.includes(earlier.name) && !names.includes(original.name))
  }
  window.dispatchEvent(new window.Event("pagehide"))
  const restored = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } })
  t.after(() => restored.clear())
  restoreQueryCache(restored)
  const items = restored.getQueryData<{ items: Contact[] }>(queryKey)?.items
  assert.deepEqual(items, [newer, teammate])
  assert.deepEqual(
    contactsToVCard(items ?? [])
      .split("\r\n")
      .filter((line) => line.startsWith("FN:") || line.startsWith("NOTE:")),
    ["FN:" + newer.name, "FN:" + teammate.name]
  )
  assert.equal(reads, 2)
})
