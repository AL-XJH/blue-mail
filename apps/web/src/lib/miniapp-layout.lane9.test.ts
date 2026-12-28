// Build with pnpm exec vite build --manifest, then run this file with node --test.
// Set CHROMIUM_PATH to a local Chromium and make playwright-core available on NODE_PATH.
import assert from "node:assert/strict"
import { existsSync, readFileSync } from "node:fs"
import { createRequire } from "node:module"
import { test } from "node:test"
import { gzipSync } from "node:zlib"
import { preview, type Manifest } from "vite"

const manifestFile = new URL("../../dist/.vite/manifest.json", import.meta.url)
const mailbox = {
  id: "review",
  address: "long-department-mailbox@correspondence.example.test",
  access: "owner",
}
const subject = "QuarterlyDesignReview".repeat(6)
const sender = "Long review team at the correspondence department"
const snippet = "A readable preview, even in a narrow inbox."
const message = {
  id: "design-review",
  mailboxId: mailbox.id,
  folder: "Inbox",
  subject,
  from: "review-team@correspondence.example.test",
  fromName: sender,
  to: [mailbox.address],
  cc: [],
  receivedAt: "2026-01-05T13:47:00Z",
  snippet,
  isRead: false,
  isStarred: true,
}

function gate() {
  let release!: () => void
  const ready = new Promise<void>((resolve) => {
    release = resolve
  })
  return { ready, release }
}

function bounds(el: Element) {
  const { left, right, top, bottom, width, height } = el.getBoundingClientRect()
  return { left, right, top, bottom, width, height }
}

