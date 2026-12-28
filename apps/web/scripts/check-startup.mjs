import assert from "node:assert/strict"
import { createHash } from "node:crypto"
import { readFileSync } from "node:fs"
import { resolve } from "node:path"
import { runInNewContext } from "node:vm"
import { gzipSync } from "node:zlib"

// These are classic scripts, outside the ES module graph. Verify the bytes Vite
// actually wrote, including the cache keys referenced by the production clients.
function script(name, client) {
  const source = readFileSync(resolve(import.meta.dirname, "../dist", name))
  const hash = createHash("sha256").update(source).digest("hex").slice(0, 16)
  assert.ok(client.includes("/" + name + "?v=" + hash), "Stale URL for " + name)
  return source
}

function checkTheme(html) {
  const theme = script("theme-boot.js", html)
  assert.ok(theme.length <= 512, "Theme boot exceeds its blocking script budget")
  for (const value of ["dark", "light", null]) {
    const root = { classList: new Set(), style: {} }
    const localStorage = {
      getItem(key) {
        if (value === null) throw new Error("Storage disabled")
        return key === "blue-mail:theme" ? value : null
      },
    }
    runInNewContext(theme.toString(), { document: { documentElement: root }, localStorage })
    assert.equal(root.classList.has("dark"), value === "dark")
    assert.equal(root.style.colorScheme, value === "dark" ? "dark" : undefined)
  }
}

export function checkStartupScripts(entryPath) {
  const html = readFileSync(resolve(import.meta.dirname, "../dist/index.html"))
  checkTheme(html)
  assert.ok(!html.includes("telegram-web-app.js"), "The SDK must stay off the common entry page")
  const sdk = script("telegram-web-app.js", readFileSync(entryPath))
  assert.ok(sdk.length < 70000 && gzipSync(sdk, { level: 9 }).length < 17000, "SDK exceeds budget")

  // Exercise the emitted SDK's public bridge in a simulated top-level webview.
  const events = []
  const context = {
    location: { hash: "#tgWebAppVersion=8.0&tgWebAppPlatform=web&tgWebAppData=demo" },
    navigator: {},
    addEventListener() {},
    document: { documentElement: { style: { setProperty() {} } } },
    TelegramWebviewProxy: { postEvent: (name) => events.push(name) },
  }
  context.window = context.parent = context
  runInNewContext(sdk.toString(), context, { timeout: 3000 })
  const { WebApp, WebView } = context.Telegram
  assert.equal(WebApp.initData, "demo")
  WebApp.ready()
  assert.ok(events.includes("web_app_ready"))
  let changes = 0
  WebApp.onEvent("themeChanged", () => changes++)
  WebView.receiveEvent("theme_changed", { theme_params: { bg_color: "#000000" } })
  assert.equal(changes, 1)
  assert.equal(WebApp.colorScheme, "dark")
}
