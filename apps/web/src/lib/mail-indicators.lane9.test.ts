// From apps/web after a production build, with playwright-core on NODE_PATH:
// CHROMIUM_PATH=/path/to/chromium node --test src/lib/mail-indicators.lane9.test.ts
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test, type TestContext } from "node:test"
import { preview } from "vite"
import type { MailMessage } from "./api-types"

const email = "reader@example.test"
const user = {
  id: "reader",
  email,
  displayName: "Reader",
  role: "user",
  limits: {},
  permissions: ["mail.access", "mail.messages.read"],
}
const unknown = "蓝色工作组"
const known = "Design & QA"
const messages: MailMessage[] = [unknown, known, unknown].map((fromName, i) => ({
  id: "m" + i,
  mailboxId: "work",
  folderId: "inbox",
  folder: "Inbox",
  messageUid: "uid" + i,
  imapUid: i + 1,
  imapModseq: 1,
  messageId: "<m" + i + "@example.test>",
  from: "updates@NEWS.example.test",
  fromName,
  to: [email],
  cc: [],
  subject: i === 0 ? "登录验证码" : "周报 " + i,
  snippet: i === 0 ? "验证码为 012345。" + "预览文本".repeat(24) : "项目摘要",
  receivedAt: "2026-02-01T10:00:00Z",
  sentAt: "2026-02-01T10:00:00Z",
  sizeBytes: 1024,
  hasAttachments: false,
  isStarred: false,
  isRead: true,
}))
const browserOptions = {
  skip: !process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests",
}

async function openMail(t: TestContext, mobile: boolean) {
  const { chromium } = createRequire(import.meta.url)("playwright-core")
  const avatars: { domain: string | null; name: string | null; referer?: string }[] = []
  let miss!: () => void
  const pending = new Promise<void>((resolve) => {
    miss = resolve
  })
  const server = await preview({
    configFile: false,
    preview: { host: "127.0.0.1", port: 0 },
    plugins: [
      {
        name: "mail-indicators",
        configurePreviewServer(server) {
          server.middlewares.use("/api", async (req, res) => {
            const { pathname, searchParams } = new URL(req.url!, "http://localhost")
            res.setHeader("Cache-Control", "no-store")
            const send = (data: unknown) =>
              res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify(data))
            switch (pathname) {
              case "/me":
                return send({ user, preferences: { showRemoteImages: false } })
              case "/public/settings":
                return send({ siteTitle: "Blue Mail" })
              case "/events":
                return res.writeHead(204).end()
              case "/mail/mailboxes":
                return send({
                  items: [
                    {
                      id: "work",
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
                      unreadCount: 0,
                      totalCount: messages.length,
                    },
                  ],
                })
              case "/mail/messages":
                return send({ items: messages, totalCount: messages.length, nextCursor: "" })
              case "/mail/sender-avatar": {
                const name = searchParams.get("name")
                avatars.push({
                  domain: searchParams.get("domain"),
                  name,
                  referer: req.headers.referer,
                })
                if (name === known)
                  return res
                    .writeHead(200, { "Content-Type": "image/svg+xml" })
                    .end(
                      '<svg xmlns="http://www.w3.org/2000/svg" width="32" height="16"><rect width="32" height="16" fill="#3182ce"/></svg>'
                    )
                await pending
                return res.writeHead(404).end()
              }
              default: {
                const message = messages.find((m) => pathname === "/mail/messages/" + m.id)
                if (message) return send({ ...message, bodyText: message.snippet })
                return res.writeHead(404).end("{}")
              }
            }
          })
        },
      },
    ],
  })
  t.after(async () => {
    miss()
    await server.close()
  })
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(async () => browser.close())
  const context = await browser.newContext({
    viewport: { width: mobile ? 375 : 1440, height: 850 },
    hasTouch: mobile,
    reducedMotion: mobile ? "reduce" : "no-preference",
  })
  const page = await context.newPage()
  page.setDefaultTimeout(15000)
  const errors: string[] = []
  page.on("pageerror", (e: Error) => errors.push(e.message))
  await page.addInitScript((dark: boolean) => {
    localStorage.setItem("blue-mail:theme", dark ? "dark" : "light")
    // Keep browser tests independent of host clipboard permissions and contents.
    navigator.clipboard.writeText = async (text) => {
      if (sessionStorage.getItem("denyCopy")) throw new DOMException("Denied", "NotAllowedError")
      sessionStorage.setItem("copies", (sessionStorage.getItem("copies") || "") + text)
    }
  }, mobile)
  const url = server.resolvedUrls!.local[0]
  await page.goto(url)
  const row = page.locator('[data-mail-row-id="m0"]')
  await row.waitFor()
  assert.equal(
    await page.evaluate(() => getComputedStyle(document.documentElement).colorScheme),
    mobile ? "dark" : "light"
  )
  return { page, row, miss, avatars, url, errors }
}

