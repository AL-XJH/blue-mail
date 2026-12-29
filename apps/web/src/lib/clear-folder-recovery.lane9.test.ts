// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { MailMessage } from "./api-types"

const box = {
  id: "desk",
  userId: "reader",
  address: "reader@example.test",
  access: "owner",
  status: "active",
}
function message(index: number, folder: string): MailMessage {
  const id = "letter-" + index
  const stamp = new Date(Date.UTC(2026, 2, 1, 0, 0, -index)).toISOString()
  return {
    id,
    mailboxId: box.id,
    folder,
    folderId: folder.toLowerCase(),
    messageUid: id,
    messageId: "<" + id + "@example.test>",
    imapUid: index + 1,
    imapModseq: index + 1,
    subject: "Inventory " + index,
    from: "warehouse@example.test",
    to: [box.address],
    cc: [],
    snippet: "Inventory",
    receivedAt: stamp,
    sentAt: stamp,
    isRead: true,
    isStarred: false,
    hasAttachments: false,
    sizeBytes: 512,
  }
}

type Route = {
  request: () => { url: () => string; method: () => string; postDataJSON: () => unknown }
  fulfill: (response: { json: unknown; status?: number }) => Promise<void>
}

test(
  "interrupted Trash cleanup keeps the new Inbox selection and requires fresh confirmation for the remainder",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } })
    t.after(() => server.close())
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({
      viewport: { width: 1440, height: 900 },
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(6500)
    const current = message(0, "Inbox")
    let trash = Array.from({ length: 201 }, (_, i) => message(i + 1, "Trash"))
    const remaining = trash.at(-1)!
    const writes: unknown[] = []
    let detailReads = 0
    let release!: () => void
    const pending = new Promise<void>((resolve) => (release = resolve))
    t.after(release)
    await page.route("**/api/**", async (route: Route) => {
      const req = route.request()
      const { pathname, searchParams } = new URL(req.url())
      const reply = (json: unknown, status = 200) => route.fulfill({ json, status })
      if (pathname === "/api/public/settings") return reply({ siteTitle: "Blue Mail" })
      if (pathname === "/api/me")
        return reply({
          user: {
            id: box.userId,
            email: box.address,
            displayName: "Reader",
            role: "user",
            permissions: ["mail.access", "mail.messages.read", "mail.messages.organize"],
          },
          preferences: {},
        })
      if (pathname === "/api/mail/mailboxes") return reply({ items: [box] })
      if (pathname === "/api/mail/labels") return reply({ items: [] })
      if (pathname === "/api/mail/folders")
        return reply({
          items: [
            { id: "inbox", name: "Inbox", role: "inbox", totalCount: 1, unreadCount: 0 },
            { id: "trash", name: "Trash", role: "trash", totalCount: trash.length, unreadCount: 0 },
          ],
        })
      if (pathname === "/api/mail/messages") {
        const rows = searchParams.get("folder") === "Trash" ? trash : [current]
        const offset = Number(searchParams.get("cursor"))
        const end = offset + Number(searchParams.get("limit"))
        return reply({
          items: rows.slice(offset, end),
          totalCount: rows.length,
          nextCursor: end < rows.length ? String(end) : "",
        })
      }
      if (pathname === "/api/mail/messages/" + current.id) {
        detailReads++
        return reply({ ...current, bodyText: "Desk document revision " + detailReads })
      }
      if (pathname === "/api/mail/clear-folder" && req.method() === "POST") {
        writes.push(req.postDataJSON())
        if (writes.length === 1) {
          await pending
          trash = [remaining]
          return reply({ ok: true, cleared: 200, remaining: 1 })
        }
        if (writes.length === 2) return reply({ error: "busy" }, 503)
        trash = []
        return reply({ ok: true, cleared: 1, remaining: 0 })
      }
      return reply({}, 404)
    })
    const text = (value: string) => page.getByText(value, { exact: true })
    const row = (item: MailMessage) => page.locator('[data-mail-row-id="' + item.id + '"]')
    const button = (name: string) => page.getByRole("button", { name, exact: true })
    const select = row(current).getByRole("checkbox", { name: "选择邮件" })
    const clear = button("清空已删除邮件")
    const dialog = page.getByRole("dialog", { name: "清空已删除邮件？" })
    const confirm = dialog.getByRole("button", { name: "清空已删除邮件", exact: true })
    await page.goto(server.resolvedUrls!.local[0])
    await row(current).waitFor()
    await text("已删除").click()
    await row(trash[0]).waitFor()
    await clear.click()
    await text("将永久删除“已删除”中的全部 201 封邮件（含不在当前页的邮件），无法恢复。").waitFor()
    assert.equal(writes.length, 0)
    await confirm.click()
    await dialog.waitFor({ state: "hidden" })
    await t.waitFor(() => assert.equal(writes.length, 1))
    assert.equal(await clear.isDisabled(), true)
    await text("收件箱").click()
    await row(current).click()
    const body = page.frameLocator('iframe[title="邮件正文"]')
    await body.getByText("Desk document revision 1", { exact: true }).waitFor()
    await select.check()
    release()
    await text("清空中断，已确认永久删除 200 封邮件").waitFor()
    await body.getByText("Desk document revision 2", { exact: true }).waitFor()
    assert.equal(await select.isChecked(), true)
    const target = { mailboxId: box.id, folderId: "trash" }
    assert.deepEqual(writes, [target, target])
    await text("已删除").click()
    await row(remaining).waitFor()
    await text("1–1 / 1").waitFor()
    assert.equal(await button("下一页").isDisabled(), true)
    await clear.click()
    await text("将永久删除“已删除”中的全部 1 封邮件（含不在当前页的邮件），无法恢复。").waitFor()
    assert.equal(writes.length, 2)
    await confirm.click()
    await text("已清空文件夹").waitFor()
    await row(remaining).waitFor({ state: "detached" })
    assert.equal(await clear.count(), 0)
    assert.deepEqual(writes, [target, target, target])
  }
)
