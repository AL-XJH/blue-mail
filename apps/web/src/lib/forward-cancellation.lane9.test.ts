// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { MailMessage, SendPayload } from "./api-types"

const stamp = "2026-02-03T00:00:00Z"
const mailbox = {
  id: "desk",
  userId: "reader",
  address: "reader@example.test",
  status: "active",
  access: "owner",
}
const earlier: MailMessage = {
  id: "earlier",
  mailboxId: mailbox.id,
  folderId: "inbox",
  folder: "Inbox",
  messageUid: "earlier",
  imapUid: 2,
  imapModseq: 2,
  messageId: "<earlier@example.test>",
  subject: "Old inventory",
  from: "old@example.test",
  to: [mailbox.address],
  cc: [],
  sentAt: stamp,
  receivedAt: stamp,
  snippet: "Private inventory",
  isRead: true,
  isStarred: false,
  hasAttachments: true,
  sizeBytes: 4096,
}
const replyTo = "team@example.test"
const peer = "peer@example.test"
const copy = "copy@example.test"
const current: MailMessage = {
  ...earlier,
  id: "current",
  messageUid: "current",
  imapUid: 1,
  imapModseq: 1,
  messageId: "<current@example.test>",
  references: "<root@example.test>",
  subject: "回复：Shift change",
  from: "announcements@example.test",
  replyTo,
  to: [mailbox.address, peer],
  cc: [peer, copy, mailbox.address, replyTo],
  snippet: "New shift",
  hasAttachments: false,
}
const parts = Array.from({ length: 6 }, (_, n) => ({
  id: "file-" + n,
  messageId: earlier.id,
  filename: "inventory-" + n + ".txt",
  contentType: "text/plain",
  sizeBytes: 32,
  createdAt: stamp,
}))

test(
  "switching messages aborts the active forward streams and reply-all uses only the newly selected thread",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({
      viewport: { width: 1440, height: 900 },
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(7000)
    const user = {
      id: mailbox.userId,
      email: mailbox.address,
      displayName: "Reader",
      role: "user",
      limits: {},
      permissions: [
        "mail.access",
        "mail.messages.read",
        "mail.messages.send",
        "mail.attachments.download",
      ],
    }
    const replies = new Map<string, unknown>([
      ["/me", { user, preferences: {} }],
      ["/public/settings", { siteTitle: "Blue Mail" }],
      ["/mail/mailboxes", { items: [mailbox] }],
      [
        "/mail/folders",
        { items: [{ id: "inbox", name: "Inbox", role: "inbox", totalCount: 2, unreadCount: 0 }] },
      ],
      ["/mail/messages", { items: [earlier, current], totalCount: 2, nextCursor: "" }],
      [
        "/mail/messages/earlier",
        { ...earlier, bodyText: "Private inventory for the old team", attachments: parts },
      ],
      [
        "/mail/messages/current",
        { ...current, bodyText: "Updated shift starts at noon", attachments: [] },
      ],
      ["/mail/labels", { items: [] }],
      ["/mail/send-queue", { items: [], total: 0, activeCount: 0 }],
    ])
    const started: string[] = []
    const canceled: string[] = []
    const sent: SendPayload[] = []
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "cancel-forward-fixtures",
          configurePreviewServer(server) {
            server.middlewares.use("/api", async (req, res) => {
              const path = new URL(req.url!, "http://localhost").pathname
              if (path === "/events") return res.writeHead(204).end()
              if (path.startsWith("/mail/attachments/")) {
                // Leave the body open after delivering headers and a partial chunk.
                // Only a client disconnect can end this request during the test.
                const id = path.slice("/mail/attachments/".length)
                started.push(id)
                res.once("close", () => {
                  if (!res.writableEnded) canceled.push(id)
                })
                res.writeHead(200, {
                  "Content-Type": "text/plain",
                  "Content-Length": 32,
                  "Content-Disposition": "attachment",
                  "Cache-Control": "no-store",
                })
                res.write("private")
                return
              }
              res.setHeader("Content-Type", "application/json")
              if (path === "/mail/send" && req.method === "POST") {
                const chunks: Buffer[] = []
                for await (const chunk of req) chunks.push(chunk)
                sent.push(JSON.parse(Buffer.concat(chunks).toString()))
                return res.writeHead(201).end(
                  JSON.stringify({
                    id: "sent",
                    mailboxId: mailbox.id,
                    to: [replyTo, peer],
                    cc: [copy],
                  })
                )
              }
              return res
                .writeHead(replies.has(path) ? 200 : 404)
                .end(JSON.stringify(replies.get(path) ?? {}))
            })
          },
        },
      ],
    })
    t.after(() => server.close())
    const select = (message: MailMessage) =>
      page.locator('[data-mail-row-id="' + message.id + '"]').click()
    const button = (name: string) => page.getByRole("button", { name, exact: true })
    const firstWave = parts.slice(0, 4).map(({ id }) => id)
    await page.goto(server.resolvedUrls!.local[0])
    await select(earlier)
    await button("转发").click()
    await t.waitFor(() => assert.deepEqual(started.slice().sort(), firstWave), { timeout: 5000 })
    assert.equal(canceled.length, 0)
    await select(current)
    await t.waitFor(() => assert.deepEqual(canceled.slice().sort(), firstWave), { timeout: 5000 })
    await button("全部回复").click()
    const subject = page.getByRole("textbox", { name: "主题", exact: true })
    assert.equal(await subject.inputValue(), "Re: Shift change")
    assert.equal(
      await page.getByRole("combobox", { name: "收件人", exact: true }).inputValue(),
      replyTo + ", " + peer
    )
    assert.equal(await page.getByRole("combobox", { name: "抄送", exact: true }).inputValue(), copy)
    await page.locator('[contenteditable="true"][aria-label="正文"]').fill("Confirmed for noon")
    assert.equal(await page.getByRole("group", { name: "附件", exact: true }).count(), 0)
    assert.equal(await page.getByText("转发失败", { exact: true }).count(), 0)
    await button("发送").click()
    await subject.waitFor({ state: "hidden" })
    assert.deepEqual(
      started.slice().sort(),
      firstWave,
      "cancellation must not start waiting downloads"
    )
    assert.equal(sent.length, 1)
    const [reply] = sent
    assert.equal(reply.mailboxId, mailbox.id)
    assert.equal(reply.subject, "Re: Shift change")
    assert.equal(reply.inReplyTo, current.messageId)
    assert.equal(reply.references, current.references + " " + current.messageId)
    assert.deepEqual(reply.to, [replyTo, peer])
    assert.deepEqual(reply.cc, [copy])
    assert.deepEqual(reply.bcc, [])
    assert.deepEqual(reply.attachments, [])
    assert.match(reply.text, /Confirmed for noon/)
    assert.match(reply.text, /Updated shift starts at noon/)
    assert.doesNotMatch(reply.text + reply.html, /inventory|old@example.test/i)
  }
)