async function chipState(button: HTMLElement) {
  await Promise.all(button.getAnimations({ subtree: true }).map((a) => a.finished))
  const code = button.querySelector("code")!
  const icon = button.querySelector("svg")!
  const text = code.getBoundingClientRect()
  const glyph = icon.getBoundingClientRect()
  const box = button.getBoundingClientRect()
  const snippet = button.nextElementSibling!
  const preview = snippet.getBoundingClientRect()
  return {
    dimensions: [
      box.width,
      box.height,
      preview.left,
      preview.width,
      button.closest<HTMLElement>("[data-mail-row-id]")!.offsetHeight,
    ],
    aligned:
      text.width > 0 &&
      glyph.width > 0 &&
      text.left >= box.left &&
      text.right < glyph.left &&
      glyph.right <= box.right &&
      Math.abs(text.top + text.bottom - glyph.top - glyph.bottom) <= 1,
    truncated:
      box.right < preview.left &&
      preview.width > 0 &&
      snippet.scrollWidth > snippet.clientWidth &&
      getComputedStyle(snippet).textOverflow === "ellipsis",
    digits: getComputedStyle(code).fontVariantNumeric,
    color: getComputedStyle(code).color,
    fill: getComputedStyle(button).backgroundColor,
    iconOpacity: Number(getComputedStyle(icon).opacity),
    animated:
      getComputedStyle(icon).animationName !== "none" &&
      parseFloat(getComputedStyle(icon).animationDuration) > 0.001,
  }
}

function metaLayout(meta: HTMLElement) {
  const slot = meta.firstElementChild!.getBoundingClientRect()
  const name = meta.querySelector("span[title]")!.getBoundingClientRect()
  const copy = meta.querySelector('[aria-label="复制发件人地址"]')!.getBoundingClientRect()
  const search = meta.querySelector('[aria-label="搜索发件人地址"]')!.getBoundingClientRect()
  return {
    size: [slot.width, slot.height],
    radius: getComputedStyle(meta.firstElementChild!).borderRadius,
    inset: name.left - slot.right,
    controlsFit:
      copy.width >= 24 &&
      copy.right < search.left &&
      search.right <= meta.getBoundingClientRect().right + 1 &&
      Math.abs(copy.top - search.top) < 1,
    overflows: meta.scrollWidth > meta.clientWidth + 1,
  }
}

