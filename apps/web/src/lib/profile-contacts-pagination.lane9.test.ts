// Build apps/web once and run with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { Contact } from "./api-types"

const items: Contact[] = Array.from({ length: 101 }, (_, index) => {
  const number = String(index + 1).padStart(3, "0")
  return {
    id: number,
    name: "联络人 " + number,
    email: (index === 100 ? "operations".repeat(5) : "record") + number + "@example.test",
    note: index === 100 ? "夜间值班".repeat(20) : "值班",
    createdAt: "2026-01-01T00:00:00Z",
  }
})
const first = items[0]
const last = items[100]

function contrastRatio(element: HTMLElement) {
  const canvas = document.createElement("canvas").getContext("2d")!
  const backgrounds: string[] = []
  for (let node: HTMLElement | null = element; node; node = node.parentElement)
    backgrounds.unshift(getComputedStyle(node).backgroundColor)
  const paint = (color: string) => {
    canvas.fillStyle = color
    canvas.fillRect(0, 0, 1, 1)
  }
  const luminance = () => {
    const [r, g, b] = Array.from(canvas.getImageData(0, 0, 1, 1).data, (byte) => {
      const v = byte / 255
      return v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4
    })
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  paint("white")
  backgrounds.forEach(paint)
  const bg = luminance()
  paint(getComputedStyle(element).color)
  const fg = luminance()
  return (Math.max(bg, fg) + 0.05) / (Math.min(bg, fg) + 0.05)
}

test(
  "mobile contacts validate page jumps and export selections across pages and search",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    let release!: () => void
    const pending = new Promise<void>((resolve) => (release = resolve))
    let reads = 0
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "contact-pagination-fixtures",
          configurePreviewServer(server) {
            server.middlewares.use("/api", async (req, res) => {
              const { pathname } = new URL(req.url!, "http://localhost")
              const json = (body: unknown, status = 200) =>
                res
                  .writeHead(status, {
                    "Content-Type": "application/json",
                    "Cache-Control": "no-store",
                  })
                  .end(JSON.stringify(body))
              if (pathname === "/me") {
                return json({
                  user: {
                    id: "reader",
                    email: "reader@example.test",
                    displayName: "Reader",
                    role: "user",
                    permissions: ["mail.access", "mail.contacts.manage"],
                  },
                  preferences: {},
                })
              }
              if (pathname === "/public/settings") return json({ siteTitle: "Blue Mail" })
              if (pathname === "/me/contacts" && req.method === "GET") {
                reads++
                await pending
                return json({ items })
              }
              return json({}, 404)
            })
          },
        },
      ],
    })
    let browser
    try {
      browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    } catch (error) {
      release()
      await server.close()
      throw error
    }
    t.after(async () => {
      release()
      try {
        await browser.close()
      } finally {
        await server.close()
      }
    })
    const page = await browser.newPage({
      viewport: { width: 375, height: 812 },
      hasTouch: true,
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(7000)
    await page.addInitScript(() => localStorage.setItem("blue-mail:theme", "dark"))
    await page.goto(new URL("profile?tab=contacts", server.resolvedUrls!.local[0]).href)
    const loading = page.getByText("加载中...", { exact: true })
    await loading.waitFor({ state: "attached" })
    assert.ok(await page.locator("#bm-startup").isVisible())
    assert.equal(await loading.isVisible(), false)
    assert.equal(await loading.getAttribute("role"), "status")
    assert.equal(await page.getByText("暂无联系人", { exact: true }).count(), 0)
    assert.equal(
      await page
        .locator("button")
        .filter({ hasText: /^导出$/ })
        .isDisabled(),
      true
    )
    assert.equal(
      await page.evaluate(() => getComputedStyle(document.documentElement).colorScheme),
      "dark"
    )
    await t.waitFor(() => assert.equal(reads, 1))
    release()

    const select = (item: Contact) =>
      page.getByRole("checkbox", { name: "选择联系人 " + item.email })
    const rows = page.getByRole("checkbox", { name: /^选择联系人 / })
    const navigation = page.getByRole("navigation", { name: "联系人分页" })
    await select(first).waitFor()
    assert.equal(await rows.count(), 50, "mount only one page of contact controls")
    await select(first).check()
    const jump = navigation.getByRole("textbox", { name: "跳转页码" })
    await jump.fill("４")
    const invalidPage = navigation
      .getByRole("status")
      .filter({ hasText: "请输入 1 到 3 之间的整数" })
    await invalidPage.waitFor()
    assert.equal(await jump.getAttribute("aria-invalid"), "true")
    assert.equal(await jump.getAttribute("aria-describedby"), await invalidPage.getAttribute("id"))
    await jump.press("Enter")
    assert.equal(await select(first).isChecked(), true)
    assert.equal(await rows.count(), 50)
    await jump.press("Escape")
    assert.equal(await jump.inputValue(), "1")
    assert.equal(await jump.getAttribute("aria-invalid"), "false")
    await jump.fill("３")
    await jump.press("Enter")
    await select(last).waitFor()
    assert.equal(await rows.count(), 1)
    await select(last).check()

    const address = page.getByText(last.email + " · " + last.note, { exact: true })
    const addressContrast = await address.evaluate(contrastRatio)
    assert.ok(addressContrast >= 4.5, "dark contact details contrast " + addressContrast.toFixed(2))

    const search = page.getByRole("searchbox", { name: "搜索联系人" })
    await search.fill("不存在的邮箱")
    const empty = page.getByText("没有匹配的联系人", { exact: true })
    await empty.waitFor()
    const emptyContrast = await empty.evaluate(contrastRatio)
    const emptyBounds = await empty.boundingBox()
    assert.ok(emptyBounds && emptyBounds.x >= 0 && emptyBounds.x + emptyBounds.width <= 375)
    assert.ok(emptyContrast >= 4.5, "dark no-match contrast " + emptyContrast.toFixed(2))
    assert.equal(await rows.count(), 0)
    assert.equal(await navigation.count(), 0)
    await page.getByRole("button", { name: "导出已选", exact: true }).click()
    const exportDialog = page.getByRole("dialog", { name: "导出已选联系人（2 人）" })
    await exportDialog.waitFor()
    const download = page.waitForEvent("download")
    await exportDialog.getByRole("button", { name: "下载 vCard (.vcf)" }).click()
    const file = await download
    assert.equal(file.suggestedFilename(), "LapisMail-contacts.vcf")
    const stream = await file.createReadStream()
    const chunks: Buffer[] = []
    for await (const chunk of stream) chunks.push(chunk)
    const vCard = Buffer.concat(chunks).toString().replace(/\r\n /g, "")
    assert.deepEqual(
      vCard.split("\r\n").filter((line) => line.startsWith("EMAIL:")),
      ["EMAIL:" + first.email, "EMAIL:" + last.email]
    )
    assert.equal(vCard.includes("\r\nNOTE:"), false, "notes require explicit consent")
    await exportDialog.waitFor({ state: "hidden" })
    await page.getByRole("button", { name: "清空搜索" }).click()
    await select(first).waitFor()
    assert.equal(await search.inputValue(), "")
    assert.equal(
      await search.evaluate((element: HTMLInputElement) => element === document.activeElement),
      true
    )
    assert.equal(await select(first).isChecked(), true)
    await jump.fill("3")
    await navigation.getByRole("button", { name: "跳转" }).click()
    await select(last).waitFor()
    assert.equal(await select(last).isChecked(), true)
    assert.equal(reads, 1, "pagination, filtering and export must reuse the loaded directory")
  }
)
