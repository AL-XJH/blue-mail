// From apps/web, build once with pnpm exec vite build. Install playwright-core in a
// temporary prefix, then run NODE_PATH=$prefix/node_modules CHROMIUM_PATH=/path/to/chromium \
//   node --test src/lib/mail-visual.lane9.test.ts
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test, type TestContext } from "node:test"
import { preview } from "vite"
import type { MailMessage } from "./api-types"

const email = "reader@example.test"
const date = "2026-01-11T08:00:00Z"
const messages: MailMessage[] = Array.from({ length: 6 }, (_, i) => ({
  id: "m" + i,
  mailboxId: "box",
  folderId: "inbox",
  folder: "Inbox",
  messageUid: "uid" + i,
  imapUid: i + 1,
  imapModseq: 1,
  messageId: "<m" + i + "@example.test>",
  from: "author@example.test",
  fromName: "设计组 " + i,
  to: [email],
  cc: [],
  subject: "进度 " + i + " — " + "LongSubject".repeat(10),
  snippet: "预览 " + i + " " + "详细说明".repeat(15),
  receivedAt: date,
  sentAt: date,
  sizeBytes: 512,
  hasAttachments: false,
  isStarred: false,
  isRead: i !== 1,
}))

const newsletter: MailMessage = {
  ...messages[0],
  hasAttachments: true,
  attachments: [
    {
      id: "logo",
      messageId: "m0",
      contentType: "image/gif",
      contentId: "Logo@news",
      filename: "logo.gif",
      sizeBytes: 34,
      createdAt: date,
    },
  ],
  bodyHtml:
    `<html><head><style>.panel { padding: 16px 80px; }</style></head>
  <body><table width="720" cellspacing="0" cellpadding="0"><tr><td class="panel">
  <img src="cid:logo%40news" alt="蓝色邮件徽标" width="40" height="40">
  <h2>月度报告</h2><div style="padding:32px 16px">本月摘要</div>
  <table style="width:144px"><tr><td><a href="https://example.test/report">查看详情</a></td></tr></table>
  </td></tr></table>
  <blockquote><p>----- Original Message -----<br>From: writer@example.test<br>To: reader@example.test<br>Date: 2026-01-10<br>Subject: History</p>
  ` +
    "<p>历史内容</p>".repeat(18) +
    "</blockquote></body></html>",
}

