// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { Contact } from "./api-types"

const contact: Contact = {
  id: "desk",
  email: "dispatch@example.test",
  name: "夜间联络人",
  note: "发生故障时请先联系值班人员。",
  createdAt: "2026-01-01T00:00:00Z",
}

function dialogLayout(element: HTMLElement) {
  const bounds = element.getBoundingClientRect()
  return {
    x: bounds.x,
    y: bounds.y,
    right: bounds.right,
    bottom: bounds.bottom,
    width: bounds.width,
    horizontalOverflow: element.scrollWidth - element.clientWidth,
    verticalOverflow: element.scrollHeight - element.clientHeight,
  }
}

test(
  "mobile contact dialogs fit the viewport and keep controls reachable as the edit form scrolls",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const routes = new Map<string, unknown>([
      ["/public/settings", { siteTitle: "Blue Mail" }],
      ["/me/contacts", { items: [contact] }],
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
    ])
    const writes: string[] = []
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "contact-dialog-fixtures",
          configurePreviewServer(server) {
            server.middlewares.use("/api", (req, res) => {
              const path = new URL(req.url!, "http://localhost").pathname
              if (req.method !== "GET") writes.push(req.method + " " + path)
              const item = req.method === "GET" && routes.get(path)
              res
                .writeHead(item ? 200 : 404, { "Content-Type": "application/json" })
                .end(JSON.stringify(item || {}))
            })
          },
        },
      ],
    })
    t.after(() => server.close())
    const viewport = { width: 375, height: 350 }
    const page = await browser.newPage({ viewport, hasTouch: true, reducedMotion: "reduce" })
    page.setDefaultTimeout(7000)
    await page.addInitScript(() => localStorage.setItem("blue-mail:theme", "dark"))
    await page.goto(new URL("profile?tab=contacts", server.resolvedUrls!.local[0]).href)
    await page.getByRole("button", { name: "编辑联系人 " + contact.email }).click()
    const edit = page.getByRole("dialog", { name: "编辑联系人", exact: true })
    const field = edit.getByRole("textbox", { name: "邮箱（不可更改）" })
    await field.waitFor()
    assert.equal(await field.inputValue(), contact.email)
    assert.equal(await edit.evaluate((e: HTMLElement) => getComputedStyle(e).colorScheme), "dark")
    const editLayout = await edit.evaluate(dialogLayout)
    assert.ok(editLayout.x >= -1 && editLayout.right <= viewport.width + 1)
    assert.ok(editLayout.y >= 0 && editLayout.bottom <= viewport.height)
    assert.equal(editLayout.horizontalOverflow, 0)
    assert.ok(editLayout.verticalOverflow > 0, "short viewport should make the edit form scroll")
    const close = edit.getByRole("button", { name: "关闭", exact: true })
    const closeBeforeScroll = await close.boundingBox()
    assert.ok(closeBeforeScroll)
    const save = edit.getByRole("button", { name: "保存修改", exact: true })
    await save.scrollIntoViewIfNeeded()
    await t.waitFor(async () => {
      const closeAfterScroll = await close.boundingBox()
      assert.ok(closeAfterScroll)
      assert.ok(Math.abs(closeBeforeScroll.y - closeAfterScroll.y) <= 1)
    })
    const saveBox = await save.boundingBox()
    assert.ok(
      saveBox && saveBox.y >= editLayout.y && saveBox.y + saveBox.height <= editLayout.bottom + 1
    )
    await close.click({ trial: true })
    await edit.getByRole("button", { name: "取消", exact: true }).click()
    await edit.waitFor({ state: "hidden" })

    await page.getByRole("button", { name: "删除联系人 " + contact.email }).click()
    const confirmation = page.getByRole("dialog", { name: "删除联系人？", exact: true })
    const description = confirmation.getByText(contact.email + " 将从联系人列表中移除。", {
      exact: true,
    })
    await description.waitFor()
    assert.equal(
      await confirmation.getAttribute("aria-describedby"),
      await description.getAttribute("id")
    )
    const confirmLayout = await confirmation.evaluate(dialogLayout)
    assert.equal(confirmLayout.horizontalOverflow, 0)
    const confirm = confirmation.getByRole("button", { name: "删除联系人", exact: true })
    const cancel = confirmation.getByRole("button", { name: "取消", exact: true })
    const [descriptionBox, confirmBox, cancelBox] = await Promise.all([
      description.boundingBox(),
      confirm.boundingBox(),
      cancel.boundingBox(),
    ])
    assert.ok(descriptionBox && confirmBox && cancelBox)
    for (const box of [descriptionBox, confirmBox, cancelBox]) {
      assert.ok(box.x >= confirmLayout.x && box.x + box.width <= confirmLayout.right)
      assert.ok(box.y >= confirmLayout.y && box.y + box.height <= confirmLayout.bottom)
    }
    assert.ok(confirmBox.y >= descriptionBox.y + descriptionBox.height)
    assert.ok(cancelBox.y >= confirmBox.y + confirmBox.height, "mobile actions have separate rows")
    assert.ok(Math.abs(confirmBox.width - cancelBox.width) <= 1, "mobile actions are aligned")
    await cancel.click()
    await confirmation.waitFor({ state: "hidden" })
    assert.deepEqual(writes, [])
  }
)
