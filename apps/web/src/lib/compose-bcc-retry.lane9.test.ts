// Run against apps/web/dist with CHROMIUM_PATH and playwright-core on NODE_PATH.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"
import type { SendPayload } from "./api-types"

type FixtureRoute = {
  request: () => { url: () => string; method: () => string; postDataJSON: () => SendPayload }
  fulfill: (response: { json?: unknown; status?: number }) => Promise<void>
}

const mailbox = {
  id: "dispatch-mailbox",
  address: "writer@example.test",
  userId: "writer",
  status: "active",
  access: "owner",
}
const toAddress = '"Night, West" <WEST@example.test>'
const ccAddress = "east@example.test"
const bccAddress = "Dispatch <west@example.test>"
const hidden = bccAddress + ", " + ccAddress
const warning = "密送栏已折叠，仍会发给其中的 2 个地址。"

test(
  "group Bcc undo and retry preserve hidden recipients without restoring public copies",
  { skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests" },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } })
    t.after(() => server.close())
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({
      viewport: { width: 375, height: 812 },
      reducedMotion: "reduce",
    })
    page.setDefaultTimeout(7000)
    const submissions: SendPayload[] = []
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
            permissions: ["mail.access", "mail.messages.read", "mail.messages.send"],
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
    ])
    await page.route("**/api/**", async (route: FixtureRoute) => {
      const request = route.request()
      const path = new URL(request.url()).pathname
      if (path === "/api/events") return route.fulfill({ status: 204 })
      if (path === "/api/mail/send" && request.method() === "POST") {
        submissions.push(request.postDataJSON())
        if (submissions.length === 1)
          return route.fulfill({ status: 503, json: { error: "try again" } })
        return route.fulfill({
          status: 201,
          json: {
            id: "sent",
            mailboxId: mailbox.id,
            to: [],
            cc: [],
            bcc: ["west@example.test", ccAddress],
          },
        })
      }
      if (request.method() === "GET" && data.has(path))
        return route.fulfill({ json: data.get(path) })
      return route.fulfill({ status: 404, json: {} })
    })

    await page.goto(server.resolvedUrls!.local[0])
    const button = (name: string) => page.getByRole("button", { name, exact: true })
    await button("写邮件").click()
    const to = page.getByRole("combobox", { name: "收件人", exact: true })
    const cc = page.getByRole("combobox", { name: "抄送", exact: true })
    const bcc = page.getByRole("combobox", { name: "密送", exact: true })
    const subject = page.getByRole("textbox", { name: "主题", exact: true })
    await to.fill(toAddress)
    await button("抄送").click()
    await cc.fill(ccAddress)
    await button("密送").click()
    await bcc.fill(bccAddress)
    await button("抄送 (1)").click()
    await button("密送 (1)").click()

    const group = button("全部移至密送并去重")
    const undo = button("撤销收件人调整")
    await group.click()
    assert.equal(await to.inputValue(), "")
    assert.equal(await bcc.inputValue(), hidden)
    assert.equal(
      await bcc.evaluate((field: HTMLInputElement) => field === document.activeElement),
      true
    )
    await subject.fill("Shift handover")
    await undo.click()
    assert.equal(await to.inputValue(), toAddress)
    assert.equal(await cc.count(), 0)
    assert.equal(await bcc.count(), 0)
    assert.equal(await subject.inputValue(), "Shift handover")
    await page
      .getByText("有 1 个密送地址也在收件人或抄送栏中，其他收件人可以看到这些地址。", {
        exact: true,
      })
      .waitFor()

    await group.click()
    await button("密送 (2)").click()
    assert.equal(await bcc.count(), 0)
    const send = button("发送")
    const confirm = page.getByRole("dialog", { name: "确认发送这封邮件？" })
    const continueSend = confirm.getByRole("button", { name: "继续发送", exact: true })
    const prepareSend = async () => {
      await send.click()
      await confirm.getByText(warning).waitFor()
    }
    await prepareSend()
    await confirm.getByRole("button", { name: "取消", exact: true }).click()
    await confirm.waitFor({ state: "hidden" })
    assert.equal(submissions.length, 0)

    await prepareSend()
    await continueSend.click()
    await page.getByText("发送失败", { exact: true }).waitFor()
    assert.equal(submissions.length, 1)
    assert.equal(await to.inputValue(), "")
    assert.equal(await cc.count(), 0)
    assert.equal(await bcc.count(), 0)
    assert.equal(await subject.inputValue(), "Shift handover")
    await prepareSend()
    await continueSend.click()
    await to.waitFor({ state: "hidden" })
    assert.equal(submissions.length, 2)
    assert.deepEqual(submissions[1], submissions[0])
    assert.ok(submissions[0].clientToken)
    assert.equal(submissions[0].mailboxId, mailbox.id)
    assert.deepEqual(submissions[0].to, [])
    assert.deepEqual(submissions[0].cc, [])
    assert.deepEqual(submissions[0].bcc, [bccAddress, ccAddress])
  }
)
