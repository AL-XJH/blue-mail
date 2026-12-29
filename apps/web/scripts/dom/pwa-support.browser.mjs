// Run after the production build with playwright-core on NODE_PATH and CHROMIUM_PATH set.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"

const { chromium } = createRequire(import.meta.url)("playwright-core")

async function checkToolbar(page) {
  const [toolbar, surface] = await page.evaluate(async () => {
    await Promise.all(document.body.getAnimations().map((animation) => animation.finished))
    const active = Array.from(document.head.querySelectorAll('meta[name="theme-color"]'))
      .filter((meta) => matchMedia(meta.media).matches)
    if (active.length !== 1) throw new Error("expected a single toolbar color")
    const probe = document.createElement("span")
    probe.style.backgroundColor = active[0].content
    document.body.append(probe)
    const color = getComputedStyle(probe).backgroundColor
    probe.remove()
    return [color, getComputedStyle(document.body).backgroundColor]
  })
  assert.equal(toolbar, surface)
  return toolbar
}

test(
  "the production app exposes install icons, recovers the same offline route and stores no pages",
  { timeout: 45000 },
  async (t) => {
    const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } })
    t.after(() => server.close())
    const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
    t.after(() => browser.close())
    const context = await browser.newContext({ viewport: { width: 320, height: 568 } })
    context.setDefaultTimeout(12000)
    const page = await context.newPage()
    const url = new URL("/%4Cogin//?next=/profile#return", server.resolvedUrls.local[0]).href
    await context.route("**/api/**", (route) => route.fulfill({ json: {} }))
    await page.goto(url)
    const manifest = page.locator('head link[rel="manifest"]')
    await manifest.waitFor({ state: "attached" })
    await page.locator('head meta[name="theme-color"]').waitFor({ state: "attached" })
    const initial = await checkToolbar(page)
    await page.evaluate(() => { document.documentElement.dataset.palette = "rose" })
    const rose = await checkToolbar(page)
    assert.notEqual(rose, initial)
    await page.evaluate(() => { document.documentElement.classList.add("dark") })
    assert.notEqual(await checkToolbar(page), rose)
    const result = await page.evaluate(async () => {
      const link = document.querySelector('link[rel="manifest"]')
      const config = await (await fetch(link.href)).json()
      const icons = [
        ...config.icons,
        { src: document.querySelector('link[rel="apple-touch-icon"]').href },
      ]
      const sizes = await Promise.all(
        icons.map(async ({ src }) => {
          const image = new Image()
          image.src = src
          await image.decode()
          return [image.naturalWidth, image.naturalHeight].join("x")
        })
      )
      return { config, sizes }
    })
    assert.equal(result.config.start_url, "/")
    assert.equal(result.config.scope, "/")
    assert.equal(result.config.display, "standalone")
    assert.deepEqual(result.sizes, ["192x192", "512x512", "512x512", "180x180"])
    await page.waitForFunction(
      async () => (await navigator.serviceWorker.getRegistration())?.active?.state === "activated"
    )
    await context.setOffline(true)
    const offline = await page.reload()
    assert.equal(offline.status(), 503)
    assert.equal(offline.fromServiceWorker(), true)
    await page.getByRole("heading", { name: "暂时无法连接邮箱" }).waitFor()
    assert.equal(await page.evaluate(() => document.body.textContent.includes("/profile")), false)
    const reload = page.getByRole("link", { name: "重新加载" })
    const retry = page.getByRole("checkbox", { name: "联网后自动重试一次" })
    const surfaces = new Set()
    for (const colorScheme of ["light", "dark"]) {
      await page.emulateMedia({ colorScheme })
      await checkToolbar(page)
      surfaces.add(
        await page.locator("main").evaluate((el) => getComputedStyle(el).backgroundColor)
      )
      assert.equal(
        await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
        true
      )
      const option = page.locator("label")
      const readOption = () => option.evaluate(async (node) => {
        await Promise.all(node.getAnimations().map((animation) => animation.finished))
        return getComputedStyle(node).borderTopColor
      })
      const initial = await readOption()
      await retry.check()
      assert.notEqual(await readOption(), initial)
      await retry.uncheck()
      assert.equal(await readOption(), initial)
      for (const control of [reload, option]) {
        const { x, y, width, height } = await control.boundingBox()
        assert.ok(height >= 44 && x >= 0 && x + width <= 320 && y >= 0 && y + height <= 568)
      }
    }
    assert.equal(surfaces.size, 2)
    for (const control of [reload, retry]) {
      await page.keyboard.press(control === reload ? "Shift+Tab" : "Tab")
      assert.ok(
        await control.evaluate(
          (el) => el.matches(":focus-visible") && parseFloat(getComputedStyle(el).outlineWidth) >= 2
        )
      )
    }
    await retry.check()
    await retry.uncheck()
    await retry.focus()
    await context.setOffline(false)
    await page.getByRole("status").filter({ hasText: "设备已联网" }).waitFor()
    assert.ok(await reload.evaluate((el) => el === document.activeElement))
    await reload.click()
    await manifest.waitFor({ state: "attached" })
    assert.equal(page.url(), url)
    await context.setOffline(true)
    await page.reload()
    await retry.check()
    await context.setOffline(false)
    await manifest.waitFor({ state: "attached" })
    assert.equal(page.url(), url)
    assert.deepEqual(await page.evaluate(() => caches.keys()), [])
  }
)

