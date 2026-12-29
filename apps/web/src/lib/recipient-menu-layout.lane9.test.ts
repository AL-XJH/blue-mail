// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { Contact } from "./api-types"

type FixtureRoute = {
  request: () => { url: () => string; method: () => string }
  fulfill: (response: { json?: unknown; status?: number }) => Promise<void>
}

const items: Contact[] = Array.from({ length: 6 }, (_, index) => ({
  id: String(index),
  name: "Desk " + index + " " + "Operations".repeat(7),
  email: "desk" + index + "dispatch".repeat(7) + "@example.test",
  note: "",
  createdAt: "2026-01-01T00:00:00Z",
}))

function layout(el: HTMLElement) {
  const { left, top, right, bottom, width, height } = el.getBoundingClientRect()
  const css = getComputedStyle(el)
  return {
    left,
    top,
    right,
    bottom,
    width,
    height,
    overflow: el.scrollWidth - el.clientWidth,
    ellipsis: css.textOverflow === "ellipsis" && css.overflowX === "hidden",
    background: css.backgroundColor,
    scheme: css.colorScheme,
    font: parseFloat(css.fontSize),
    hit: el.contains(document.elementFromPoint(left + width / 2, top + height / 2)),
  }
}

for (const [scheme, width] of [
  ["dark", 375],
  ["light", 1280],
] as const) {
  test(
    scheme +
      " composer keeps long suggestions aligned, visible and highlighted during keyboard navigation",
    { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
    async (t) => {
      const { chromium } = createRequire(import.meta.url)("playwright-core")
      const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } })
      t.after(() => server.close())
      const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
      t.after(() => browser.close())
      const page = await browser.newPage({
        viewport: { width, height: 812 },
        reducedMotion: "reduce",
      })
      page.setDefaultTimeout(7000)
      await page.addInitScript(
        (theme: string) => localStorage.setItem("blue-mail:theme", theme),
        scheme
      )

      const mailbox = {
        id: "box",
        userId: "writer",
        address: "writer@example.test",
        access: "owner",
        status: "active",
      }
      const data = new Map<string, unknown>([
        [
          "/api/me",
          {
            user: {
              id: mailbox.userId,
              email: mailbox.address,
              displayName: "Writer",
              role: "user",
              limits: {},
              permissions: [
                "mail.access",
                "mail.messages.read",
                "mail.messages.send",
                "mail.contacts.manage",
              ],
            },
            preferences: {},
          },
        ],
        ["/api/public/settings", { siteTitle: "Blue Mail" }],
        ["/api/mail/mailboxes", { items: [mailbox] }],
        ["/api/mail/folders", { items: [{ id: "inbox", name: "Inbox", role: "inbox" }] }],
        ["/api/mail/messages", { items: [], totalCount: 0 }],
        ["/api/mail/labels", { items: [] }],
        ["/api/mail/send-queue", { items: [], total: 0, activeCount: 0 }],
        ["/api/me/contacts", { items }],
      ])
      await page.route("**/api/**", async (route: FixtureRoute) => {
        const request = route.request()
        const path = new URL(request.url()).pathname
        if (path === "/api/events") return route.fulfill({ status: 204 })
        if (request.method() === "GET" && data.has(path))
          return route.fulfill({ json: data.get(path) })
        return route.fulfill({ status: 404, json: {} })
      })
      await page.goto(server.resolvedUrls!.local[0])
      await page.getByRole("button", { name: "写邮件", exact: true }).click()
      const to = page.getByRole("combobox", { name: "收件人", exact: true })
      const list = page.getByRole("listbox", { name: "联系人", exact: true })
      const option = (contact: Contact) =>
        list.getByRole("option", { name: contact.name + " " + contact.email, exact: true })
      await to.fill("desk")
      await option(items[5]).waitFor()
      const id = await list.getAttribute("id")
      assert.ok(id)
      assert.equal(await to.getAttribute("aria-controls"), id)
      const field = await to.evaluate(layout)
      const menu = await list.evaluate(layout)
      assert.equal(menu.scheme, scheme)
      assert.ok(menu.top >= field.bottom && menu.top - field.bottom <= 8)
      assert.ok(Math.abs(menu.left - field.left) <= 1 && Math.abs(menu.right - field.right) <= 1)
      assert.ok(menu.left >= 0 && menu.right <= width && menu.overflow <= 1)
      const rows = await Promise.all(items.map((item) => option(item).evaluate(layout)))
      assert.equal(await list.getByRole("option").count(), items.length)
      for (const [index, row] of rows.entries()) {
        assert.ok(row.hit && row.height >= 24, JSON.stringify(row))
        assert.ok(row.left >= menu.left && row.right <= menu.right + 1)
        assert.ok(row.top >= menu.top && row.bottom <= menu.bottom + 1)
        if (index) assert.ok(row.top >= rows[index - 1].bottom - 1)
      }

      const first = option(items[0])
      const name = await first.getByText(items[0].name, { exact: true }).evaluate(layout)
      const address = await first.getByText(items[0].email, { exact: true }).evaluate(layout)
      assert.ok(name.right < address.left && name.font > address.font)
      for (const span of [name, address]) {
        assert.ok(span.width > 0 && span.overflow > 0 && span.ellipsis, JSON.stringify(span))
      }
      const highlight = (await first.evaluate(layout)).background
      const idle = (await option(items[5]).evaluate(layout)).background
      assert.notEqual(highlight, idle)
      async function checkActive(index: number) {
        const active = option(items[index])
        const other = option(items[index === 0 ? 5 : 0])
        const activeId = await active.getAttribute("id")
        assert.ok(activeId)
        assert.equal(await to.getAttribute("aria-activedescendant"), activeId)
        assert.equal(await active.getAttribute("aria-selected"), "true")
        assert.equal(await list.getByRole("option", { selected: true }).count(), 1)
        assert.ok(await to.evaluate((el: HTMLElement) => el === document.activeElement))
        // The ARIA state changes before Chromium paints the background transition.
        await t.waitFor(async () => {
          const selected = await active.evaluate(layout)
          assert.ok(selected.hit)
          assert.equal(selected.background, highlight)
          assert.equal((await other.evaluate(layout)).background, idle)
        })
      }
      await checkActive(0)
      await to.press("ArrowUp")
      await checkActive(5)
      await to.press("Escape")
      await list.waitFor({ state: "hidden" })
      assert.equal(await to.getAttribute("aria-expanded"), "false")
      assert.equal(await to.getAttribute("aria-activedescendant"), null)
      assert.equal(await to.getAttribute("aria-controls"), null)
      assert.equal(await to.inputValue(), "desk")
      await to.press("ArrowDown")
      await option(items[0]).waitFor()
      await to.press("ArrowDown")
      await checkActive(1)
      await to.press("Enter")
      await list.waitFor({ state: "hidden" })
      assert.equal(await to.inputValue(), items[1].name + " <" + items[1].email + ">, ")
      assert.ok(await to.evaluate((el: HTMLElement) => el === document.activeElement))
    }
  )
}
