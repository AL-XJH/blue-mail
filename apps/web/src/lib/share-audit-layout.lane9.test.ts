// Run against a web build with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { MailboxShare, MailboxShareAuditEvent } from "./api-types"

const owner = {
  id: "owner",
  email: "owner@example.test",
  displayName: "Owner",
  role: "user",
  permissions: ["mail.access", "mail.messages.read"],
}
const box = { id: "work", address: "work@example.test", access: "owner", status: "active" }
const shares: MailboxShare[] = ["review", "support"].map((id) => ({
  id,
  mailboxId: box.id,
  mailboxAddress: box.address,
  ownerUserId: owner.id,
  ownerName: owner.displayName,
  ownerEmail: owner.email,
  sharedWithUserId: id,
  sharedWithEmail: id.repeat(8) + "@regional.operations.example.test",
  sharedWithName: id,
  scope: "all",
  folderIds: [],
  folderNames: [],
  labelIds: [],
  labelNames: [],
  includeStarred: false,
  allowAttachments: false,
  status: "active",
  version: 1,
  createdAt: "2026-01-01T00:00:00Z",
}))
const history: MailboxShareAuditEvent[] = Array.from({ length: 20 }, (_, index) => ({
  id: "event-" + index,
  shareId: shares[0].id,
  actorEmail: index === 19 ? owner.email : shares[0].sharedWithEmail,
  event: index === 19 ? "created" : "accessed",
  details: {},
  createdAt: new Date(Date.UTC(2026, 0, 20 - index)).toISOString(),
}))

function geometry(el: HTMLElement) {
  const { left, top, right, bottom, width } = el.getBoundingClientRect()
  const style = getComputedStyle(el)
  return {
    left,
    top,
    right,
    bottom,
    width,
    overflow: el.scrollWidth - el.clientWidth,
    font: parseFloat(style.fontSize),
    scheme: style.colorScheme,
    shadow: style.boxShadow,
    radius: parseFloat(style.borderTopLeftRadius),
    ellipsis: style.textOverflow === "ellipsis" && style.overflowX === "hidden",
  }
}

