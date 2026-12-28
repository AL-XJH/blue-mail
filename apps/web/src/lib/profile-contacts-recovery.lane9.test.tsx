// NODE_PATH=<jsdom dependencies> node --import ./scripts/dom/setup.mjs --test src/lib/profile-contacts-recovery.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test, type TestContext } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { MemoryRouter } from "react-router-dom"
import { ProfilePage } from "../pages/profile"
import type { Contact } from "./api"
import { contactSuggestions } from "./compose-recipients"

const original = globalThis.FormData
const desktop = Object.assign(new window.EventTarget(), { matches: true })
Object.defineProperty(window, "matchMedia", { configurable: true, value: () => desktop })
globalThis.FormData = window.FormData
after(() => {
  globalThis.FormData = original
  window.close()
})

const contact: Contact = {
  id: "dispatch",
  email: "dispatch@example.test",
  name: "Dispatch",
  note: "morning",
  createdAt: "2026-01-01T00:00:00Z",
}
const directory = "/api/me/contacts"
const list = (items: Contact[]) => Response.json({ items })
function pendingResponse() {
  let release!: (response: Response) => void
  const promise = new Promise<Response>((resolve) => {
    release = resolve
  })
  return { promise, release }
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
async function waitFor(condition: () => boolean, message: string) {
  const end = Date.now() + 3000
  while (!condition()) {
    assert.ok(Date.now() < end, message)
    await act(async () => delay(10))
  }
}
const visible = (text: string) =>
  document.querySelector("main")?.textContent?.includes(text) ?? false
const waitForText = (text: string) => waitFor(() => visible(text), text)

async function profile(t: TestContext, responses: (Response | Promise<Response>)[]) {
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, staleTime: 10_000, gcTime: Infinity },
      mutations: { gcTime: Infinity },
    },
  })
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const requests: string[] = []
  const writes: unknown[] = []
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    const method = init.method ?? "GET"
    if (path === "/api/public/settings" && method === "GET") return Response.json({})
    requests.push(method + " " + path)
    if (init.body) writes.push(JSON.parse(String(init.body)))
    if (path === "/api/me")
      return Response.json({
        user: {
          id: "u",
          role: "user",
          displayName: "Operator",
          email: "op@example.test",
          permissions: ["mail.access", "mail.contacts.manage"],
        },
      })
    if (path === "/api/me/api-tokens") return Response.json({ items: [] })
    return responses.shift() ?? Response.json({}, { status: 404 })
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
  function suggestions() {
    const data = client.getQueryData<{ items: Contact[] }>(["contacts"])
    assert.ok(data)
    return contactSuggestions(data.items, "dis")
  }
  return { client, requests, writes, suggestions }
}

function fillDraft() {
  const form = document.querySelector<HTMLFormElement>("main form")!
  const email = form.querySelector<HTMLInputElement>('[name="email"]')!
  email.value = contact.email
  form.querySelector<HTMLInputElement>('[name="name"]')!.value = contact.name
  form.querySelector<HTMLTextAreaElement>("textarea")!.value = contact.note
  return { form, email }
}

test("failed directory blocks implicit upserts, retries once and keeps a confirmed save across profile tabs", async (t) => {
  const retry = pendingResponse()
  const { requests, writes, suggestions } = await profile(t, [
    Response.json({}, { status: 503 }),
    retry.promise,
    Response.json(contact, { status: 201 }),
  ])
  await waitForText("联系人加载失败")
  assert.ok(!visible("暂无联系人"))
  assert.ok(button("导出").disabled)
  const { form, email } = fillDraft()
  await act(async () => form.requestSubmit())
  assert.deepEqual(requests, ["GET /api/me", "GET " + directory])
  await click("无法核对邮箱，重新加载联系人")
  await waitForText("正在核对邮箱…")
  assert.ok(button("正在核对邮箱…").disabled)
  await act(async () => form.requestSubmit())
  assert.deepEqual(writes, [])
  await act(async () => retry.release(list([])))
  await waitForText("暂无联系人")
  assert.equal(visible("联系人加载失败"), false)
  assert.equal(email.value, contact.email)
  await click("保存联系人")
  await waitForText(contact.email)
  assert.equal(email.value, "")
  assert.deepEqual(writes, [{ email: contact.email, name: contact.name, note: contact.note }])
  await click("API Token")
  await waitForText("暂无 API Token")
  assert.ok(!visible(contact.email))
  await click("联系人管理")
  await waitForText(contact.email)
  assert.deepEqual(suggestions(), [contact])
  assert.deepEqual(requests, [
    "GET /api/me",
    "GET " + directory,
    "GET " + directory,
    "POST " + directory,
    "GET /api/me/api-tokens",
  ])
})

test("an unconfirmed delete keeps the selection, and a late refresh cannot resurrect a confirmed removal", async (t) => {
  const stale = pendingResponse()
  const { client, requests, suggestions } = await profile(t, [
    list([contact]),
    Response.json({ ok: false }),
    stale.promise,
    Response.json({ ok: true }),
    list([]),
  ])
  await waitForText(contact.email)
  await click("选择联系人 " + contact.email)
  await click("删除联系人 " + contact.email)
  await click("删除联系人")
  await waitFor(
    () =>
      !client.isMutating() &&
      !!document.querySelector('[role="dialog"] button[type="submit"]:enabled'),
    "delete retry"
  )
  assert.ok(document.querySelector('[role="dialog"]')?.textContent?.includes(contact.email))
  assert.ok(visible("复制已选邮箱（1）"))
  assert.deepEqual(suggestions(), [contact])
  await act(async () => {
    void client.invalidateQueries({ queryKey: ["contacts"] })
  })
  await waitForText("正在核对邮箱…")
  await click("删除联系人")
  await waitForText("暂无联系人")
  await act(async () => stale.release(list([contact])))
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.ok(!visible(contact.email) && !visible("复制已选邮箱"))
  assert.deepEqual(suggestions(), [])
  const del = "DELETE " + directory + "/" + contact.id
  assert.deepEqual(requests, [
    "GET /api/me",
    "GET " + directory,
    del,
    "GET " + directory,
    del,
    "GET " + directory,
  ])
})
