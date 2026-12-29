// Run with jsdom on NODE_PATH and node --import ./scripts/dom/setup.mjs --test.
import assert from "node:assert/strict"
import { test } from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { ComposeDialog } from "../components/mail-compose-dialog"
import type { DraftPayload, Mailbox, ScheduleSendPayload } from "./api-types"

const mailbox: Mailbox = {
  id: "box",
  userId: "writer",
  address: "writer@example.test",
  domainId: "example",
  localPart: "writer",
  displayName: "Writer",
  quotaMb: 50,
  status: "active",
  createdAt: "2026-01-01T00:00:00Z",
}
const recipients = ["day@example.test", "night@example.test"]
const upload = { filename: "shift.txt", contentType: "text/plain", contentBase64: btoa("old") }
function button(label: string) {
  const node = [...document.querySelectorAll("button")].find((b) => b.textContent === label)
  assert.ok(node, label)
  return node
}
async function click(label: string) {
  const node = button(label)
  assert.ok(!node.disabled, label)
  await act(async () => node.click())
}

test("a preflight attachment replacement blocks scheduling the original, and only its saved copy can be scheduled", async (t) => {
  globalThis.DOMParser = window.DOMParser
  globalThis.FileReader = window.FileReader
  globalThis.File = window.File
  window.HTMLElement.prototype.scrollIntoView = () => {}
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
    window.close()
  })
  const waitFor = (check: () => void) =>
    t.waitFor(
      async () => {
        await act(async () => delay(0))
        check()
      },
      { timeout: 4000 }
    )
  const requests: string[] = [],
    copies: DraftPayload[] = [],
    scheduled: ScheduleSendPayload[] = [],
    sent: string[] = []
  const list = "/api/mail/scheduled-sends?mailboxId=box"
  const create = "/api/mail/schedule-send"
  const original = "/api/mail/messages/original?markRead=0"
  const copy = "/api/mail/messages/copy?markRead=0"
  const detail = (id: string, imapModseq: number) => ({
    id,
    imapModseq,
    folder: "Drafts",
    mailboxId: mailbox.id,
    from: mailbox.address,
    subject: "Roster",
    bodyText: "Morning shift",
    to: [recipients[0]],
    cc: [],
    bcc: [recipients[1]],
    isRead: true,
    isStarred: false,
    attachments: [
      {
        id: id + "-replacement",
        messageId: id,
        filename: upload.filename,
        sizeBytes: 3,
        contentType: upload.contentType,
      },
    ],
  })
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    if (path === "/api/public/settings") return Response.json({})
    const method = init.method ?? "GET"
    requests.push(method + " " + path)
    if (path === list) return Response.json({ items: [] })
    if (path === original) return Response.json(detail("original", 8))
    if (path === copy) return Response.json(detail("copy", 12))
    if (path === "/api/mail/drafts" && method === "POST") {
      copies.push(JSON.parse(String(init.body)))
      return Response.json(detail("copy", 12), { status: 201 })
    }
    if (path === create && method === "POST") {
      const body: ScheduleSendPayload = JSON.parse(String(init.body))
      scheduled.push(body)
      return Response.json(
        {
          id: "row-" + scheduled.length,
          mailboxId: mailbox.id,
          draftId: body.draftId,
          to: body.to,
          sendAt: body.sendAt,
          subject: body.subject,
          snippet: body.text,
          status: "pending",
        },
        { status: 201 }
      )
    }
    return Response.json({}, { status: 404 })
  })
  const opened = detail("original", 7)
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <ComposeDialog
          open
          mailbox={mailbox}
          draft={{
            key: "shift",
            id: opened.id,
            mailboxId: mailbox.id,
            imapModseq: opened.imapModseq,
            subject: opened.subject,
            text: opened.bodyText,
            to: recipients[0],
            bcc: recipients[1],
            attachmentIds: ["previous"],
            files: [new File(["old"], upload.filename, { type: upload.contentType })],
          }}
          canSend
          canSchedule
          canManageDrafts
          canManageSignatures={false}
          canUseContacts={false}
          onOpenChange={() => assert.fail("unexpected close")}
          onSent={(kind, id) => sent.push(kind + "/" + id)}
        />
      </QueryClientProvider>
    )
  )
  await act(async () => document.getElementById("compose-send-separately")!.click())
  await click("定时")
  await click("确认定时")
  await waitFor(() => button("覆盖保存"))
  assert.deepEqual(requests, ["GET " + list, "GET " + original])
  assert.deepEqual(sent, [])
  assert.equal(button("存草稿").disabled, true)
  // Same name and size, different server ID. Override must check again before writing.
  await click("覆盖保存")
  await waitFor(() => button("另存草稿"))
  const checks = ["GET " + list, "GET " + original, "GET " + original]
  assert.deepEqual(requests, checks)
  await click("另存草稿")
  await waitFor(() => assert.equal(button("存草稿").disabled, false))
  assert.equal(copies.length, 1)
  assert.deepEqual(copies[0].attachments, [upload])
  assert.deepEqual(copies[0].bcc, [recipients[1]])
  assert.equal("baseModseq" in copies[0], false)
  await click("定时")
  await click("确认定时")
  await waitFor(() => assert.deepEqual(sent, ["scheduled/box"]))
  assert.deepEqual(requests, [
    ...checks,
    "POST /api/mail/drafts",
    "GET " + list,
    "GET " + copy,
    "POST " + create,
    "POST " + create,
  ])
  assert.deepEqual(
    scheduled.map((row) => row.draftId),
    ["copy", undefined]
  )
  assert.ok(scheduled[0].batchId && scheduled[0].batchId === scheduled[1].batchId)
  for (const [i, row] of scheduled.entries()) {
    assert.deepEqual(row.to, [recipients[i]])
    assert.deepEqual(row.cc, [])
    assert.deepEqual(row.bcc, [])
    assert.deepEqual(row.attachments, [upload])
  }
})
