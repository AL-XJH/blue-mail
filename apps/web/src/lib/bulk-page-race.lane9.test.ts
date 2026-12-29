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
function message(index: number): MailMessage {
  const id = "letter-" + index
  const stamp = new Date(Date.UTC(2026, 2, 1, 0, 0, -index)).toISOString()
  return {
    id,
    mailboxId: box.id,
    folder: "Inbox",
    folderId: "inbox",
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
  "a late partial bulk action preserves a new range through cursor replacement and last-page removal",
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
    await page.addInitScript(() => localStorage.setItem("blue-mail:mail-page-size", "20"))
    const original = Array.from({ length: 23 }, (_, i) => message(i + 1))
    let items = original
    const writes: unknown[] = []
    const cursors: string[] = []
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
            { id: "inbox", name: "Inbox", role: "inbox", totalCount: items.length, unreadCount: 0 },
            { id: "archive", name: "Archive", role: "archive", totalCount: 0, unreadCount: 0 },
          ],
        })
      if (pathname === "/api/mail/messages") {
        const cursor = searchParams.get("cursor") || ""
        cursors.push(cursor)
        if (cursor && cursors.length === 2) return reply({ error: "Retry loading this page" }, 409)
        const start = cursor ? items.findIndex(({ id }) => id === cursor) + 1 : 0
        if (cursor && !start) return reply({ error: "Unknown cursor" }, 400)
        const end = start + Number(searchParams.get("limit"))
        return reply({
          items: items.slice(start, end),
          nextCursor: items.length > end ? items[end - 1].id : "",
          totalCount: items.length,
        })
      }
      if (pathname === "/api/mail/messages/bulk" && req.method() === "POST") {
        const operation = req.postDataJSON() as { action: string; ids: string[] }
        writes.push(operation)
        if (operation.action === "star") {
          await pending
          // A concurrent deletion shifts the first row of page two onto page one.
          items = items
            .filter((row) => row.id !== original[2].id)
            .map((row) => (row.id === original[0].id ? { ...row, isStarred: true } : row))
          return reply({
            ok: false,
            updated: 1,
            failed: [original[1].id],
            missing: [original[2].id],
          })
        }
        if (operation.action === "archive") {
          items = items.filter((row) => !operation.ids.includes(row.id))
          return reply({ ok: true, updated: operation.ids.length, failed: [], missing: [] })
        }
      }
      return reply({}, 404)
    })
    const text = (value: string) => page.getByText(value, { exact: true })
    const row = (n: number) => page.locator('[data-mail-row-id="letter-' + n + '"]')
    const checked = (n: number) => row(n).getByRole("checkbox", { name: "选择邮件" }).isChecked()
    const button = (name: string) => page.getByRole("button", { name, exact: true })
    const next = button("下一页")
    const menu = button("批量操作")
    async function apply(name: string) {
      await menu.click()
      await page.getByRole("menuitem", { name, exact: true }).click()
    }
    await page.goto(server.resolvedUrls!.local[0])
    await text("1–20 / 23").waitFor()
    await row(1).press("x")
    await row(3).press("Shift+Space")
    await text("已选 3 封").waitFor()
    await next.click()
    await text("加载下一页失败").waitFor()
    assert.equal(await checked(2), true)
    await apply("添加星标")
    await t.waitFor(() => assert.equal(writes.length, 1))
    assert.deepEqual(writes, [{ action: "star", ids: ["letter-1", "letter-2", "letter-3"] }])
    await next.click()
    await text("21–23 / 23").waitFor()
    assert.equal(await menu.count(), 0)
    await row(22).press("x")
    await row(23).press("Shift+Space")
    await text("已选 2 封").waitFor()
    assert.equal(await menu.isDisabled(), true)
    assert.equal(await checked(21), false)
    release()
    await text("已处理 1 封，1 封失败，可再试一次").waitFor()
    await text("21–22 / 22").waitFor()
    assert.equal(await row(21).count(), 0)
    assert.equal(await checked(22), true)
    assert.equal(await checked(23), true)
    assert.deepEqual(cursors, ["", "letter-20", "letter-20", "", "letter-21"])
    await apply("归档")
    await text("已处理 2 封邮件").waitFor()
    await text("1–20 / 20").waitFor()
    assert.deepEqual(writes.slice(1), [{ action: "archive", ids: ["letter-22", "letter-23"] }])
    assert.equal(await button("上一页").isDisabled(), true)
    assert.equal(await next.isDisabled(), true)
    assert.equal(await menu.count(), 0)
    assert.equal(
      await row(1).getByRole("button", { name: "取消星标", exact: true }).isVisible(),
      true
    )
    assert.equal(await checked(2), false)
    assert.equal(await row(3).count(), 0)
    assert.equal(await row(21).count(), 1)
    assert.deepEqual(cursors.slice(5), [""])
  }
)
