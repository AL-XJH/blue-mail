// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { Contact } from "./api-types"

const contact: Contact = {
  id: "long-row",
  name: "夜间值班联系人",
  email: "operations-" + "very-long-address-".repeat(4) + "@example.test",
  note: "值班备注 " + "跨模块回归 ".repeat(16),
  createdAt: "2026-01-01T00:00:00Z",
}

test(
  "narrow contact rows keep copy, edit and delete actions inside the viewport with long details",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "narrow-contact-fixtures",
          configurePreviewServer(server) {
            server.middlewares.use("/api", (req, res) => {
              const { pathname } = new URL(req.url || "/", "http://localhost")
              const body =
                pathname === "/me"
                  ? {
                      user: {
                        id: "reader",
                        email: "reader@example.test",
                        displayName: "Reader",
                        role: "user",
                        permissions: ["mail.access", "mail.contacts.manage"],
                      },
                      preferences: {},
                    }
                  : pathname === "/public/settings"
                    ? { siteTitle: "Blue Mail" }
                    : pathname === "/me/contacts"
                      ? { items: [contact] }
                      : undefined
              res
                .writeHead(body ? 200 : 404, { "Content-Type": "application/json" })
                .end(JSON.stringify(body || {}))
            })
          },
        },
      ],
    })
    t.after(() => server.close())
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({
      viewport: { width: 375, height: 812 },
      hasTouch: true,
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(7000)
    await page.addInitScript(() => localStorage.setItem("blue-mail:theme", "dark"))
    await page.goto(new URL("profile?tab=contacts", server.resolvedUrls!.local[0]).href)

    const checkbox = page.getByRole("checkbox", {
      name: "选择联系人 " + contact.email,
      exact: true,
    })
    await checkbox.waitFor()
    const row = checkbox.locator("xpath=..")
    const actions = row.locator(
      'button[aria-label^="复制邮箱 "], button[aria-label^="编辑联系人 "], button[aria-label^="删除联系人 "]'
    )
    assert.equal(await actions.count(), 3)
    const metrics = await row.evaluate((element: HTMLElement) => {
      const rowRect = element.getBoundingClientRect()
      const buttons = Array.from(
        element.querySelectorAll<HTMLButtonElement>(
          'button[aria-label^="复制邮箱 "], button[aria-label^="编辑联系人 "], button[aria-label^="删除联系人 "]'
        ),
        (button: HTMLButtonElement) => {
          const rect = button.getBoundingClientRect()
          return { left: rect.left, right: rect.right, width: rect.width }
        }
      )
      return {
        row: { left: rowRect.left, right: rowRect.right, width: rowRect.width },
        scrollWidth: element.scrollWidth,
        clientWidth: element.clientWidth,
        buttons,
        viewport: window.innerWidth,
      }
    })
    assert.ok(metrics.row.left >= 0, JSON.stringify(metrics))
    assert.ok(metrics.row.right <= metrics.viewport, JSON.stringify(metrics))
    assert.equal(metrics.scrollWidth, metrics.clientWidth, JSON.stringify(metrics))
    for (const button of metrics.buttons) {
      assert.ok(button.left >= metrics.row.left, JSON.stringify(metrics))
      assert.ok(button.right <= metrics.row.right, JSON.stringify(metrics))
    }
  }
)