function gate() {
  let resolve!: () => void
  const promise = new Promise<void>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

// Evaluate inside Chromium. Let canvas composite CSS colors (including alpha and
// color-mix) against the actual stack of solid surfaces before measuring luminance.
function contrast(element: HTMLElement) {
  const ctx = document.createElement("canvas").getContext("2d")!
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
  const backgrounds: string[] = []
  for (let el: HTMLElement | null = element; el; el = el.parentElement) {
    backgrounds.push(getComputedStyle(el).backgroundColor)
  }
  paint("white")
  backgrounds.reverse().forEach(paint)
  const bg = luminance()
  paint(getComputedStyle(element).color)
  const fg = luminance()
  return (Math.max(bg, fg) + 0.05) / (Math.min(bg, fg) + 0.05)
}

// Serve the real production shell and lazy chunks on loopback. Gate responses instead
// of relying on network throttling to catch short-lived loading states.
async function mailbox(deliveryTasks: boolean) {
  const auth = gate()
  const list = gate()
  const tasks = ["a", "b"].map((id) => ({
    id: "task-" + id,
    mailboxId: "box",
    subject: "Delivery " + id,
    snippet: ("Preview " + id + " ").repeat(1500),
    rejectedRecipients: Array.from({ length: 40 }, (_, index) => ({
      recipient: id + index + "@example.test",
      reason: "Mailbox unavailable",
    })),
    source: "webmail",
    recipients: [email],
    to: [email],
    sendAt: date,
    createdAt: date,
  }))
  let retry = false
  const user = {
    id: "reader",
    email,
    role: "user",
    displayName: "Reader",
    limits: {},
    permissions: [
      "mail.access",
      "mail.messages.read",
      "mail.messages.organize",
      "mail.attachments.download",
      ...(deliveryTasks ? ["mail.messages.send", "mail.messages.schedule"] : []),
    ],
  }
  const server = await preview({
    configFile: false,
    preview: { host: "127.0.0.1", port: 0 },
    plugins: [
      {
        name: "mail-fixture",
        configurePreviewServer(server) {
          server.middlewares.use("/api", async (req, res) => {
            const { pathname, searchParams } = new URL(req.url!, "http://localhost")
            const send = (body: unknown, status = 200) => {
              res.writeHead(status, {
                "Content-Type": "application/json",
                "Cache-Control": "no-store",
              })
              res.end(JSON.stringify(body))
            }
            switch (pathname) {
              case "/me":
                await auth.promise
                return send({ user, preferences: { showRemoteImages: false } })
              case "/public/settings":
                return send({ siteName: "Blue Mail" })
              case "/mail/mailboxes":
                return send({
                  items: [
                    {
                      id: "box",
                      userId: user.id,
                      address: email,
                      access: "owner",
                      status: "active",
                    },
                  ],
                })
              case "/mail/folders":
                return send({
                  items: [
                    {
                      id: "inbox",
                      name: "Inbox",
                      role: "inbox",
                      unreadCount: 1,
                      totalCount: messages.length,
                    },
                  ],
                })
              case "/mail/messages/m0":
                return send(newsletter)
              case "/mail/attachments/logo":
                if (searchParams.get("inline") !== "1") return send({}, 404)
                res.writeHead(200, { "Content-Type": "image/gif" })
                res.end(Buffer.from("R0lGODlhAQABAIAAAABm/////ywAAAAAAQABAAACAUwAOw==", "base64"))
                return
              case "/mail/messages": {
                await list.promise
                const q = searchParams.get("q")
                if (q === "retry" && !retry) {
                  retry = true
                  return send({ error: "暂时无法加载邮件" }, 400)
                }
                const items = q === "absent" ? [] : messages
                return send({ items, totalCount: items.length, nextCursor: "" })
              }
              case "/events":
                res.writeHead(204).end()
                return
              case "/mail/labels":
                return send({ items: [] })
              case "/mail/scheduled-sends":
                return send({
                  items: deliveryTasks ? tasks.map((task) => ({ ...task, status: "pending" })) : [],
                })
              case "/mail/send-queue":
                return send({
                  items: deliveryTasks ? tasks.map((task) => ({ ...task, status: "failed" })) : [],
                  total: deliveryTasks ? tasks.length : 0,
                  activeCount: deliveryTasks ? tasks.length : 0,
                })
              default:
                return send({ error: "Unexpected request" }, 404)
            }
          })
        },
      },
    ],
  })
  return { url: server.resolvedUrls!.local[0], auth, list, server }
}

const browserOptions = {
  skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests",
}

async function openInbox(
  t: TestContext,
  mobile: boolean,
  reduceMotion: boolean,
  taskView?: string
) {
  const { chromium } = createRequire(import.meta.url)("playwright-core")
  const inbox = await mailbox(!!taskView)
  const browser = await chromium
    .launch({ executablePath: process.env.CHROMIUM_PATH })
    .catch(async (error: unknown) => {
      await inbox.server.close()
      throw error
    })
  t.after(async () => {
    inbox.auth.resolve()
    inbox.list.resolve()
    try {
      await browser.close()
    } finally {
      await inbox.server.close()
    }
  })
  const page = await browser.newPage({
    viewport: { width: mobile ? 375 : 1440, height: 850 },
    reducedMotion: reduceMotion ? "reduce" : "no-preference",
    hasTouch: mobile,
  })
  page.setDefaultTimeout(15000)
  const errors: string[] = []
  page.on("pageerror", (error: Error) => errors.push(error.message))
  if (mobile) await page.addInitScript(() => localStorage.setItem("blue-mail:theme", "dark"))
  if (taskView) {
    await page.addInitScript((mailView: string) => {
      localStorage.setItem(
        "blue-mail:mail-navigation",
        JSON.stringify({ mailView, mailboxId: "box" })
      )
    }, taskView)
    inbox.auth.resolve()
    inbox.list.resolve()
  }
  await page.goto(inbox.url)
  return { inbox, page, errors }
}

for (const view of ["scheduled", "sendQueue"]) {
  test(
    view + " switches tasks in the same reader without loading again",
    browserOptions,
    async (t) => {
      const { page, errors } = await openInbox(t, false, false, view)
      const reader = page.locator("[data-mail-reader]")
      const row = (id: string) => page.locator(`[data-mail-row-id="task-${id}"]`)
      await row("a").click()
      const heading = reader.getByRole("heading", { name: "Delivery a", exact: true })
      await heading.waitFor()
      const apiReads: string[] = []
      page.on("request", (request: { url(): string }) => {
        const path = new URL(request.url()).pathname
        if (/^\/api\/mail\/(scheduled-sends|send-queue|messages)(?:\/|$)/.test(path))
          apiReads.push(path)
      })
      const viewport = reader.locator("[data-radix-scroll-area-viewport]")
      const readerNode = await reader.elementHandle()
      const bodyNode = await viewport.elementHandle()
      const flash = await page.evaluateHandle(() => {
        const selector = "#bm-startup, .route-loading, [data-mail-skeleton], .skeleton-shimmer"
        const state = { flashed: false }
        new MutationObserver((entries) => {
          for (const entry of entries)
            for (const node of entry.addedNodes)
              if (
                node instanceof Element &&
                (node.matches(selector) || node.querySelector(selector))
              )
                state.flashed = true
        }).observe(document.getElementById("root")!, { childList: true, subtree: true })
        return state
      })
      for (const id of ["b", "a"]) {
        await viewport.evaluate((el: HTMLElement) => {
          el.scrollTop = el.scrollHeight
          if (el.scrollTop === 0)
            throw new Error(
              `Expected a scrollable task body (${el.clientHeight}/${el.scrollHeight}): ${el.textContent?.slice(0, 160)}`
            )
        })
        await row(id).click()
        await reader.getByRole("heading", { name: "Delivery " + id, exact: true }).waitFor()
        assert.equal(
          await reader.evaluate(
            (node: Element, original: Element) => node === original,
            readerNode
          ),
          true
        )
        assert.equal(
          await viewport.evaluate(
            (node: HTMLElement, original: HTMLElement) => node === original && node.scrollTop === 0,
            bodyNode
          ),
          true
        )
      }
      assert.deepEqual(await flash.jsonValue(), { flashed: false })
      assert.deepEqual(apiReads, [])
      assert.deepEqual(errors, [])
    }
  )
}

for (const mobile of [false, true]) {
  test(
    (mobile ? "narrow dark reduced-motion" : "desktop light") +
      " inbox from sign-in through recovery",
    browserOptions,
    async (t) => {
      const { inbox, page, errors } = await openInbox(t, mobile, mobile)
      const loading = page.locator("#bm-startup")
      await loading.waitFor()
      assert.equal(await loading.getAttribute("role"), "status")
      assert.equal(await loading.getAttribute("aria-busy"), "true")
      assert.equal(
        await page.evaluate(() => getComputedStyle(document.documentElement).colorScheme),
        mobile ? "dark" : "light"
      )
      inbox.auth.resolve()
      const search = page.getByRole("textbox", { name: "搜索邮件" })
      const skeletons = page.locator('[data-mail-skeleton="row"]')
      await skeletons.first().waitFor({ state: "attached" })
      assert.equal(await skeletons.first().isVisible(), false)
      assert.equal(await search.isVisible(), false)
      assert.ok(await loading.isVisible())
      assert.equal(await loading.locator("img, svg").count(), 0)
      const before: { w: number; h: number; animated: boolean; hidden: boolean }[] =
        await skeletons.evaluateAll((rows: HTMLElement[]) =>
          rows.map((row) => ({
            hidden: !!row.closest('[aria-hidden="true"]'),
            h: row.offsetHeight,
            w: row.offsetWidth,
            animated: row
              .getAnimations({ subtree: true })
              .some((a) => Number(a.effect?.getComputedTiming().endTime) > 1),
          }))
        )

      assert.ok(
        before.length > 1 &&
          before.every((r) => r.hidden && r.w > 0 && r.h > 0 && r.animated === !mobile)
      )
      inbox.list.resolve()
      const rows = page.locator("[data-mail-row-id]")
      await rows.last().waitFor()
      await search.waitFor()
      assert.equal(await loading.count(), 0)
      assert.equal(await rows.count(), messages.length)
      assert.equal(await skeletons.count(), 0)
      const after = await rows.evaluateAll((rows: HTMLElement[]) =>
        rows.map((row) => ({
          w: row.offsetWidth,
          h: row.offsetHeight,
          overflow: row.scrollWidth - row.clientWidth,
        }))
      )
      t.diagnostic("Row heights, skeleton to content: " + before[0].h + " → " + after[0].h + " px")
      for (const row of after) {
        assert.equal(row.h, after[0].h, "long subjects should not change the row height")
        assert.ok(row.overflow <= 1)
        assert.ok(Math.abs(row.w - before[0].w) <= 1)
        if (!mobile) assert.ok(Math.abs(row.h - before[0].h) <= 1)
      }
      const subject = (i: number) => rows.nth(i).getByText(messages[i].subject, { exact: true })
      const weight = (el: HTMLElement) => Number(getComputedStyle(el).fontWeight)
      assert.ok((await subject(1).evaluate(weight)) > (await subject(0).evaluate(weight)))
      assert.ok(
        await subject(0).evaluate(
          (el: HTMLElement) =>
            el.clientWidth > 0 &&
            el.scrollWidth > el.clientWidth &&
            getComputedStyle(el).textOverflow === "ellipsis"
        )
      )
      const snippet = rows
        .first()
        .getByText(messages[0].snippet, { exact: true })
        .filter({ visible: true })
      const ratio = await snippet.evaluate(contrast)
      t.diagnostic("Preview contrast: " + ratio.toFixed(2))
      assert.ok(ratio >= 4.5)
      if (!mobile) {
        await rows.first().focus()
        await page.keyboard.press("ArrowDown")
        assert.ok(
          await rows
            .nth(1)
            .evaluate(
              (el: HTMLElement) =>
                el === document.activeElement && getComputedStyle(el).boxShadow !== "none"
            )
        )
        await page.keyboard.press("Tab")
        const checkbox = rows.nth(1).getByRole("checkbox", { name: "选择邮件" })
        await page.waitForFunction(
          () =>
            document.activeElement?.getAttribute("role") === "checkbox" &&
            getComputedStyle(document.activeElement).opacity === "1"
        )
        assert.ok(await checkbox.evaluate((el: HTMLElement) => el === document.activeElement))
        assert.equal(await page.getByRole("button", { name: "主题外观" }).count(), 0)
        const commands = page.getByRole("button", { name: "命令面板" })
        const font = (el: HTMLElement) => getComputedStyle(el).fontSize
        const menuSize = await page.getByRole("button", { name: "收起侧栏" }).evaluate(font)
        assert.equal(await commands.evaluate(font), menuSize)
        await commands.click()
        const dialog = page.getByRole("dialog", { name: "命令面板" })
        assert.equal(await dialog.getByRole("option").first().evaluate(font), menuSize)
        assert.equal(await dialog.getByRole("heading").evaluate(font), menuSize)
        await page.keyboard.press("Escape")
        await dialog.waitFor({ state: "hidden" })
        await page.evaluate(() => {
          const key = "blue-mail:theme"
          localStorage.setItem(key, "dark")
          window.dispatchEvent(new StorageEvent("storage", { key, newValue: "dark" }))
        })
        await page.waitForFunction(
          () =>
            getComputedStyle(document.documentElement).colorScheme === "dark" &&
            !document.documentElement.classList.contains("theme-transition")
        )
        assert.equal(await page.evaluate(() => localStorage.getItem("blue-mail:theme")), "dark")
        await snippet.evaluate(async (el: HTMLElement) => {
          for (let node: HTMLElement | null = el; node; node = node.parentElement)
            await Promise.allSettled(node.getAnimations().map((animation) => animation.finished))
        })
        assert.ok((await snippet.evaluate(contrast)) >= 4.5)
      }
      await search.fill("absent")
      const empty = page.getByText("当前搜索没有匹配的邮件", { exact: true })
      await empty.waitFor()
      assert.ok((await empty.evaluate(contrast)) >= 4.5)
      const centered = await empty.evaluate((el: HTMLElement) => {
        const icon = el.parentElement!.querySelector("svg")!.getBoundingClientRect()
        const label = el.getBoundingClientRect()
        return (
          icon.width > 0 &&
          icon.bottom < label.top &&
          Math.abs(icon.left + icon.width / 2 - label.left - label.width / 2) < 1
        )
      })
      assert.ok(centered, "empty icon should be centered above the search guidance")
      assert.equal(await rows.count(), 0)
      assert.equal(await page.getByText("收件箱暂时为空").count(), 0)
      await search.fill("retry")
      const alert = page.getByRole("alert").filter({ hasText: "暂时无法加载邮件" })
      await alert.waitFor()
      assert.equal(await empty.count(), 0)
      const retry = alert.getByRole("button", { name: "重试" })
      assert.ok((await retry.evaluate(contrast)) >= 4.5)
      await retry.click()
      await rows.last().waitFor()
      await search.waitFor()
      assert.equal(await loading.count(), 0)
      assert.equal(await alert.count(), 0)
      assert.equal(await rows.count(), messages.length)
      assert.deepEqual(errors, [])
    }
  )

  for (const reduceMotion of [false, true]) {
    test(
      (mobile ? "narrow dark" : "desktop light") +
        (reduceMotion ? " reduced-motion" : "") +
        " reader sizes newsletter, logo and collapsible replies",
      browserOptions,
      async (t) => {
        const { inbox, page, errors } = await openInbox(t, mobile, reduceMotion)
        inbox.auth.resolve()
        inbox.list.resolve()
        await page.locator('[data-mail-row-id="m0"]').click()
        const frame = page.locator('iframe[title="邮件正文"]')
        const mail = frame.contentFrame()
        const heading = mail.getByRole("heading", { name: "月度报告" })
        await heading.waitFor()
        const logo = mail.getByRole("img", { name: "蓝色邮件徽标" })
        assert.ok(
          await logo.evaluate(async (img: HTMLImageElement) => {
            await img.decode()
            return img.naturalWidth > 0 && img.width === 40 && img.height === 40
          })
        )
        const summary = mail.locator("summary")
        await summary.waitFor()
        const layout = await heading.evaluate((h: HTMLElement) => {
          const outer = h.closest("table")!
          const padding = getComputedStyle(h.parentElement!)
          const inset = getComputedStyle(h.nextElementSibling!)
          return {
            width: document.documentElement.clientWidth,
            overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
            outer: outer.offsetWidth,
            button: outer.querySelector("table")!.offsetWidth,
            horizontal: [padding.paddingLeft, padding.paddingRight],
            vertical: [padding.paddingTop, padding.paddingBottom],
            inset: [inset.paddingLeft, inset.paddingRight],
          }
        })
        t.diagnostic("Reader width: " + layout.width + " px, newsletter: " + layout.outer + " px")
        assert.equal(layout.overflow, 0)
        assert.equal(layout.outer, Math.min(720, layout.width))
        assert.equal(layout.button, 144)
        const pad = mobile ? "24px" : "80px"
        assert.deepEqual(layout.horizontal, [pad, pad])
        assert.deepEqual(layout.vertical, ["16px", "16px"])
        assert.deepEqual(layout.inset, ["16px", "16px"])
        for (const text of [heading, summary, mail.getByRole("link", { name: "查看详情" })]) {
          assert.ok((await text.evaluate(contrast)) >= 4.5, "insufficient contrast in message body")
        }
        const quote = mail.locator("blockquote")
        assert.equal(await quote.isVisible(), false)
        // Wait for frame measurement, not a hard-coded timeout or the initial placeholder height.
        const measured = async () => {
          await page.waitForFunction(() => {
            const frame = document.querySelector<HTMLIFrameElement>('iframe[title="邮件正文"]')
            const doc = frame?.contentDocument
            if (!frame || !doc || doc.body.offsetHeight <= 180) return false
            // A trailing quote margin can extend beyond body.offsetHeight.
            // Nothing should scroll inside the message, even when expanded.
            if (doc.documentElement.scrollHeight > frame.clientHeight + 1) return false
            return (
              doc.querySelector("details")?.open ||
              Math.abs(frame.clientHeight - doc.body.offsetHeight) <= 1
            )
          })
          return frame.evaluate((el: HTMLElement) => el.offsetHeight)
        }
        const initial = await measured()
        await summary.press("Enter")
        await quote.waitFor({ state: "visible" })
        const expanded = await measured()
        assert.ok(expanded > initial + 300)
        await summary.press("Space")
        await quote.waitFor({ state: "hidden" })
        // Check the inner layout independently of the host viewport. Chromium can
        // retain the expanded iframe height even after details has collapsed.
        const collapsed = await frame.evaluate(async (frame: HTMLIFrameElement) => {
          await new Promise<number>(requestAnimationFrame)
          await new Promise<number>(requestAnimationFrame)
          const doc = frame.contentDocument!
          return {
            body: doc.body.offsetHeight,
            frame: frame.offsetHeight,
            focused: doc.activeElement === doc.querySelector("summary"),
          }
        })
        assert.ok(collapsed.focused)
        assert.equal(collapsed.body, initial)
        if (!reduceMotion)
          assert.equal(await measured(), initial, "reader should release the expanded space")
        t.diagnostic(
          "Reader height (collapsed, expanded, refolded): " +
            [initial, expanded, collapsed.frame].join(" → ")
        )
        assert.deepEqual(errors, [])
      }
    )
  }
}
