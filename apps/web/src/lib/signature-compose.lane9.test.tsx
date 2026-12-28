// NODE_PATH=<jsdom dependencies> node --import ./scripts/dom/setup.mjs --test src/lib/signature-compose.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import type { Editor } from "@tiptap/core"
import { act, type ReactNode } from "react"
import { createRoot } from "react-dom/client"
import { MemoryRouter } from "react-router-dom"
import { ComposeDialog } from "../components/mail-compose-dialog"
import { ProfilePage } from "../pages/profile"
import type { Mailbox, MailSignature, SendPayload } from "./api"

globalThis.DOMParser = window.DOMParser
window.HTMLElement.prototype.scrollIntoView = () => {}
// Tiptap scrolls to the selection after inserting a signature. jsdom has no range layout.
window.Range.prototype.getClientRects ??= () => Object.assign([], { item: () => null })
window.Range.prototype.getBoundingClientRect ??= () => new window.DOMRect()
const desktop = Object.assign(new window.EventTarget(), { matches: true })
Object.defineProperty(window, "matchMedia", { value: () => desktop })
Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
after(() => window.close())

const mailbox: Mailbox = {
  id: "box",
  address: "desk@example.test",
  userId: "desk",
  domainId: "example",
  localPart: "desk",
  displayName: "Desk",
  quotaMb: 50,
  status: "active",
  createdAt: "2026-01-01T00:00:00Z",
}
const old: MailSignature = {
  id: "old",
  mailboxId: mailbox.id,
  name: "Old",
  content: "Retired office",
  isDefault: true,
  createdAt: mailbox.createdAt,
  updatedAt: mailbox.createdAt,
}
const next = { ...old, id: "next", name: "Next", content: "New office & team" }
const signatures = "/api/me/signatures"
const lookup = signatures + "/default?mailboxId=box"
const key = ["signature", "default", mailbox.id]

function pendingLookup() {
  let reply!: (response: Response) => void
  const response = new Promise<Response>((resolve) => {
    reply = resolve
  })
  return { response, resolve: (signature: MailSignature) => reply(Response.json({ signature })) }
}
async function waitFor(condition: () => boolean, description: string) {
  const end = Date.now() + 3000
  while (!condition()) {
    assert.ok(Date.now() < end, description)
    await act(async () => delay(10))
  }
}
function button(label: string) {
  return [...document.querySelectorAll("button")].find(
    (b) => b.getAttribute("aria-label") === label || b.textContent === label
  )
}
async function click(label: string) {
  const node = button(label)
  assert.ok(node && !node.disabled, label)
  await act(async () => node.click())
}
async function fill(name: string, value: string) {
  const input = document.querySelector<HTMLInputElement>('input[name="' + name + '"]')
  assert.ok(input, name)
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value)
    input.dispatchEvent(new Event("input", { bubbles: true }))
  })
}

