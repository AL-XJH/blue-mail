// Run with playwright-core on NODE_PATH and CHROMIUM_PATH set.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { createServer } from "vite"

const { chromium } = createRequire(import.meta.url)("playwright-core")

const fixture = `<!doctype html><meta charset="utf-8"><div id="badge-fixture"></div>
<script type="module">
  import { createElement as h } from "react"
  import { createRoot } from "react-dom/client"
  import { StatusBadge } from "/src/components/status-badge.tsx"
  import "/src/index.css"
  createRoot(document.getElementById("badge-fixture")).render(h(StatusBadge, { tone: "success", tabIndex: 0 }, "Ready"))
</script>`

function contrast(a, b) {
  const luminance = (color) => color.match(/\d+/g).slice(0, 3).reduce((sum, channel, index) => {
    const value = Number(channel) / 255
    const linear = value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
    return sum + linear * [0.2126, 0.7152, 0.0722][index]
  }, 0)
  const [x, y] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (x + 0.05) / (y + 0.05)
}

test("status indicators and keyboard focus remain visible in both forced-color schemes", async (t) => {
  const server = await createServer({
    server: { host: "127.0.0.1", port: 0 },
    plugins: [{
      name: "status-badge-fixture",
      configureServer({ middlewares, transformIndexHtml }) {
        middlewares.use("/__status-badge", async (_request, response, next) => {
          try {
            response.setHeader("Content-Type", "text/html; charset=utf-8")
            response.end(await transformIndexHtml("/__status-badge/index.html", fixture))
          } catch (error) {
            next(error)
          }
        })
      },
    }],
  })
  t.after(() => server.close())
  await server.listen()
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(() => browser.close())
  for (const colorScheme of ["light", "dark"]) {
    const page = await browser.newPage({ reducedMotion: "reduce", colorScheme, forcedColors: "active" })
    page.setDefaultTimeout(8000)
    await page.goto(new URL("/__status-badge", server.resolvedUrls.local[0]).href)
    const badge = page.getByText("Ready", { exact: true })
    await badge.waitFor()
    assert.ok(await page.evaluate((scheme) => (
      matchMedia("(forced-colors: active)").matches && matchMedia(`(prefers-color-scheme: ${scheme})`).matches
    ), colorScheme))
    await page.keyboard.press("Tab")
    const current = await badge.evaluate((el) => {
      const { backgroundColor, borderRadius, outlineColor, outlineWidth, outlineStyle } = getComputedStyle(el)
      const marker = getComputedStyle(el.firstElementChild)
      return { backgroundColor, borderRadius, outlineColor, outlineWidth, outlineStyle,
        focused: el.matches(":focus-visible"), markerColor: marker.borderTopColor, markerWidth: marker.borderTopWidth }
    })
    assert.ok(current.focused, colorScheme)
    assert.equal(current.borderRadius, "4px", colorScheme)
    assert.equal(current.markerWidth, "3px", colorScheme)
    assert.ok(contrast(current.markerColor, current.backgroundColor) >= 3, colorScheme)
    assert.equal(current.outlineWidth, "2px", colorScheme)
    assert.equal(current.outlineStyle, "solid", colorScheme)
    assert.ok(contrast(current.outlineColor, current.backgroundColor) >= 3, colorScheme)
  }
})
