// With jsdom on NODE_PATH, run node --import ./scripts/dom/setup.mjs --test.
import assert from "node:assert/strict"
import { test } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { Link, MemoryRouter, Route, Routes } from "react-router-dom"
import { AuthGuard } from "../components/auth-guard"
import { ComposeDialog } from "../components/mail-compose-dialog"
import { useMe } from "../hooks/use-me"
import { ProfilePage } from "../pages/profile"
import type { Contact, Mailbox, User } from "./api-types"
import { persistQueryCache, restoreQueryCache } from "./query-cache"
import { ApiError } from "./ui-errors"

const path = "/api/me/contacts"
const key = ["contacts"]
const permission = "mail.contacts.manage"
const previous: Contact = {
  id: "original-desk",
  name: "Dispatch original",
  email: "dispatch@example.test",
  note: "Former routing instructions",
  createdAt: "2026-01-01T00:00:00Z",
}
const draft = { name: "Dispatch delayed", email: previous.email, note: "Unconfirmed edit" }
const current: Contact = {
  ...previous,
  id: "current-desk",
  name: "Dispatch current",
  email: "current-dispatch@example.test",
  note: "Current routing instructions",
}
const mailbox: Mailbox = {
  id: "mailbox",
  userId: "operator",
  domainId: "example",
  address: "operator@example.test",
  localPart: "operator",
  displayName: "Operator",
  quotaMb: 50,
  status: "active",
  createdAt: previous.createdAt,
}

function Composer() {
  const user = useMe().data?.user
  return (
    <ComposeDialog
      mailbox={mailbox}
      open
      canSend
      canManageDrafts={false}
      canSchedule={false}
      canManageSignatures={false}
      canUseContacts={user?.permissions.includes(permission) ?? false}
      onOpenChange={() => {}}
      onSent={() => assert.fail("autocomplete must not send mail")}
    />
  )
}

test("contact permission changes evict the directory and reject an old save receipt after access returns", async (t) => {
  Object.assign(globalThis, { DOMParser: window.DOMParser, localStorage: window.localStorage })
  window.matchMedia = () =>
    Object.assign(new window.EventTarget(), { matches: true }) as MediaQueryList
  const originalFormData = globalThis.FormData
  globalThis.FormData = window.FormData
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 60_000, gcTime: Infinity },
      mutations: { gcTime: Infinity },
    },
  })
  const root = createRoot(document.getElementById("root")!)
  let releaseBody!: () => void
  const bodyGate = new Promise<void>((resolve) => (releaseBody = resolve))
  t.after(async () => {
    releaseBody()
    await act(async () => root.unmount())
    client.clear()
    globalThis.FormData = originalFormData
    window.close()
  })
  const basePermissions: User["permissions"] = ["mail.access", "mail.messages.send"]
  let allowed = true
  let directory = previous
  const reads: string[] = []
  let readingSave = false
  const writes: unknown[] = []
  t.mock.method(globalThis, "fetch", async (url: string, init: RequestInit) => {
    if (url === "/api/me")
      return Response.json({
        user: {
          id: mailbox.userId,
          role: "user",
          email: mailbox.address,
          displayName: mailbox.displayName,
          permissions: allowed ? [...basePermissions, permission] : basePermissions,
        },
      })
    if (url === "/api/public/settings") return Response.json({})
    if (url !== path) return Response.json({}, { status: 404 })
    if (init.method !== "POST") {
      reads.push(allowed ? directory.id : "without permission")
      return allowed ? Response.json({ items: [directory] }) : Response.json({}, { status: 403 })
    }
    writes.push(JSON.parse(String(init.body)))
    const response = Response.json({ ...previous, ...draft }, { status: 201 })
    const read = response.text.bind(response)
    response.text = async () => {
      readingSave = true
      await bodyGate
      return read()
    }
    return response
  })
  persistQueryCache(client)
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/profile?tab=contacts"]}>
          <AuthGuard>
            <Link to="/compose">Compose</Link>
            <Routes>
              <Route path="/profile" element={<ProfilePage />} />
              <Route path="/compose" element={<Composer />} />
            </Routes>
          </AuthGuard>
        </MemoryRouter>
      </QueryClientProvider>
    )
  )
  const waitFor = (check: () => void) =>
    t.waitFor(async () => {
      await act(async () => delay(0))
      check()
    }, { timeout: 5000 })
  const button = (label: string) =>
    [...document.querySelectorAll("button")].find(
      (item) => item.getAttribute("aria-label") === label || item.textContent === label
    )
  const click = async (label: string) => {
    const item = button(label)
    assert.ok(item && !item.disabled, label)
    await act(async () => item.click())
  }
  const snapshot = () => {
    window.dispatchEvent(new window.Event("pagehide"))
    const restored = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } })
    restoreQueryCache(restored)
    const data = restored.getQueryData(key)
    restored.clear()
    return data
  }
  await waitFor(() => assert.ok(button("编辑联系人 " + previous.email)))
  assert.deepEqual(snapshot(), { items: [previous] })
  await click("编辑联系人 " + previous.email)
  const form = document.querySelector('[role="dialog"] form')!
  form.querySelector<HTMLInputElement>('input[name="name"]')!.value = draft.name
  form.querySelector<HTMLTextAreaElement>("textarea")!.value = draft.note
  await click("保存修改")
  await waitFor(() => assert.ok(readingSave))
  const [save] = client.getMutationCache().getAll()
  assert.equal(save.state.status, "pending")
  assert.ok(reads.includes(previous.id))

  const refreshIdentity = () =>
    act(async () => client.invalidateQueries({ queryKey: ["me"], exact: true }))
  allowed = false
  await refreshIdentity()
  assert.equal(button("联系人管理"), undefined)
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.equal(client.getQueryData(key), undefined)
  assert.equal(snapshot(), undefined)

  await act(async () => document.querySelector<HTMLAnchorElement>('a[href="/compose"]')!.click())
  const recipient = () => document.querySelector<HTMLInputElement>('input[name="to"]')
  const suggested = () =>
    [...document.querySelectorAll('[role="option"]')].map((item) => item.textContent)
  const typeRecipient = (value: string) => {
    const input = recipient()
    assert.ok(input)
    return act(async () => {
      input.focus()
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value)
      input.dispatchEvent(new Event("input", { bubbles: true }))
    })
  }
  await waitFor(() => assert.ok(recipient()))
  const readsBeforeTyping = reads.slice()
  await typeRecipient("disp")
  assert.deepEqual(suggested(), [])
  assert.deepEqual(reads, readsBeforeTyping)

  directory = current
  allowed = true
  await refreshIdentity()
  await typeRecipient("dispa")
  await waitFor(() => assert.deepEqual(suggested(), [current.name + current.email]))
  await act(async () => releaseBody())
  await waitFor(() => assert.equal(save.state.status, "error"))
  assert.ok(save.state.error instanceof ApiError)
  assert.equal(save.state.error.status, 401)
  assert.deepEqual(suggested(), [current.name + current.email])
  assert.deepEqual(client.getQueryData(key), { items: [current] })
  assert.deepEqual(snapshot(), { items: [current] })
  assert.deepEqual(writes, [draft])
  assert.deepEqual(reads, [...readsBeforeTyping, current.id])
})