// Canvas resolves colors such as color-mix() and composites translucent surfaces
// over their ancestors before measuring sRGB contrast. The sampled text has no images.
function contrast(el: Element) {
  const doc = el.ownerDocument
  const style = (element: Element) => doc.defaultView!.getComputedStyle(element)
  const ctx = doc.createElement("canvas").getContext("2d")!
  const paint = (color: string) => {
    ctx.fillStyle = color
    ctx.fillRect(0, 0, 1, 1)
  }
  const luminance = () => {
    const [r, g, b] = Array.from(ctx.getImageData(0, 0, 1, 1).data, (value) => {
      const channel = value / 255
      return channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4
    })
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  const surfaces: Element[] = []
  for (let node: Element | null = el; node; node = node.parentElement) surfaces.unshift(node)
  paint("white")
  for (const node of surfaces) paint(style(node).backgroundColor)
  const bg = luminance()
  paint(style(el).color)
  const fg = luminance()
  return (Math.max(fg, bg) + 0.05) / (Math.min(fg, bg) + 0.05)
}

function motion(el: Element) {
  const style = getComputedStyle(el)
  return { duration: parseFloat(style.animationDuration), repeats: style.animationIterationCount }
}

function assetResponses(
  page: {
    on: (
      event: "response",
      observe: (response: { url(): string; ok(): boolean; body(): Promise<Buffer> }) => void
    ) => unknown
  },
  origin: string
) {
  const files = new Map<string, () => Promise<Buffer>>()
  page.on("response", (response) => {
    const url = new URL(response.url())
    if (url.origin === origin && response.ok() && /\.(?:js|css)$/.test(url.pathname)) {
      files.set(url.pathname, () => response.body())
    }
  })
  return files
}

test(
  "Mini App keeps the dark mobile inbox and reader usable across loading states",
  {
    skip:
      (!process.env.CHROMIUM_PATH && "set CHROMIUM_PATH and NODE_PATH for browser tests") ||
      (!existsSync(manifestFile) && "run pnpm exec vite build --manifest first"),
  },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const manifest: Manifest = JSON.parse(readFileSync(manifestFile, "utf8"))
    const chunk = (key: string) => {
      assert.ok(manifest[key], "missing Vite chunk " + key)
      return "/" + manifest[key].file
    }
    const session = gate()
    const list = gate()
    const detail = gate()
    const user = { id: "reader", role: "user", permissions: ["mail.access", "mail.messages.read"] }
    let authenticated = false
    const server = await preview({
      configFile: false,
      preview: { host: "127.0.0.1", port: 0 },
      plugins: [
        {
          name: "miniapp-layout-fixtures",
          configurePreviewServer(server) {
            server.middlewares.use("/api", async (req, res) => {
              const url = new URL(req.url ?? "/", "http://fixture.test")
              const json = (body: unknown, status = 200) => {
                res
                  .writeHead(status, {
                    "Cache-Control": "no-store",
                    "Content-Type": "application/json",
                  })
                  .end(JSON.stringify(body))
              }
              switch (url.pathname) {
                case "/public/settings":
                  return json({ siteTitle: "Blue Mail", telegramMiniAppEnabled: true })
                case "/me":
                  return authenticated
                    ? json({ user, preferences: { showRemoteImages: false } })
                    : json({}, 401)
                case "/telegram/miniapp/session":
                  await session.ready
                  authenticated = true
                  return json({ ok: true, user })
                case "/mail/mailboxes":
                  return json({
                    items: [mailbox, { ...mailbox, id: "other", address: "other@example.test" }],
                  })
                case "/mail/messages":
                  await list.ready
                  return json({ items: url.searchParams.get("folder") === "Sent" ? [] : [message] })
                case "/mail/messages/design-review":
                  await detail.ready
                  return json({
                    ...message,
                    isRead: true,
                    bodyHtml: "<p>Agenda</p><p>" + "ReviewNotes".repeat(28) + "</p>",
                  })
                default:
                  return json({}, 404)
              }
            })
          },
        },
      ],
    })
    t.after(async () => {
      session.release()
      list.release()
      detail.release()
      await server.close()
    })
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(async () => browser.close())
    const base = new URL(server.resolvedUrls!.local[0])
    const sdk = "/telegram-web-app.js"
    const mini = chunk("src/pages/miniapp.tsx")
    const reader = [
      chunk("src/components/miniapp-message-body.tsx"),
      chunk("src/components/mail-html-frame.tsx"),
    ]
    const login = await browser.newPage()
    const loginFiles = assetResponses(login, base.origin)
    await login.goto(new URL("login", base).href)
    await login.getByRole("heading", { name: "账号登录" }).waitFor()
    for (const file of [sdk, mini, ...reader]) assert.ok(!loginFiles.has(file), file)
    await login.close()

    const page = await browser.newPage({
      viewport: { width: 320, height: 640 },
      isMobile: true,
      hasTouch: true,
      reducedMotion: "reduce",
      colorScheme: "dark",
      timezoneId: "UTC",
    })
    page.setDefaultTimeout(10_000)
    const files = assetResponses(page, base.origin)
    const errors: string[] = []
    page.on("pageerror", (error: Error) => errors.push(error.message))
    await page.addInitScript(() => {
      if (window !== window.top) return
      localStorage.setItem("blue-mail:theme", "dark")
      // Embed the real SDK and emulate only the native bridge's transport.
      Reflect.set(window, "TelegramWebviewProxy", {
        postEvent(name: string, payload: string) {
          if (name === "web_app_set_header_color" || name === "web_app_set_background_color") {
            const { color } = JSON.parse(payload)
            if (color) sessionStorage.setItem(name, color)
          }
        },
      })
    })
    await page.goto(new URL("tg#tgWebAppVersion=8.0&tgWebAppData=fixture-launch", base).href)
    const booting = page.getByText("正在打开邮箱…", { exact: true })
    await booting.waitFor()
    await page.waitForFunction(() => sessionStorage.getItem("web_app_set_background_color"))
    const chromeMatches = await page.evaluate(() => {
      const ctx = document.createElement("canvas").getContext("2d")!
      ctx.fillStyle = getComputedStyle(document.body).backgroundColor
      return ["header", "background"].every(
        (name) => sessionStorage.getItem("web_app_set_" + name + "_color") === ctx.fillStyle
      )
    })
    assert.ok(chromeMatches, "Telegram header and background match the dark page")
    const bootBox = await booting.evaluate(bounds)
    assert.ok(Math.abs(bootBox.left + bootBox.right - 320) <= 1, "launch state is centered")
    assert.equal(
      await page.evaluate(() => getComputedStyle(document.documentElement).colorScheme),
      "dark"
    )
    assert.ok((await booting.evaluate(contrast)) >= 4.5, "launch label contrast")
    const spinner = booting.locator("svg")
    const reduced = await spinner.evaluate(motion)
    assert.equal(reduced.repeats, "1")
    assert.ok(reduced.duration < 0.001, "reduced-motion spinner ends within 1 ms")
    await page.emulateMedia({ reducedMotion: "no-preference" })
    assert.equal((await spinner.evaluate(motion)).repeats, "infinite")
    await page.emulateMedia({ reducedMotion: "reduce" })

    await page.evaluate(() => {
      const receive = Reflect.get(window, "TelegramGameProxy_receiveEvent")
      receive("viewport_changed", { height: 600, is_expanded: true, is_state_stable: true })
      receive("safe_area_changed", { bottom: 24 })
    })
    session.release()
    const header = page.getByRole("banner")
    const main = page.getByRole("main")
    const compose = page.getByRole("button", { name: "写信" })
    await page.getByRole("heading", { name: "收件箱" }).waitFor()
    const skeleton = main.locator(".skeleton-shimmer")
    await skeleton.first().waitFor()
    assert.ok((await skeleton.first().evaluate(motion)).duration < 0.001)
    const fixed = { header: await header.evaluate(bounds), compose: await compose.evaluate(bounds) }
    assert.ok(fixed.compose.height >= 44)
    assert.ok(600 - fixed.compose.bottom >= 24, "compose clears the host safe area")
    assert.ok((await compose.evaluate(contrast)) >= 4.5, "compose action contrast")
    const noHorizontalScroll = (el: Element) => el.scrollWidth === el.clientWidth
    assert.ok(await header.evaluate(noHorizontalScroll))
    assert.ok(await main.evaluate(noHorizontalScroll))

    await page.evaluate(() => {
      Reflect.get(window, "TelegramGameProxy_receiveEvent")("viewport_changed", {
        height: 440,
        is_expanded: true,
        is_state_stable: false,
      })
    })
    assert.deepEqual(
      await compose.evaluate(bounds),
      fixed.compose,
      "unstable host height must not move the footer"
    )
    list.release()
    const row = main.getByRole("button", { name: /QuarterlyDesignReview/ })
    await row.waitFor()
    await skeleton.first().waitFor({ state: "detached" })
    assert.deepEqual(await header.evaluate(bounds), fixed.header)
    assert.deepEqual(await compose.evaluate(bounds), fixed.compose)
    const title = row.getByText(subject, { exact: true })
    assert.ok(
      await title.evaluate((el: HTMLElement) => {
        const style = getComputedStyle(el)
        return el.scrollWidth > el.clientWidth && style.textOverflow === "ellipsis"
      }),
      "the long subject is truncated in the inbox"
    )
    const snippetContrast = await row.getByText(snippet).evaluate(contrast)
    assert.ok(snippetContrast >= 4.5, "inbox snippet contrast")
    const senderWeight = () =>
      row.getByText(sender).evaluate((el: Element) => Number(getComputedStyle(el).fontWeight))
    const unreadWeight = await senderWeight()
    const unreadBox = await row.evaluate(bounds)
    assert.ok(
      (await header.getByRole("combobox", { name: "选择邮箱" }).evaluate(contrast)) >= 4.5,
      "mailbox address contrast"
    )
    assert.ok(await main.evaluate(noHorizontalScroll))

    // Snapshot actual HTTP responses before opening mail. Vite may split or rename
    // shared assets; use its manifest to identify the two viewer entry chunks.
    const inboxFiles = new Set(files.keys())
    assert.ok(inboxFiles.has(sdk) && inboxFiles.has(mini))
    for (const file of reader)
      assert.ok(!inboxFiles.has(file), file + " loaded before opening mail")
    await row.click()
    const readHeading = page.getByRole("heading", { name: "邮件详情" })
    await readHeading.waitFor()
    await main.getByText("加载中…", { exact: true }).waitFor()
    detail.release()
    const article = main.getByRole("article")
    const readTitle = article.getByRole("heading", { name: subject })
    const star = article.getByRole("button", { name: "星标", pressed: true })
    const frame = article.locator('iframe[title="邮件正文"]')
    const frameBody = frame.contentFrame().locator("body")
    const agenda = frameBody.getByText("Agenda", { exact: true })
    await agenda.waitFor()
    const reply = article.getByRole("button", { name: "回复" })
    const titleBox = await readTitle.evaluate(bounds)
    const starBox = await star.evaluate(bounds)
    assert.ok(
      titleBox.height > 40 && titleBox.right < starBox.left,
      "reader subject wraps without covering the star"
    )
    assert.ok(starBox.width >= 24 && starBox.height >= 24)
    // ResizeObserver should expand the iframe even when a long token wraps to many lines.
    await page.waitForFunction(() => {
      const frame = document.querySelector("article iframe") as HTMLIFrameElement | null
      const doc = frame?.contentDocument
      return (
        doc?.body.textContent?.includes("ReviewNotes") &&
        doc.documentElement.scrollHeight <= frame!.clientHeight + 1
      )
    })
    const frameBox = await frame.evaluate(bounds)
    const replyBox = await reply.evaluate(bounds)
    assert.ok(
      replyBox.top > frameBox.bottom && replyBox.height >= 44,
      "reply clears the reader frame"
    )
    assert.ok((await agenda.evaluate(contrast)) >= 4.5, "message body contrast")
    assert.ok(await frameBody.evaluate(noHorizontalScroll))
    assert.ok(await main.evaluate(noHorizontalScroll))
    for (const file of reader) assert.ok(files.has(file), file + " missing after opening mail")
    const readerFiles = [...files.keys()].filter((file) => !inboxFiles.has(file))

    await page.getByRole("button", { name: "返回" }).click()
    await row.waitFor()
    assert.ok(unreadWeight > (await senderWeight()), "opening mail clears the unread emphasis")
    assert.deepEqual(await row.evaluate(bounds), unreadBox, "read styling preserves row geometry")
    await header.getByRole("button", { name: "已发送" }).click()
    const empty = main.getByText("已发送是空的", { exact: true })
    await empty.waitFor()
    const emptyBox = await empty.evaluate(bounds)
    assert.ok(Math.abs(emptyBox.left + emptyBox.right - 320) <= 1, "empty state is centered")
    assert.ok((await empty.evaluate(contrast)) >= 4.5, "empty state contrast")
    assert.deepEqual(await compose.evaluate(bounds), fixed.compose)
    assert.deepEqual(errors, [])

    async function gzipBytes(names: Iterable<string>) {
      let bytes = 0
      for (const name of names) bytes += gzipSync(await files.get(name)!(), { level: 9 }).length
      return bytes
    }
    assert.ok(
      [...inboxFiles].some((name) => name.endsWith(".css")),
      "inbox includes styles"
    )
    const inboxBytes = await gzipBytes(inboxFiles)
    const readerBytes = await gzipBytes(readerFiles)
    t.diagnostic(
      "Snippet contrast " +
        snippetContrast.toFixed(2) +
        ":1, compose height " +
        fixed.compose.height +
        " px"
    )
    t.diagnostic("Inbox " + inboxBytes + " gzip bytes in " + inboxFiles.size + " JS/CSS assets")
    t.diagnostic(
      "Reader adds " + readerBytes + " gzip bytes in " + readerFiles.length + " JS/CSS assets"
    )
    // Leave room for small UI changes while catching an eager viewer or editor dependency.
    assert.ok(inboxBytes <= 235_000, "Mini App inbox over gzip budget")
    assert.ok(readerBytes <= 32_000, "Mini App reader over gzip budget")
  }
)

