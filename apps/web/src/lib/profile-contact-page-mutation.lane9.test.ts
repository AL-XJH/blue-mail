// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { Contact } from "./api-types"

type FixtureRoute = {
  request: () => { url: () => string; method: () => string; postDataJSON: () => unknown }
  fulfill: (response: { json: unknown; status?: number }) => Promise<void>
}

const contacts: Contact[] = Array.from({ length: 101 }, (_, index) => {
  const number = String(index + 1).padStart(3, "0")
  return {
    id: "contact-" + number,
    name: "Contact " + number,
    email: "desk" + number + "@example.test",
    note: "Fixture note " + number,
    createdAt: "2026-01-01T00:00:00Z",
  }
})
const initial = contacts[0]
const pageTwo = contacts[50]
const tail = contacts[100]
const draft = { name: "Replacement desk", email: tail.email, note: "New note" }
const recreated = { ...tail, ...draft, id: "contact-recreated" }

test(
  "deleting the last contact on a page keeps the previous page and excludes the deleted selection from export",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } })
    t.after(() => server.close())
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({ reducedMotion: "reduce" })
    page.setDefaultTimeout(7000)
    let items = [...contacts]
    const deletions: string[] = []
    const additions: unknown[] = []
    await page.route("**/api/**", async (route: FixtureRoute) => {
      const req = route.request()
      const path = new URL(req.url()).pathname
      if (path === "/api/me") {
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
      }
      if (path === "/api/public/settings")
        return route.fulfill({ json: { siteTitle: "Blue Mail" } })
      if (path === "/api/me/contacts" && req.method() === "GET") {
        return route.fulfill({ json: { items } })
      }
      if (path === "/api/me/contacts/" + tail.id && req.method() === "DELETE") {
        deletions.push(path)
        if (deletions.length === 1) return route.fulfill({ json: { ok: false } })
        items = items.filter(({ id }) => id !== tail.id)
        return route.fulfill({ json: { ok: true } })
      }
      if (path === "/api/me/contacts" && req.method() === "POST") {
        additions.push(req.postDataJSON())
        items.push(recreated)
        return route.fulfill({ status: 201, json: recreated })
      }
      return route.fulfill({ status: 404, json: {} })
    })

    await page.goto(new URL("profile?tab=contacts", server.resolvedUrls!.local[0]).href)
    const select = (contact: Contact) =>
      page.getByRole("checkbox", { name: "选择联系人 " + contact.email, exact: true })
    const rows = page.getByRole("checkbox", { name: /^选择联系人 / })
    const nav = page.getByRole("navigation", { name: "联系人分页" })
    const next = nav.getByRole("button", { name: "下一页" })
    await select(initial).check()
    const jump = nav.getByRole("textbox", { name: "跳转页码" })
    await jump.fill("3")
    await jump.press("Enter")
    await select(tail).check()
    assert.equal(await rows.count(), 1)

    await page.getByRole("button", { name: "删除联系人 " + tail.email, exact: true }).click()
    const confirm = page.getByRole("dialog", { name: "删除联系人？" })
    const remove = confirm.getByRole("button", { name: "删除联系人", exact: true })
    await remove.click()
    await page.getByText("删除失败", { exact: true }).waitFor()
    await t.waitFor(async () => assert.equal(await remove.isEnabled(), true))
    const selectedTail = page.locator('[aria-label="选择联系人 ' + tail.email + '"]')
    assert.equal(await selectedTail.getAttribute("aria-checked"), "true")
    assert.equal(deletions.length, 1)

    await remove.click()
    await confirm.waitFor({ state: "hidden" })
    await nav.getByText("共 100 条，第 2/2 页", { exact: true }).waitFor()
    assert.equal(await rows.count(), 50)
    assert.equal(await select(pageTwo).isVisible(), true)
    assert.equal(await select(tail).count(), 0)
    assert.equal(await next.isDisabled(), true)

    await page.getByRole("textbox", { name: "姓名", exact: true }).fill(draft.name)
    await page.getByRole("textbox", { name: "邮箱", exact: true }).fill(draft.email)
    await page.getByRole("textbox", { name: "备注", exact: true }).fill(draft.note)
    await page.getByRole("button", { name: "保存联系人", exact: true }).click()
    await nav.getByText("共 101 条，第 2/3 页", { exact: true }).waitFor()
    assert.equal(await select(pageTwo).isVisible(), true)
    assert.equal(await next.isEnabled(), true)
    await next.click()
    await select(recreated).waitFor()
    assert.equal(await page.getByText(recreated.name, { exact: true }).isVisible(), true)
    assert.equal(await select(recreated).isChecked(), false)

    await page.getByRole("button", { name: "导出已选", exact: true }).click()
    const dialog = page.getByRole("dialog", { name: "导出已选联系人（1 人）" })
    const download = page.waitForEvent("download")
    await dialog.getByRole("button", { name: "下载 vCard (.vcf)" }).click()
    const stream = await (await download).createReadStream()
    const chunks: Buffer[] = []
    for await (const chunk of stream) chunks.push(chunk)
    const vCard = Buffer.concat(chunks).toString()
    assert.deepEqual(
      vCard.split("\r\n").filter((line) => line.startsWith("EMAIL:")),
      ["EMAIL:" + initial.email]
    )
    assert.equal(deletions.length, 2)
    assert.deepEqual(additions, [draft])
  }
)
