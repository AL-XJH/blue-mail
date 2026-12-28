// Run with playwright-core on NODE_PATH and CHROMIUM_PATH set to Chromium.
import assert from "node:assert/strict"
import { createRequire } from "node:module"
import { test } from "node:test"
import { createServer } from "vite"
const { chromium } = createRequire(import.meta.url)("playwright-core")

test("sandbox preserves newsletter geometry, RTL quotes and small signatures at reader widths", async (t) => {
  const server = await createServer({ server: { hmr: false, host: "127.0.0.1", port: 0 } })
  await server.listen()
  t.after(() => server.close())
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH })
  t.after(() => browser.close())
  const page = await browser.newPage()
  await page.route("**/frame-test", (route) =>
    route.fulfill({ contentType: "text/html", body: "<!doctype html><body></body>" })
  )
  await page.goto(new URL("/frame-test", server.resolvedUrls.local[0]).href)
  const result = await page.evaluate(async () => {
    const { buildMailFrameSrcDoc } = await import("/src/components/mail-content.ts")
    const image =
      "data:image/svg+xml," +
      encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="680" height="170"></svg>')
    const html =
      '<style>.head{font-size:18px}</style><div style="width:680px;min-width:680px"><table bgcolor="#ffeedd" style="width:680px" cellspacing="0"><tr><td style="padding:8px"><table width="660"><tr><td><img width="680" height="170" style="width:680px;height:170px" src="' +
      image +
      '"><p class="head">日本語 · 简体 · café</p><a href="https://example.test/">https://example.test/' +
      "x".repeat(240) +
      '</a></td></tr></table></td></tr></table></div><blockquote dir="rtl">مرحبا بالعالم</blockquote><table width="136"><tr><td style="white-space:nowrap">Team Blue</td></tr></table>'
    const frame = document.createElement("iframe")
    frame.sandbox = "allow-same-origin"
    frame.srcdoc = buildMailFrameSrcDoc(html, "")
    await new Promise((resolve) => {
      frame.onload = resolve
      document.body.append(frame)
    })
    const doc = frame.contentDocument
    const style = (selector) => frame.contentWindow.getComputedStyle(doc.querySelector(selector))
    return [320, 480, 900].map((width) => {
      frame.width = String(width)
      const { width: w, height: h } = doc.querySelector("img").getBoundingClientRect()
      return {
        width,
        scrollWidth: doc.documentElement.scrollWidth,
        ratio: w / h,
        signature: doc.querySelector("body>table").offsetWidth,
        nowrap: style("body>table td").whiteSpace,
        header: style(".head").fontSize,
        background: style("table").backgroundColor,
        border: style("blockquote").borderRightWidth,
        outer: doc.querySelector("table").offsetWidth,
      }
    })
  })
  for (const item of result) {
    assert.equal(item.scrollWidth, item.width, JSON.stringify(result))
    assert.ok(Math.abs(item.ratio - 4) < 0.02, JSON.stringify(item))
    assert.equal(item.signature, 136)
    assert.equal(item.nowrap, "nowrap")
    assert.equal(item.header, "18px")
    assert.equal(item.background, "rgb(255, 238, 221)")
    assert.equal(item.border, "3px")
    assert.equal(item.outer, Math.min(680, item.width))
  }
})
