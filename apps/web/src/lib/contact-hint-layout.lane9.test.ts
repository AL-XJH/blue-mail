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

const existing: Contact = {
  id: "desk",
  email: "desk@example.test",
  name: "Dispatch".repeat(10),
  note: "日班",
  createdAt: "2026-01-01T00:00:00Z",
}

// Resolve CSS colors and composite translucent surfaces in the browser's sRGB canvas.
function contrast(element: HTMLElement) {
  const ctx = document.createElement("canvas").getContext("2d")!
  const backgrounds: string[] = []
  for (let el: HTMLElement | null = element; el; el = el.parentElement)
    backgrounds.unshift(getComputedStyle(el).backgroundColor)
  function paint(color: string) {
    ctx.fillStyle = color
    ctx.fillRect(0, 0, 1, 1)
  }
  function luminance() {
    const [r, g, b] = Array.from(ctx.getImageData(0, 0, 1, 1).data, (byte) => {
      const v = byte / 255
      return v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4
    })
    return r * 0.2126 + g * 0.7152 + b * 0.0722
  }
  paint("white")
  backgrounds.forEach(paint)
  const bg = luminance()
  paint(getComputedStyle(element).color)
  const fg = luminance()
  return (Math.max(bg, fg) + 0.05) / (Math.min(bg, fg) + 0.05)
}

function bounds(el: HTMLElement) {
  const rect = el.getBoundingClientRect()
  return {
    left: rect.left,
    right: rect.right,
    top: rect.top,
    bottom: rect.bottom,
    overflow: el.scrollWidth - el.clientWidth,
    scheme: getComputedStyle(el).colorScheme,
  }
}

for (const [scheme, width] of [
  ["dark", 375],
  ["light", 1280],
] as const) {
  test(
    scheme + " contacts keep retry and duplicate-address guidance readable above the draft",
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
      const writes: string[] = []
      let reads = 0
      let release!: () => void
      const pending = new Promise<void>((resolve) => (release = resolve))
      t.after(release)
      await page.route("**/api/**", async (route: FixtureRoute) => {
        const req = route.request()
        const path = new URL(req.url()).pathname
        if (req.method() !== "GET") writes.push(req.method() + " " + path)
        if (path === "/api/me")
          return route.fulfill({
            json: {
              user: {
                id: "reader",
                email: "reader@example.test",
                displayName: "Reader",
                role: "user",
                permissions: ["mail.access", "mail.contacts.manage"],
              },
              preferences: {},
            },
          })
        if (path === "/api/public/settings")
          return route.fulfill({ json: { siteTitle: "Blue Mail" } })
        if (path === "/api/me/contacts" && req.method() === "GET") {
          if (++reads === 1) return route.fulfill({ status: 400, json: { error: "暂时无法加载" } })
          await pending
          return route.fulfill({ json: { items: [existing] } })
        }
        return route.fulfill({ status: 404, json: {} })
      })
      await page.goto(new URL("profile?tab=contacts", server.resolvedUrls!.local[0]).href)
      const field = (name: string) => page.getByRole("textbox", { name, exact: true })
      const button = (name: string) => page.getByRole("button", { name, exact: true })
      const retry = button("无法核对邮箱，重新加载联系人")
      const alert = page.getByRole("alert").filter({ hasText: "联系人加载失败" })
      await alert.getByRole("button", { name: "重试" }).waitFor()
      const before = await retry.evaluate(bounds)
      assert.equal(before.scheme, scheme)
      assert.ok(before.left >= 0 && before.right <= width && before.overflow <= 1)
      assert.ok((await retry.evaluate(contrast)) >= 4.5)
      assert.equal(await page.getByText("暂无联系人").count(), 0)
      const address = field("邮箱")
      const note = field("备注")
      await address.fill(existing.email.toUpperCase())
      await note.fill("夜班草稿")
      // The directory filter must not hide a conflict with a record outside the results.
      await page.getByRole("searchbox", { name: "搜索联系人" }).fill("unmatched")
      await retry.click()
      const checking = button("正在核对邮箱…")
      await checking.waitFor()
      assert.equal(await checking.isDisabled(), true)
      assert.equal(await page.getByText("没有匹配的联系人").count(), 0)
      const loading = await checking.evaluate(bounds)
      assert.ok(
        Math.abs(loading.left - before.left) <= 1 && Math.abs(loading.right - before.right) <= 1
      )
      release()

      const hint = page.getByRole("status").filter({ hasText: existing.name })
      await hint.waitFor()
      await page.getByText("没有匹配的联系人", { exact: true }).waitFor()
      assert.equal(await alert.count(), 0)
      const hintId = await hint.getAttribute("id")
      assert.ok(hintId)
      assert.equal(await address.getAttribute("aria-describedby"), hintId)
      const edit = button("编辑已有联系人")
      const [inputBox, textBox, noteBox, action] = await Promise.all(
        [address, hint, note, edit].map((el) => el.evaluate(bounds))
      )
      for (const box of [inputBox, textBox, noteBox, action]) {
        assert.ok(box.left >= 0 && box.right <= width, JSON.stringify(box))
        assert.ok(Math.abs(box.left - before.left) <= 1 && Math.abs(box.right - before.right) <= 1)
        assert.ok(box.overflow <= 1, JSON.stringify(box))
      }
      assert.ok(
        inputBox.bottom < textBox.top && textBox.bottom < noteBox.top && noteBox.bottom < action.top
      )
      for (const el of [hint, edit]) {
        const ratio = await el.evaluate(contrast)
        assert.ok(ratio >= 4.5, "contrast " + ratio.toFixed(2))
      }
      await note.press("Tab")
      assert.ok(await edit.evaluate((el: HTMLElement) => el.matches(":focus-visible")))
      await page.keyboard.press("Enter")
      const dialog = page.getByRole("dialog", { name: "编辑联系人" })
      assert.equal(await dialog.getByRole("textbox", { name: "姓名" }).inputValue(), existing.name)
      assert.equal(await dialog.getByRole("textbox", { name: "备注" }).inputValue(), existing.note)
      await page.keyboard.press("Escape")
      await dialog.waitFor({ state: "hidden" })
      assert.equal(await note.inputValue(), "夜班草稿")
      await address.fill("other@example.test")
      await button("保存联系人").waitFor()
      assert.equal(await hint.count(), 0)
      assert.equal(await address.getAttribute("aria-describedby"), null)
      assert.equal(reads, 2)
      assert.deepEqual(writes, [])
    }
  )
}
