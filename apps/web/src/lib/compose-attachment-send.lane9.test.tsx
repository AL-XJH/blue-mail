// Run from apps/web with jsdom available on NODE_PATH.
// node --import ./scripts/dom/setup.mjs --test src/lib/compose-attachment-send.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { ComposeDialog } from "../components/mail-compose-dialog"
import { useToasts } from "../hooks/use-toast"
import type { Mailbox, PermissionLimits, SendPayload } from "./api-types"

const mailbox: Mailbox = {
  id: "box",
  address: "writer@example.test",
  userId: "writer",
  domainId: "example",
  localPart: "writer",
  displayName: "Writer",
  quotaMb: 50,
  status: "active",
  createdAt: "2026-01-01T00:00:00Z",
}
const recipient = "reader@example.test"

async function click(label: string) {
  const button = [...document.querySelectorAll("button")].find(
    (node) => node.getAttribute("aria-label") === label || node.textContent === label
  )
  assert.ok(button && !button.disabled, "missing or disabled button: " + label)
  await act(async () => button.click())
}

function NoticeTitles() {
  const toasts = useToasts()
  return (
    <output>
      {toasts.map(({ id, title }) => (
        <span key={id}>{typeof title === "string" ? title : null}</span>
      ))}
    </output>
  )
}

globalThis.DOMParser = window.DOMParser
globalThis.FileReader = window.FileReader
window.HTMLElement.prototype.scrollIntoView = () => {}
after(() => window.close())

test("revoking send during attachment encoding blocks the old intent and retry uses the current limits and files", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root")!)
  const large = new window.File([new Uint8Array(1024 * 1024 + 1)], "forwarded.bin")
  const keep = new window.File([new Uint8Array([0, 0x7f, 0xff])], "keep.bin", {
    type: "application/octet-stream",
  })
  const draft = {
    key: "forward",
    to: recipient,
    text: "please see the report",
    files: [large, keep],
  }
  const baseLimits: PermissionLimits = {
    maxAttachmentMb: 2,
    smtpDailyLimit: 0,
    smtpMinuteLimit: 0,
    imapMinuteLimit: 0,
    pop3MinuteLimit: 0,
    maxMailboxes: 0,
    maxMailboxesPerDay: 0,
  }
  const sent: string[] = []
  const render = (canSend: boolean, maxAttachmentMb: number) =>
    act(async () =>
      root.render(
        <QueryClientProvider client={client}>
          <ComposeDialog
            mailbox={mailbox}
            draft={draft}
            limits={{ ...baseLimits, maxAttachmentMb }}
            open
            canSend={canSend}
            canManageDrafts={false}
            canSchedule={false}
            canManageSignatures={false}
            canUseContacts={false}
            onOpenChange={() => assert.fail("composer closed before successful delivery")}
            onSent={(kind, id) => sent.push(kind + "/" + id)}
          />
          <NoticeTitles />
        </QueryClientProvider>
      )
    )

  const posts: SendPayload[] = []
  const unexpected: string[] = []
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    if (path === "/api/public/settings") return Response.json({})
    if (path === "/api/mail/send" && init.method === "POST") {
      const body: SendPayload = JSON.parse(String(init.body))
      posts.push(body)
      return Response.json({ id: "sent", mailboxId: body.mailboxId, to: body.to }, { status: 201 })
    }
    unexpected.push(path)
    return new Response(null, { status: 500 })
  })
  const readAsDataURL = window.FileReader.prototype.readAsDataURL
  const reads: string[] = []
  let hold = true
  const queuedReads: Array<() => void> = []
  const completions: Promise<void>[] = []
  const release = () => {
    hold = false
    for (const read of queuedReads.splice(0)) read()
  }
  t.mock.method(
    window.FileReader.prototype,
    "readAsDataURL",
    function (this: FileReader, file: File) {
      reads.push(file.name)
      completions.push(
        new Promise((resolve) => this.addEventListener("loadend", () => resolve(), { once: true }))
      )
      if (hold) queuedReads.push(() => readAsDataURL.call(this, file))
      else readAsDataURL.call(this, file)
    }
  )
  t.after(async () => {
    await act(async () => {
      root.unmount()
      release()
      await Promise.all(completions)
    })
    client.clear()
  })

  await render(true, 2)
  await click("发送")
  assert.match(document.body.textContent!, /还没有主题/)
  assert.deepEqual(reads, [])
  await click("继续发送")
  assert.deepEqual(reads, [large.name, keep.name])
  assert.equal(posts.length, 0)
  await render(false, 1)
  await act(async () => {
    release()
    await Promise.all(completions)
  })
  assert.match(document.body.textContent!, /当前权限不允许发送/)
  assert.equal(posts.length, 0)
  assert.equal(sent.length, 0)

  await render(true, 1)
  await click("发送")
  assert.match(document.body.textContent!, /超过权限组上限/)
  assert.deepEqual(reads, [large.name, keep.name])
  assert.equal(posts.length, 0)

  await click("移除附件 forwarded.bin")
  await click("发送")
  await click("继续发送")
  await act(async () => {
    await t.waitFor(() => assert.deepEqual(sent, ["sent/box"]), { timeout: 3000 })
  })
  assert.deepEqual(reads, [large.name, keep.name, keep.name])
  assert.equal(posts.length, 1)
  assert.deepEqual(posts[0].to, [recipient])
  assert.deepEqual(posts[0].attachments, [
    { filename: keep.name, contentType: keep.type, contentBase64: "AH//" },
  ])
  assert.deepEqual(unexpected, [])
})
