// Run after the production build with playwright-core on NODE_PATH and CHROMIUM_PATH set.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { preview } from "vite"

const { chromium } = createRequire(import.meta.url)("playwright-core")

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
    assert.equal(result.config.name, "LapisMail")
    assert.equal(result.config.short_name, "LapisMail")
    assert.equal(result.config.start_url, "/")
    assert.equal(result.config.scope, "/")
    assert.equal(result.config.display, "standalone")
    assert.deepEqual(result.sizes, ["192x192", "512x512", "512x512", "180x180"])
    await page.waitForFunction(
      () => navigator.serviceWorker.controller?.state === "activated"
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
      surfaces.add(
        await page.locator("main").evaluate((el) => getComputedStyle(el).backgroundColor)
      )
      assert.equal(
        await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
        true
      )
      for (const control of [reload, page.locator("label")]) {
        const { x, y, width, height } = await control.boundingBox()
        assert.ok(height >= 44 && x >= 0 && x + width <= 320 && y >= 0 && y + height <= 568)
      }
    }
    assert.equal(surfaces.size, 2)
    for (const control of [reload, retry]) {
      await page.keyboard.press("Tab")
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
    assert.equal(await reload.evaluate((el) => el === document.activeElement), true)
    await reload.click()
    await manifest.waitFor({ state: "attached" })
    assert.equal(page.url(), url)
    await context.setOffline(true)
    await page.reload()
    await retry.check()
    await Promise.all([page.waitForEvent("load"), context.setOffline(false)])
    await manifest.waitFor({ state: "attached" })
    assert.equal(page.url(), url)
    const cached = await page.evaluate(async () => {
      const names = await caches.keys()
      const requests = await (await caches.open(names[0])).keys()
      return requests.map(({ url }) => url).sort()
    })
    assert.deepEqual(cached, ["apple-touch-icon.png", "icon-192.png", "icon-512.png", "manifest.webmanifest", "maskable-512.png", "offline.html", "offline.js", "pwa-192.png", "pwa-512.png"].map(name => new URL("/" + name, url).href))
    await page.evaluate(async () => {
      for (const key of await caches.keys()) await caches.delete(key)
    })
    await context.setOffline(true)
    await page.reload()
    await retry.focus()
    await context.setOffline(false)
    await page.getByRole("status").filter({ hasText: "设备已联网" }).waitFor()
    assert.equal(await reload.evaluate((el) => el === document.activeElement), true)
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
  await context.route("**/assets/login-*.js", (route) => {
    attempts++
    return attempts === 1 ? route.abort("internetdisconnected") : route.continue()
  })
  await page.goto(url)
  const manual = page.getByRole("heading", { name: "页面资源加载失败，请重新加载" })
  await manual.waitFor()
  const retry = page.getByRole("checkbox", { name: "联网后自动重试一次" })
  await context.setOffline(true)
  await retry.check()
  await retry.uncheck()
  await retry.focus()
  await context.setOffline(false)
  await manual.waitFor()
  const reload = page.getByRole("button", { name: "重新加载" })
  assert.equal(await reload.evaluate((el) => el === document.activeElement), true)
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
