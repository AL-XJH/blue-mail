// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { Contact } from "./api-types"

const matches: Contact[] = Array.from({ length: 51 }, (_, index) => ({
  id: "dispatch-" + index,
  name: "Dispatch " + String(index + 1).padStart(2, "0"),
  email: "dispatch" + (index + 1) + "@example.test",
  note: "Night shift",
  createdAt: "2026-01-01T00:00:00Z",
}))
const tail = matches[50]
const handover = "交接📬".repeat(12)
tail.note += "\n" + handover + "; East, West"
const outside = {
  ...matches[0],
  id: "day",
  email: "day@example.test",
  note: "Day shift",
}
const overlap = {
  ...outside,
  id: "support",
  email: "support@example.test",
  name: "Support",
  note: "Night shift",
}

test(
  "filtered contacts export every matching page and bulk copy honors explicit selections",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } })
    t.after(() => server.close())
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({ reducedMotion: "reduce" })
    page.setDefaultTimeout(7000)
    const contactRequests: string[] = []
    const responses = new Map<string, unknown>([
      ["/api/public/settings", { siteTitle: "Blue Mail" }],
      ["/api/me/contacts", { items: [outside, ...matches, overlap] }],
      [
        "/api/me",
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
    ])
    await page.route(
      "**/api/**",
      async (route: {
        request: () => { url: () => string; method: () => string }
        fulfill: (response: { json: unknown; status?: number }) => Promise<void>
      }) => {
        const request = route.request()
        const { pathname, search } = new URL(request.url())
        const method = request.method()
        if (pathname.startsWith("/api/me/contacts"))
          contactRequests.push(method + " " + pathname + search)
        const response = method === "GET" && responses.get(pathname)
        await route.fulfill(response ? { json: response } : { status: 404, json: {} })
      }
    )
    await page.addInitScript(() => {
      // Exercise the application copy path without accessing the system clipboard.
      navigator.clipboard.writeText = async (value) => {
        if (!sessionStorage.getItem("allowContactCopy"))
          throw new DOMException("Clipboard access denied", "NotAllowedError")
        sessionStorage.setItem("copiedContacts", value)
      }
    })
    await page.goto(new URL("profile?tab=contacts", server.resolvedUrls!.local[0]).href)

    const select = (contact: Contact) =>
      page.getByRole("checkbox", { name: "选择联系人 " + contact.email, exact: true })
    await select(outside).check()
    await page.getByRole("searchbox", { name: "搜索联系人" }).fill("  nIgHt   Dispatch  ")
    const rows = page.getByRole("checkbox", { name: /^选择联系人 / })
    const nav = page.getByRole("navigation", { name: "联系人分页" })
    await nav.getByText("共 51 条，第 1/2 页", { exact: true }).waitFor()
    assert.equal(await rows.count(), 50)
    assert.equal(await select(outside).count(), 0)
    assert.equal(await select(overlap).count(), 0)
    await nav.getByRole("button", { name: "下一页" }).click()
    await select(tail).waitFor()
    assert.equal(await rows.count(), 1)
    const selectPage = page.getByRole("checkbox", { name: "全选本页", exact: true })
    await selectPage.press("Space")
    assert.equal(await selectPage.isChecked(), true)
    assert.equal(await select(tail).isChecked(), true)

    const clipboardText = outside.email + ", " + tail.email
    const copy = page.getByRole("button", { name: "复制已选邮箱（2）", exact: true })
    await copy.click()
    await page.getByText("复制失败，请手动选择文本", { exact: true }).waitFor()
    assert.equal(await page.evaluate(() => sessionStorage.getItem("copiedContacts")), null)
    await page.getByText("查看已选（共 2 人，本页 1 人）", { exact: true }).click()
    await page.getByText(clipboardText, { exact: true }).waitFor()
    await page.evaluate(() => sessionStorage.setItem("allowContactCopy", "yes"))
    await copy.click()
    await page.getByText("已复制", { exact: true }).waitFor()
    assert.equal(await page.evaluate(() => sessionStorage.getItem("copiedContacts")), clipboardText)

    async function download(title: string, includeNotes: boolean) {
      const dialog = page.getByRole("dialog", { name: title, exact: true })
      const notes = dialog.getByRole("checkbox", { name: "同时导出备注", exact: true })
      await notes.waitFor()
      assert.equal(await notes.isChecked(), false)
      if (includeNotes) await notes.check()
      const downloaded = page.waitForEvent("download")
      await dialog.getByRole("button", { name: "下载 vCard (.vcf)" }).click()
      const file = await downloaded
      assert.equal(file.suggestedFilename(), "LapisMail-contacts.vcf")
      const chunks: Buffer[] = []
      for await (const chunk of await file.createReadStream()) chunks.push(chunk)
      await dialog.waitFor({ state: "hidden" })
      return new TextDecoder("utf-8", { fatal: true }).decode(Buffer.concat(chunks))
    }
    const addresses = (lines: string[]) => lines.filter((line) => line.startsWith("EMAIL:"))
    await page.getByRole("button", { name: "导出已选", exact: true }).click()
    const selectedLines = (await download("导出已选联系人（2 人）", false)).split("\r\n")
    assert.deepEqual(addresses(selectedLines), ["EMAIL:" + outside.email, "EMAIL:" + tail.email])
    assert.equal(
      selectedLines.some((line) => line.startsWith("NOTE:")),
      false
    )

    await page.getByRole("button", { name: "清空选择", exact: true }).click()
    assert.equal(await select(tail).isChecked(), false)
    await page.getByRole("button", { name: "导出", exact: true }).click()
    const vcard = await download("导出全部匹配联系人（51 人）", true)
    const physicalLines = vcard.split("\r\n")
    assert.ok(
      physicalLines.some((line) => line.startsWith(" ")),
      "long note should be folded"
    )
    assert.ok(physicalLines.every((line) => Buffer.byteLength(line) <= 75))
    const lines = vcard.replace(/\r\n /g, "").split("\r\n")
    assert.equal(lines.filter((line) => line === "BEGIN:VCARD").length, matches.length)
    assert.deepEqual(
      addresses(lines),
      matches.map(({ email }) => "EMAIL:" + email)
    )
    assert.equal(lines.filter((line) => line.startsWith("NOTE:")).length, matches.length)
    const tailEmail = lines.indexOf("EMAIL:" + tail.email)
    assert.equal(lines[tailEmail + 1], "NOTE:Night shift\\n" + handover + "\\; East\\, West")
    assert.deepEqual(contactRequests, ["GET /api/me/contacts"])
  }
)