for (const [scheme, width] of [
  ["dark", 375],
  ["light", 1280],
] as const) {
  test(
    scheme +
      " share audit keeps long addresses, dates and controls separate through load, retry and scroll",
    {
      skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests",
    },
    async (t) => {
      const { chromium } = createRequire(import.meta.url)("playwright-core")
      let release!: () => void
      const pending = new Promise<void>((resolve) => (release = resolve))
      const audits: string[] = []
      const base = "/me/mailbox-shares"
      const server = await preview({
        configFile: false,
        preview: { host: "127.0.0.1", port: 0 },
        plugins: [
          {
            name: "share-audit-layout",
            configurePreviewServer(server) {
              server.middlewares.use("/api", async (req, res) => {
                const reply = (data: unknown, status = 200) =>
                  res
                    .writeHead(status, {
                      "Content-Type": "application/json",
                      "Cache-Control": "no-store",
                    })
                    .end(JSON.stringify(data))
                if (req.method !== "GET") return reply({}, 405)
                if (req.url === "/me") return reply({ user: owner, preferences: {} })
                if (req.url === "/public/settings") return reply({ siteTitle: "Blue Mail" })
                if (req.url === "/mail/mailboxes?owned=1") return reply({ items: [box] })
                if (req.url === "/me/notifications") return reply({ items: [], unreadCount: 0 })
                if (req.url === base) return reply({ items: shares })
                const share = shares.find((item) => req.url === base + "/" + item.id + "/audit")
                if (!share) return reply({}, 404)
                audits.push(share.id)
                if (share === shares[1]) return reply({ items: [] })
                if (audits.length === 1) {
                  await pending
                  return reply({ error: "audit unavailable" }, 400)
                }
                return reply({ items: history })
              })
            },
          },
        ],
      })
      t.after(async () => {
        release()
        await server.close()
      })
      const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
      t.after(() => browser.close())
      const viewport = { width, height: 812 }
      const page = await browser.newPage({ viewport, reducedMotion: "reduce", timezoneId: "UTC" })
      page.setDefaultTimeout(7000)
      await page.addInitScript(
        (theme: string) => localStorage.setItem("blue-mail:theme", theme),
        scheme
      )
      await page.goto(new URL("profile?tab=sharing", server.resolvedUrls!.local[0]).href)
      const open = page.getByRole("button", { name: "查看审计", exact: true })
      const dialog = page.getByRole("dialog", { name: "共享审计" })
      const label = (text: string) => dialog.getByText(text, { exact: true })
      const description = (share: MailboxShare) =>
        label(box.address + " · " + share.sharedWithEmail)
      const empty = label("暂无审计记录")
      const loading = label("加载中...")
      const error = dialog.getByRole("alert").filter({ hasText: "共享审计加载失败" })
      const footer = dialog
        .getByRole("button", { name: "关闭", exact: true })
        .filter({ hasNot: page.locator("svg") })
      await open.first().click()
      await loading.waitFor()
      assert.equal(await empty.count(), 0)
      assert.equal(await error.count(), 0)
      assert.equal(
        await loading.evaluate((e: HTMLElement) => getComputedStyle(e).textAlign),
        "center"
      )
      release()
      const retry = error.getByRole("button", { name: "重试" })
      await retry.waitFor()
      assert.equal(await loading.count(), 0)
      assert.equal(await empty.count(), 0)
      const failure = await error.evaluate(geometry)
      const retryBox = await retry.evaluate(geometry)
      assert.ok(
        failure.left < retryBox.left && retryBox.right <= failure.right && failure.overflow <= 1
      )
      await retry.click()
      const first = label("访问邮箱").first()
      await first.waitFor()
      assert.equal(await error.count(), 0)
      assert.equal(await label("访问邮箱").count(), history.length - 1)
      const frame = await dialog.evaluate(geometry)
      assert.equal(frame.scheme, scheme)
      assert.ok(
        frame.left >= 0 && frame.right <= width && frame.top >= 0 && frame.bottom <= viewport.height
      )
      assert.equal(frame.overflow, 0)
      assert.ok(frame.radius > 0 && frame.shadow !== "none")
      const header = await dialog.getByRole("heading").evaluate(geometry)
      const info = await description(shares[0]).evaluate(geometry)
      const action = await first.evaluate(geometry)
      const actor = await dialog
        .getByTitle(shares[0].sharedWithEmail, { exact: true })
        .first()
        .evaluate(geometry)
      const date = await dialog.getByText(/2026\D+0?1\D+20/).evaluate(geometry)
      const close = await footer.evaluate(geometry)
      assert.ok(header.font > info.font && action.font > actor.font)
      assert.ok(header.bottom <= info.top && info.bottom < action.top && action.bottom <= actor.top)
      assert.ok(actor.width > 0 && actor.overflow > 0 && actor.ellipsis, JSON.stringify(actor))
      assert.ok(actor.left === action.left && actor.right < date.left && date.right <= frame.right)
      assert.ok(Math.abs(action.top - date.top) <= 1)
      assert.equal(info.overflow, 0)
      // The final event must become reachable without moving the dialog header or footer.
      const creation = label("创建共享")
      assert.ok((await creation.evaluate(geometry)).top > close.top)
      await dialog.getByTitle(owner.email, { exact: true }).scrollIntoViewIfNeeded()
      const last = await creation.evaluate(geometry)
      assert.ok(last.top > info.bottom && last.bottom < close.top)
      assert.equal((await footer.evaluate(geometry)).top, close.top)
      assert.equal((await description(shares[0]).evaluate(geometry)).top, info.top)
      await footer.click()
      await dialog.waitFor({ state: "hidden" })
      await open.nth(1).click()
      await empty.waitFor()
      assert.equal(await description(shares[1]).isVisible(), true)
      assert.equal(await description(shares[0]).count(), 0)
      assert.equal(await first.count(), 0)
      assert.equal(await creation.count(), 0)
      assert.equal(
        await empty.evaluate((e: HTMLElement) => getComputedStyle(e).textAlign),
        "center"
      )
      assert.deepEqual(audits, [shares[0].id, shares[0].id, shares[1].id])
    }
  )
}