test("a failed lazy route reloads its deep link once only after explicit offline consent", { timeout: 45000 }, async (t) => {
  const server = await preview({ configFile: false, preview: { host: "127.0.0.1", port: 0 } })
  t.after(() => server.close())
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(() => browser.close())
  const context = await browser.newContext({ serviceWorkers: "block", viewport: { width: 320, height: 568 } })
  context.setDefaultTimeout(8000)
  const page = await context.newPage()
  const url = new URL("/login?next=/profile#return", server.resolvedUrls.local[0]).href
  await context.route("**/api/**", (route) => route.fulfill({ json: {} }))
  let attempts = 0
  const pending = Promise.withResolvers()
  await context.route("**/assets/login-*.js", async (route) => {
    if (++attempts > 1) return route.continue()
    await pending.promise
    await route.abort("internetdisconnected")
  })
  await page.goto(url, { waitUntil: "domcontentloaded" })
  const loading = page.getByRole("status").filter({ hasText: "加载中" })
  const track = loading.locator(".route-loading-track")
  const animation = () => track.evaluate((el) => getComputedStyle(el, "::before").animationName)
  assert.equal(await animation(), "route-loading")
  await page.emulateMedia({ reducedMotion: "reduce" })
  assert.equal(await animation(), "none")
  await page.emulateMedia({ reducedMotion: "no-preference", forcedColors: "active" })
  assert.equal(await animation(), "none")
  assert.equal(await track.evaluate((el) => getComputedStyle(el).borderTopStyle), "dotted")
  await page.emulateMedia({ forcedColors: "none" })
  await page.locator("html").evaluate((el) => { el.dataset.motion = "reduce" })
  assert.equal(await animation(), "none")
  pending.resolve()
  const manual = page.getByRole("heading", { name: "页面资源加载失败，请重新加载" })
  await manual.waitFor()
  const retry = page.getByRole("checkbox", { name: "联网后自动重试一次" })
  await context.setOffline(true)
  const label = page.locator("label")
  await retry.hover()
  const bounds = await label.boundingBox()
  const fill = () => label.evaluate((node) => getComputedStyle(node).backgroundColor)
  const idle = await fill()
  await retry.check()
  assert.notEqual(await fill(), idle)
  assert.deepEqual(await label.boundingBox(), bounds)
  await retry.uncheck()
  await retry.focus()
  await context.setOffline(false)
  await manual.waitFor()
  assert.ok(await page.getByRole("button", { name: "重新加载" }).evaluate((el) => el === document.activeElement))
  assert.equal(attempts, 1)
  await context.setOffline(true)
  await retry.waitFor()
  assert.equal(await retry.isChecked(), false)
  await retry.focus()
  await page.keyboard.press("Space")
  assert.equal(await retry.isChecked(), true)
  await context.setOffline(false)
  await page.locator('input[autocomplete="current-password"]').waitFor()
  assert.equal(page.url(), url)
  assert.equal(attempts, 2)
  assert.equal(await page.evaluate(() => performance.getEntriesByType("navigation")[0].type), "reload")
})