test("late default signature lookups preserve compose edits and allow inserting the updated signature", async (t) => {
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, gcTime: Infinity },
      mutations: { gcTime: Infinity },
    },
  })
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const previous = pendingLookup()
  const current = pendingLookup()
  const requests: string[] = []
  const sent: SendPayload[] = []
  const delivered: string[] = []
  let promoted = false
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    if (path === "/api/me")
      return Response.json({
        user: {
          id: mailbox.userId,
          role: "user",
          displayName: mailbox.displayName,
          email: mailbox.address,
          permissions: ["mail.access", "mail.signatures.manage", "mail.messages.send"],
        },
      })
    if (path === "/api/public/settings") return Response.json({})
    if (path === "/api/mail/mailboxes?owned=1") return Response.json({ items: [mailbox] })
    requests.push((init.method ?? "GET") + " " + path)
    if (path === signatures)
      return Response.json({
        items: [
          { ...old, isDefault: !promoted },
          { ...next, isDefault: promoted },
        ],
      })
    if (path === signatures + "/next/default" && init.method === "POST") {
      promoted = true
      return Response.json(next)
    }
    if (path === lookup) return promoted ? current.response : previous.response
    if (path === "/api/mail/send" && init.method === "POST") {
      const body: SendPayload = JSON.parse(String(init.body))
      sent.push(body)
      return Response.json({ id: "sent", mailboxId: body.mailboxId, to: body.to }, { status: 201 })
    }
    return Response.json({}, { status: 404 })
  })
  const render = (view: ReactNode) =>
    act(async () => root.render(<QueryClientProvider client={client}>{view}</QueryClientProvider>))
  const compose = () => (
    <ComposeDialog
      mailbox={mailbox}
      open
      canSend
      canManageDrafts={false}
      canSchedule={false}
      canManageSignatures
      canUseContacts={false}
      onOpenChange={() => {}}
      onSent={(kind, id) => delivered.push(kind + "/" + id)}
    />
  )
  await render(compose())
  await waitFor(() => requests.includes("GET " + lookup), "first default lookup started")
  // Leave the first composer while its response is still pending.
  await render(
    <MemoryRouter initialEntries={["/profile?tab=signatures"]}>
      <ProfilePage />
    </MemoryRouter>
  )
  await waitFor(() => !!button("设为默认"), "profile signature list")
  await click("设为默认")
  await waitFor(
    () =>
      client
        .getQueryData<{ items: MailSignature[] }>(["signatures"])
        ?.items.find((signature) => signature.isDefault)?.id === next.id,
    "profile shows the updated default"
  )
  await render(compose())
  await waitFor(
    () => requests.filter((request) => request === "GET " + lookup).length === 2,
    "new composer starts a fresh lookup"
  )
  const editor = () =>
    document.querySelector<HTMLElement & { editor: Editor }>(
      '[contenteditable="true"][aria-label="正文"]'
    )?.editor
  await waitFor(() => !!editor()?.isInitialized, "body editor mounted")
  const bodyEditor = editor()!
  assert.ok(button("签名")?.disabled, "signature unavailable while lookup is pending")
  await fill("to", "reader@example.test")
  await fill("subject", "Updated hours")
  await act(async () => {
    bodyEditor.commands.insertContent("Changes inside")
  })
  const typedBody = bodyEditor.getHTML()
  assert.equal(bodyEditor.getText(), "Changes inside")

  await act(async () => current.resolve(next))
  await waitFor(() => button("签名")?.disabled === false, "updated signature can be inserted")
  await act(async () => previous.resolve(old))
  assert.deepEqual(client.getQueryData(key), { signature: next })
  assert.equal(editor(), bodyEditor)
  assert.equal(bodyEditor.getHTML(), typedBody)

  await click("签名")
  const lines = (text: string) =>
    text
      .split("\n")
      .map((line) => line.trim())
      .filter(Boolean)
  const expectedLines = ["Changes inside", "--", next.content]
  assert.deepEqual(lines(bodyEditor.getText()), expectedLines)
  await click("发送")
  await waitFor(() => delivered.length === 1, "delivery")
  assert.deepEqual(delivered, ["sent/box"])
  assert.equal(sent.length, 1)
  const [body] = sent
  assert.equal(body.mailboxId, mailbox.id)
  assert.deepEqual(body.to, ["reader@example.test"])
  assert.equal(body.subject, "Updated hours")
  assert.deepEqual(lines(body.text), expectedLines)
  const htmlBody = new DOMParser().parseFromString(body.html, "text/html").body
  assert.ok(htmlBody.textContent?.includes("Changes inside"))
  assert.ok(htmlBody.textContent?.includes(next.content))
  assert.ok(!htmlBody.textContent?.includes(old.content))
  assert.deepEqual(requests, [
    "GET " + lookup,
    "GET " + signatures,
    "POST " + signatures + "/next/default",
    "GET " + signatures,
    "GET " + lookup,
    "POST /api/mail/send",
  ])
})
