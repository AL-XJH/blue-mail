// Run after a web build with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { Contact } from "./api-types"

const contacts: Contact[] = ["day", "night"].map((id) => ({
  id,
  name: id,
  email: id + "@example.test",
  note: id + " shift",
  createdAt: "2026-01-01T00:00:00Z",
}))

function bounds(node: HTMLElement) {
  const { left, right, top, bottom } = node.getBoundingClientRect()
  const style = getComputedStyle(node)
  return {
    left,
    right,
    top,
    bottom,
    overflow: node.scrollWidth - node.clientWidth,
    size: parseFloat(style.fontSize),
    color: style.color,
    background: style.backgroundColor,
  }
}

function focused(node: HTMLElement) {
  const style = getComputedStyle(node)
  return (
    node.matches(":focus-visible") && (style.outlineStyle !== "none" || style.boxShadow !== "none")
  )
}

for (const [scheme, width] of [
  ["dark", 375],
  ["light", 1280],
] as const) {
  test(
    scheme +
      " contact export keeps the inline failure and retry controls visible and resets note consent on reopen",
    { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
    async (t) => {
      const { chromium } = createRequire(import.meta.url)("playwright-core")
      const responses = new Map<string, unknown>([
        [
          "/me",
          {
            user: {
              id: "reader",
              email: "reader@example.test",
              displayName: "Reader",
              role: "user",
              permissions: ["mail.access", "mail.contacts.manage"],
            },
            preferences: {},
          },
        ],
        ["/public/settings", { siteTitle: "Blue Mail" }],
        ["/me/contacts", { items: contacts }],
      ])
      const server = await preview({
        configFile: false,
        preview: { host: "127.0.0.1", port: 0 },
        plugins: [
          {
            name: "contact-export-fixtures",
            configurePreviewServer(server) {
              server.middlewares.use("/api", (req, res) => {
                const body = req.method === "GET" && responses.get(req.url || "")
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
      const viewport = { width, height: 540 }
      const page = await browser.newPage({ viewport, reducedMotion: "reduce" })
      page.setDefaultTimeout(7000)
      await page.addInitScript((theme: string) => {
        localStorage.setItem("blue-mail:theme", theme)
        // Fail only the first vCard allocation. The retry goes through the native download path.
        const create = URL.createObjectURL.bind(URL)
        URL.createObjectURL = (value) => {
          if (value instanceof Blob && value.type.startsWith("text/vcard")) {
            URL.createObjectURL = create
            throw new DOMException("vCard allocation failed", "QuotaExceededError")
          }
          return create(value)
        }
      }, scheme)
      await page.goto(new URL("profile?tab=contacts", server.resolvedUrls!.local[0]).href)
      const all = page.getByRole("checkbox", { name: "全选本页" })
      const first = page.getByRole("checkbox", { name: "选择联系人 " + contacts[0].email })
      await first.press("Space")
      assert.equal(await all.getAttribute("aria-checked"), "mixed")
      assert.equal(await all.locator("svg:visible").count(), 1)
      const trigger = page.getByRole("button", { name: "导出已选", exact: true })
      await trigger.press("Enter")
      const dialog = page.getByRole("dialog", { name: "导出已选联系人（1 人）" })
      const notes = dialog.getByRole("checkbox", { name: "同时导出备注" })
      const cancel = dialog.getByRole("button", { name: "取消" })
      const download = dialog.getByRole("button", { name: "下载 vCard (.vcf)" })
      const alert = dialog.getByRole("alert")
      await notes.waitFor()
      await t.waitFor(async () => assert.ok(await notes.evaluate(focused)))
      await page.keyboard.press("Space")
      assert.ok(await notes.isChecked())
      await page.keyboard.press("Tab")
      assert.ok(await cancel.evaluate(focused))
      await page.keyboard.press("Tab")
      assert.ok(await download.evaluate(focused))
      await page.keyboard.press("Enter")
      await alert.waitFor()
      assert.equal(await alert.textContent(), "导出失败，请重试")
      assert.ok(await download.evaluate(focused))
      assert.ok(await notes.isChecked())
      const frame = await dialog.evaluate(bounds)
      assert.equal(
        await dialog.evaluate((node: HTMLElement) => getComputedStyle(node).colorScheme),
        scheme
      )
      assert.ok(
        frame.left >= 0 && frame.right <= width && frame.top >= 0 && frame.bottom <= viewport.height
      )
      assert.equal(frame.overflow, 0)
      const [title, label, message, secondary, primary] = await Promise.all(
        [
          dialog.getByRole("heading"),
          dialog.getByText("同时导出备注", { exact: true }),
          alert,
          cancel,
          download,
        ].map((item) => item.evaluate(bounds))
      )
      for (const rect of [title, label, message, secondary, primary]) {
        assert.ok(
          rect.left >= frame.left &&
            rect.right <= frame.right &&
            rect.top >= frame.top &&
            rect.bottom <= frame.bottom,
          JSON.stringify(rect)
        )
        assert.ok(rect.overflow <= 1)
      }
      assert.ok(title.size > label.size && title.bottom < label.top)
      assert.ok(label.bottom < message.top && message.bottom < Math.min(primary.top, secondary.top))
      assert.notEqual(message.color, label.color)
      assert.notEqual(primary.background, secondary.background)
      if (width < 640) {
        assert.ok(primary.bottom < secondary.top)
        assert.equal(primary.left, secondary.left)
        assert.equal(primary.right, secondary.right)
      } else {
        assert.ok(secondary.right < primary.left)
        assert.equal(secondary.top, primary.top)
      }
      const file = page.waitForEvent("download")
      await page.keyboard.press("Enter")
      const chunks: Buffer[] = []
      for await (const chunk of await (await file).createReadStream()) chunks.push(chunk)
      const lines = Buffer.concat(chunks).toString().split("\r\n")
      assert.deepEqual(
        lines.filter((line) => line.startsWith("EMAIL:") || line.startsWith("NOTE:")),
        ["EMAIL:" + contacts[0].email, "NOTE:" + contacts[0].note]
      )
      await dialog.waitFor({ state: "hidden" })
      await t.waitFor(async () => assert.ok(await trigger.evaluate(focused)))
      await page.keyboard.press("Enter")
      await notes.waitFor()
      assert.equal(await notes.isChecked(), false)
      assert.equal(await alert.count(), 0)
      await page.keyboard.press("Escape")
      await dialog.waitFor({ state: "hidden" })
      assert.ok(await first.isChecked())
    }
  )
}
