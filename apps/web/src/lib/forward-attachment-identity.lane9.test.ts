// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { MailMessage, SendPayload } from "./api-types"

const stamp = "2026-01-01T00:00:00Z"
const mailbox = {
  id: "box",
  address: "writer@example.test",
  userId: "writer",
  access: "owner",
  status: "active",
}
const row: MailMessage = {
  id: "report",
  mailboxId: mailbox.id,
  folderId: "inbox",
  folder: "Inbox",
  messageUid: "report",
  imapUid: 1,
  imapModseq: 1,
  messageId: "<report@example.test>",
  from: "desk@example.test",
  to: [mailbox.address],
  cc: [],
  subject: "Daily report",
  snippet: "Report summary",
  sentAt: stamp,
  receivedAt: stamp,
  sizeBytes: 2048,
  hasAttachments: true,
  isRead: true,
  isStarred: false,
}
const filename = "report.txt"
const original = "East report"
const replacement = "West report"
const recipient = "archive@example.test"
const detail: MailMessage = {
  ...row,
  bodyText: "Complete report for both desks",
  attachments: ["east", "west"].map((id) => ({
    id,
    messageId: row.id,
    filename,
    contentType: "text/plain",
    sizeBytes: Buffer.byteLength(original),
    createdAt: stamp,
  })),
}

test(
  "forwarding a short download requires a real replacement even when another attachment has the same name and size",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const user = {
      id: mailbox.userId,
      email: mailbox.address,
      displayName: "Writer",
      role: "user",
      limits: {},
      permissions: [
        "mail.access",
        "mail.messages.read",
        "mail.messages.send",
        "mail.attachments.download",
      ],
    }
    const data = new Map<string, unknown>([
      ["/me", { user, preferences: {} }],
      ["/public/settings", { siteTitle: "Blue Mail" }],
      ["/mail/mailboxes", { items: [mailbox] }],
      [
        "/mail/folders",
        { items: [{ id: "inbox", name: "Inbox", role: "inbox", totalCount: 1, unreadCount: 0 }] },
      ],
      ["/mail/messages", { items: [row], totalCount: 1, nextCursor: "" }],
      ["/mail/messages/report", detail],
      ["/mail/labels", { items: [] }],
      ["/mail/send-queue", { items: [], total: 0, activeCount: 0 }],
    ])
    const downloads: string[] = []
    const sends: SendPayload[] = []
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "forward-attachment-fixtures",
          configurePreviewServer(server) {
            server.middlewares.use("/api", async (req, res) => {
              const path = new URL(req.url!, "http://localhost").pathname
              if (path === "/events") return res.writeHead(204).end()
              if (path === "/mail/attachments/east" || path === "/mail/attachments/west") {
                downloads.push(path)
                res.writeHead(200, {
                  "Content-Type": "text/plain",
                  "Content-Disposition": "attachment",
                  "Cache-Control": "private, no-store",
                })
                return res.end(path.endsWith("east") ? original : replacement.slice(0, -1))
              }
              res.setHeader("Content-Type", "application/json")
              if (path === "/mail/send" && req.method === "POST") {
                const chunks: Buffer[] = []
                for await (const chunk of req) chunks.push(chunk)
                sends.push(JSON.parse(Buffer.concat(chunks).toString()))
                return res
                  .writeHead(201)
                  .end(JSON.stringify({ id: "sent", mailboxId: mailbox.id, to: [recipient] }))
              }
              return res
                .writeHead(data.has(path) ? 200 : 404)
                .end(JSON.stringify(data.get(path) ?? {}))
            })
          },
        },
      ],
    })
    t.after(() => server.close())
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({
      viewport: { width: 1440, height: 900 },
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(7000)
    const button = (name: string) => page.getByRole("button", { name, exact: true })
    await page.goto(server.resolvedUrls!.local[0])
    await page.locator('[data-mail-row-id="report"]').click()
    await button("转发").click()
    const warning = page
      .getByRole("alert")
      .filter({ hasText: "1 个附件无法加载，发送时不会包含：report.txt" })
    await warning.waitFor()
    const previews = button("预览附件 " + filename)
    assert.equal(await previews.count(), 1)
    const to = page.getByRole("combobox", { name: "收件人", exact: true })
    await to.fill(recipient)
    await page.locator('[contenteditable="true"][aria-label="正文"]').fill("Both reports follow")
    await button("发送").click()
    const confirmation = page.getByRole("dialog", { name: "确认发送这封邮件？" })
    await confirmation.getByText(/1 个附件无法加载，发送时不会包含：report.txt/).waitFor()
    await confirmation.getByRole("button", { name: "取消" }).click()
    await confirmation.waitFor({ state: "hidden" })
    assert.equal(sends.length, 0)

    await page
      .locator('input[type="file"][multiple]')
      .setInputFiles({ name: filename, mimeType: "text/plain", buffer: Buffer.from(replacement) })
    await warning.waitFor({ state: "hidden" })
    assert.equal(await previews.count(), 2)
    const previewText = async (index: number, expected: string) => {
      await previews.nth(index).click()
      const dialog = page.getByRole("dialog", { name: filename, exact: true })
      assert.equal(await dialog.locator("pre").textContent(), expected)
      await page.keyboard.press("Escape")
      await dialog.waitFor({ state: "hidden" })
    }
    await previewText(0, original)
    await previewText(1, replacement)
    await button("重命名附件 " + filename)
      .nth(1)
      .click()
    const name = page.getByRole("textbox", { name: "文件名", exact: true })
    await name.fill("西区.pdf")
    await page.getByText("请保留原文件的扩展名。", { exact: true }).waitFor()
    assert.equal(await name.getAttribute("aria-invalid"), "true")
    assert.equal(await button("重命名").isDisabled(), true)
    const renamed = "西区.txt"
    await name.fill(renamed)
    await name.press("Enter")
    const remove = button("移除附件 " + renamed)
    await remove.waitFor()
    assert.equal(await warning.count(), 0)
    await remove.click()
    await warning.waitFor()
    const undo = button("撤销移除")
    assert.ok(await undo.evaluate((el: HTMLElement) => el === document.activeElement))
    await page.keyboard.press("Enter")
    await remove.waitFor()
    assert.equal(await warning.count(), 0)
    assert.ok(
      await page
        .getByRole("group", { name: "附件", exact: true })
        .evaluate((el: HTMLElement) => el === document.activeElement)
    )
    assert.equal(sends.length, 0)
    await button("发送").click()
    await to.waitFor({ state: "hidden" })
    assert.equal(sends.length, 1)
    assert.deepEqual(sends[0].to, [recipient])
    assert.match(sends[0].text, /Both reports follow/)
    assert.match(sends[0].text, /Complete report for both desks/)
    assert.deepEqual(
      sends[0].attachments,
      [
        [filename, original],
        [renamed, replacement],
      ].map(([filename, text]) => ({
        filename,
        contentType: "text/plain",
        contentBase64: Buffer.from(text).toString("base64"),
      }))
    )
    assert.deepEqual(downloads.sort(), ["/mail/attachments/east", "/mail/attachments/west"])
  }
)
