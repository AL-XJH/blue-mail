// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { Contact } from "./api-types"

const original: Contact = {
  id: "dispatch",
  email: "dispatch@example.test",
  name: "值班联络人",
  note: "原备注",
  createdAt: "2026-01-01T00:00:00Z",
}
const draft = { email: original.email, name: "调度联络人", note: "  优先联系夜班  " }
const saved = { ...original, ...draft, note: draft.note.trim() }

test(
  "profile protects a pending contact edit and keeps it available for retry after a server failure",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const requests: unknown[] = []
    let stored = original
    let release!: () => void
    const firstSave = new Promise<void>((resolve) => (release = resolve))
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(async () => {
      release()
      await browser.close()
    })
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "profile-contact-save-fixtures",
          configurePreviewServer(server) {
            server.middlewares.use("/api", async (req, res) => {
              const path = new URL(req.url!, "http://localhost").pathname
              const json = (body: unknown, status = 200) =>
                res
                  .writeHead(status, { "Content-Type": "application/json" })
                  .end(JSON.stringify(body))
              if (req.method === "GET") {
                if (path === "/public/settings") return json({ siteTitle: "Blue Mail" })
                if (path === "/me/contacts") return json({ items: [stored] })
                if (path === "/me") {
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
              }
              if (req.method === "POST" && path === "/me/contacts") {
                let body = ""
                req.setEncoding("utf8")
                for await (const part of req) body += part
                requests.push(JSON.parse(body))
                if (requests.length === 1) {
                  await firstSave
                  return json({ error: "Service unavailable" }, 503)
                }
                stored = saved
                return json(saved)
              }
              return json({}, 404)
            })
          },
        },
      ],
    })
    t.after(() => server.close())
    const page = await browser.newPage({ reducedMotion: "reduce" })
    page.setDefaultTimeout(7000)
    await page.goto(new URL("profile?tab=contacts", server.resolvedUrls!.local[0]).href)
    const open = page.getByRole("button", { name: "编辑联系人 " + original.email })
    await open.click()
    const edit = page.getByRole("dialog", { name: "编辑联系人", exact: true })
    const name = edit.getByRole("textbox", { name: "姓名" })
    const note = edit.getByRole("textbox", { name: "备注" })
    await name.fill(draft.name)
    await note.fill(draft.note)
    const submit = edit.getByRole("button", { name: "保存修改", exact: true })
    await submit.click()
    await t.waitFor(() => assert.deepEqual(requests, [draft]))
    const pending = edit.getByRole("button", { name: "保存中...", exact: true })
    await pending.waitFor()
    assert.equal(await edit.getAttribute("aria-busy"), "true")
    assert.equal(await pending.isDisabled(), true)
    assert.equal(await edit.getByRole("button", { name: "取消", exact: true }).isDisabled(), true)
    assert.equal(await edit.getByRole("button", { name: "关闭", exact: true }).isDisabled(), true)
    await page.keyboard.press("Escape")
    assert.equal(await edit.isVisible(), true)
    assert.equal(await page.getByText(original.name, { exact: true }).isVisible(), true)
    assert.equal(await page.getByText(draft.name, { exact: true }).isVisible(), false)

    release()
    await page.getByText("保存失败", { exact: true }).waitFor()
    await t.waitFor(async () => assert.equal(await submit.isEnabled(), true))
    assert.equal(await name.inputValue(), draft.name)
    assert.equal(await note.inputValue(), draft.note)
    assert.equal(await page.getByText(original.name, { exact: true }).isVisible(), true)
    await submit.click()
    await edit.waitFor({ state: "hidden" })
    await page.getByText("联系人已保存", { exact: true }).waitFor()
    await page.getByText(saved.name, { exact: true }).waitFor()
    assert.equal(await page.getByText(original.name, { exact: true }).count(), 0)
    assert.equal(await open.count(), 1)
    await open.click()
    assert.equal(await note.inputValue(), saved.note)
    assert.deepEqual(requests, [draft, draft])
  }
)