for (const mobile of [false, true]) {
  const mode = mobile ? "dark touch with reduced motion" : "light desktop keyboard"
  test(
    mode + " copies a code without moving the preview or opening the message",
    browserOptions,
    async (t) => {
      const { page, row, errors } = await openMail(t, mobile)
      const copy = row.getByRole("button", { name: "复制验证码", exact: true })
      const copied = row.getByRole("button", { name: "已复制", exact: true })
      assert.equal(await copy.innerText(), "012345")
      const before = await copy.evaluate(chipState)
      assert.ok(before.aligned && before.truncated && !before.animated)
      assert.ok(before.digits.includes("tabular-nums"))
      if (mobile) await copy.tap()
      else await copy.press("Space")
      const success = await copied.evaluate(chipState)
      assert.ok(success.aligned && success.truncated)
      assert.deepEqual(success.dimensions, before.dimensions)
      assert.notEqual(success.color, before.color)
      assert.notEqual(success.fill, before.fill)
      assert.equal(success.iconOpacity, 1)
      assert.equal(success.animated, !mobile)
      await copy.waitFor()
      const restored = await copy.evaluate(chipState)
      assert.deepEqual(restored.dimensions, before.dimensions)
      assert.equal(restored.color, before.color)
      assert.equal(restored.fill, before.fill)
      assert.equal(restored.animated, false)
      assert.equal(await page.evaluate(() => sessionStorage.getItem("copies")), "012345")
      assert.equal(await page.locator("[data-message-meta]").count(), 0)
      assert.deepEqual(errors, [])
    }
  )

  test(
    mode + " shows a dismissible copy failure and allows a retry in the same row",
    browserOptions,
    async (t) => {
      const { page, row, errors } = await openMail(t, mobile)
      await page.evaluate(() => sessionStorage.setItem("denyCopy", "1"))
      const copy = row.getByRole("button", { name: "复制验证码", exact: true })
      const before = await copy.evaluate(chipState)
      if (mobile) await copy.tap()
      else await copy.press("Enter")
      const notice = page
        .locator('[data-state="open"]')
        .filter({ has: page.getByText("复制失败", { exact: true }) })
      await notice.waitFor()
      assert.equal(await page.evaluate(() => sessionStorage.getItem("copies")), null)
      const bounds = await notice.evaluate(async (el: HTMLElement) => {
        await Promise.all(el.getAnimations().map((a) => a.finished))
        const rect = el.getBoundingClientRect()
        return {
          top: rect.top,
          bottom: window.innerHeight - rect.bottom,
          fits:
            rect.left >= 0 &&
            rect.right <= window.innerWidth &&
            el.scrollWidth <= el.clientWidth + 1,
          raised:
            getComputedStyle(el).boxShadow !== "none" &&
            parseFloat(getComputedStyle(el).borderRadius) > 0,
        }
      })
      assert.ok(bounds.fits && bounds.raised && bounds.top >= 0 && bounds.bottom >= 0)
      assert.equal(bounds.top < bounds.bottom, mobile)
      const close = notice.getByRole("button", { name: "关闭" })
      await close.focus()
      await page.waitForFunction(
        () =>
          document.activeElement?.hasAttribute("toast-close") &&
          getComputedStyle(document.activeElement).opacity === "1"
      )
      await page.keyboard.press("Enter")
      await notice.waitFor({ state: "hidden" })
      await page.evaluate(() => sessionStorage.removeItem("denyCopy"))
      assert.deepEqual((await copy.evaluate(chipState)).dimensions, before.dimensions)
      await copy.press("Enter")
      await row.getByRole("button", { name: "已复制" }).waitFor()
      assert.equal(await page.evaluate(() => sessionStorage.getItem("copies")), "012345")
      assert.equal(await page.locator("[data-message-meta]").count(), 0)
      assert.deepEqual(errors, [])
    }
  )

  test(
    mode + " preserves reader alignment through a missing logo, a brand and cross-tab preferences",
    browserOptions,
    async (t) => {
      const { page, row, miss, avatars, url, errors } = await openMail(t, mobile)
      if (mobile) await row.tap()
      else await row.press("Enter")
      const meta = page.locator("[data-message-meta]")
      const logo = meta.locator(":scope > img")
      const initial = meta.locator(':scope > span[aria-hidden="true"]')
      await logo.waitFor()
      const reserved = await meta.evaluate(metaLayout)
      assert.deepEqual(reserved.size, [40, 40])
      assert.ok(parseFloat(reserved.radius) > 0)
      assert.ok(reserved.inset > 0 && reserved.controlsFit && !reserved.overflows)
      miss()
      assert.equal(await initial.innerText(), "蓝")
      assert.deepEqual(await meta.evaluate(metaLayout), reserved)
      assert.ok(
        await initial.evaluate((el: HTMLElement) => {
          const style = getComputedStyle(el)
          return style.justifyContent === "center" && style.alignItems === "center"
        })
      )
      const next = page.getByRole("button", { name: "下一封", exact: true })
      await next.click()
      await meta.getByText(known, { exact: true }).waitFor()
      assert.ok(
        await logo.evaluate(async (img: HTMLImageElement) => {
          await img.decode()
          return (
            img.naturalWidth === 2 * img.naturalHeight &&
            img.naturalHeight > 0 &&
            getComputedStyle(img).objectFit === "contain" &&
            img.getAttribute("alt") === "" &&
            new URL(img.src).origin === location.origin
          )
        })
      )
      assert.deepEqual(await meta.evaluate(metaLayout), reserved)
      await next.click()
      await meta.getByText(unknown, { exact: true }).waitFor()
      assert.equal(await initial.innerText(), "蓝")

      const profile = await page.context().newPage()
      profile.setDefaultTimeout(15000)
      profile.on("pageerror", (e: Error) => errors.push(e.message))
      await profile.goto(new URL("profile", url).href)
      const toggle = profile
        .getByText("显示发件人图标", { exact: true })
        .locator("../..")
        .getByRole("switch")
      assert.equal(await toggle.getAttribute("aria-checked"), "true")
      const thumb = (el: HTMLElement) => {
        const knob = el.firstElementChild!.getBoundingClientRect()
        const track = el.getBoundingClientRect()
        return {
          right: knob.left + knob.right > track.left + track.right,
          contained:
            knob.left >= track.left &&
            knob.right <= track.right &&
            Math.abs(knob.top + knob.bottom - track.top - track.bottom) < 1,
        }
      }
      assert.deepEqual(await toggle.evaluate(thumb), { right: true, contained: true })
      await toggle.press("Space")
      await initial.waitFor({ state: "detached" })
      await toggle.evaluate(async (el: HTMLElement) => {
        await Promise.all(el.getAnimations({ subtree: true }).map((a) => a.finished))
      })
      assert.deepEqual(await toggle.evaluate(thumb), { right: false, contained: true })
      assert.equal(await logo.count(), 0)
      assert.ok(
        await meta.evaluate(
          (el: HTMLElement) =>
            Math.abs(
              el.firstElementChild!.getBoundingClientRect().left - el.getBoundingClientRect().left
            ) < 1
        )
      )
      await toggle.press("Space")
      await initial.waitFor()
      assert.deepEqual(await meta.evaluate(metaLayout), reserved)
      assert.deepEqual(
        avatars,
        [unknown, known].map((name) => ({ domain: "news.example.test", name, referer: undefined }))
      )
      assert.deepEqual(errors, [])
    }
  )
}