test(
  "external folders and plain messages fit a 320px high-contrast WebView",
  { skip: !process.env.CHROMIUM_PATH },
  async (t) => {
    const { chromium } = createRequire(import.meta.url)("playwright-core")
    const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } })
    t.after(() => server.close())
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const page = await browser.newPage({
      viewport: { width: 320, height: 600 },
      isMobile: true,
      hasTouch: true,
      colorScheme: "dark",
    })
    page.setDefaultTimeout(6000)
    await page.addInitScript(() => {
      if (window !== window.top) return
      localStorage.setItem("blue-mail:theme", "dark")
      localStorage.setItem("blue-mail:appearance", "kon:soft:more")
    })
    const remote = {
      ...message,
      externalAccountId: "imap",
      bodyText: "مرحبا · 蓝色邮件 · " + "x".repeat(300),
    }
    const root = "/api/mail/external-accounts"
    const responses = new Map<string, unknown>([
      ["/api/public/settings", { externalImapEnabled: true }],
      [
        "/api/me",
        {
          user: {
            id: "user",
            role: "user",
            permissions: ["mail.access", "mail.messages.read", "mail.messages.send"],
          },
        },
      ],
      ["/api/mail/mailboxes", { items: [mailbox] }],
      ["/api/mail/messages", { items: [] }],
      [
        root,
        {
          items: [
            {
              id: "imap",
              name: "LongName".repeat(10),
              enabled: true,
              mailboxId: mailbox.id,
              storageMode: "remote",
            },
          ],
        },
      ],
      [root + "/imap/folders", { items: [{ name: "Team".repeat(20), role: "Inbox" }] }],
      [root + "/imap/messages", { items: [remote] }],
      [root + "/imap/messages/" + remote.id, remote],
    ])
    await page.route(
      "**/api/**",
      (route: {
        request(): { url(): string }
        fulfill(options: { json: unknown; status: number }): Promise<void>
      }) => {
        const path = new URL(route.request().url()).pathname
        return route.fulfill({
          json: responses.get(path) ?? {},
          status: responses.has(path) ? 200 : 404,
        })
      }
    )
    await page.goto(new URL("tg", server.resolvedUrls!.local[0]).href)
    await page.getByRole("combobox", { name: "选择邮箱" }).selectOption("external:imap")
    const fits = (element: Element) => element.scrollWidth <= element.clientWidth + 1
    await page.getByText(subject, { exact: true }).click()
    const frame = page.frameLocator('iframe[title="邮件正文"]')
    const plain = frame.locator("pre")
    await plain.waitFor()
    assert.ok(await frame.locator("body").evaluate(fits))
    assert.ok((await plain.evaluate(contrast)) >= 7)
    assert.doesNotMatch(
      await plain.evaluate((el: Element) => getComputedStyle(el).fontFamily),
      /MiSans/
    )
    assert.equal(await page.locator("html").getAttribute("data-contrast"), "more")
    const frameColors = () =>
      plain.evaluate((el: Element) => {
        const style = getComputedStyle(el)
        return ["--brand-strong", "--muted-foreground"].map((key) =>
          style.getPropertyValue(key).trim()
        )
      })
    const original = await frameColors()
    await page.evaluate(() => {
      document.documentElement.dataset.palette = "sakura"
    })
    assert.notEqual((await frameColors())[0], original[0])
    await page.evaluate(() => {
      delete document.documentElement.dataset.contrast
    })
    assert.notEqual((await frameColors())[1], original[1])
    assert.ok((await plain.evaluate(contrast)) >= 4.5)
    await page.getByRole("button", { name: "返回" }).click()
    await page.getByRole("combobox", { name: "外部文件夹" }).waitFor()
    assert.ok(await page.getByRole("banner").evaluate(fits))
    assert.ok(await page.getByRole("main").evaluate(fits))
    assert.ok(
      await page.evaluate(async () => {
        await document.fonts.ready
        return Array.from(document.fonts).some(
          (face) => face.family.includes("MiSans") && face.status === "loaded"
        )
      })
    )
    await page.route("**/fonts/misans/*.woff2", (route: { abort(): Promise<void> }) =>
      route.abort()
    )
    await page.reload()
    await page.getByRole("combobox", { name: "选择邮箱" }).waitFor()
    assert.ok(
      await page.evaluate(async () => {
        await document.fonts.ready
        return Array.from(document.fonts).some(
          (face) => face.family.includes("MiSans") && face.status === "error"
        )
      })
    )
    assert.ok(await page.getByRole("banner").evaluate(fits))
    assert.ok(await page.getByRole("button", { name: "写信" }).isVisible())
  }
)
