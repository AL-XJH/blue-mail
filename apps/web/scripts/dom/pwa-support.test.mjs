import assert from "node:assert/strict"
import { createHash } from "node:crypto"
import { readFileSync } from "node:fs"
import { runInNewContext } from "node:vm"
import { test } from "node:test"
import "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
const { PwaSupport } = await import("@/components/pwa-support")
const { createBrowserRouter } = await import("react-router-dom")
const createRouter = () => createBrowserRouter([{ path: "/tg" }, { path: "*" }], { window })

test("install metadata and worker registration respect the page environment and existing ownership", async (t) => {
  const root = createRoot(document.getElementById("root"))
  const manifest = () => document.head.querySelector('link[rel="manifest"]')
  const registered = []
  let current
  const workers = {
    getRegistration: async () => current,
    register: async (...args) => registered.push(args),
  }
  const secure = Object.getOwnPropertyDescriptor(window, "isSecureContext")
  const worker = Object.getOwnPropertyDescriptor(window.navigator, "serviceWorker")
  t.after(async () => {
    await act(() => root.unmount())
    window.history.replaceState({}, "", "/")
    delete window.navigator.serviceWorker
    delete window.isSecureContext
    if (secure) Object.defineProperty(window, "isSecureContext", secure)
    if (worker) Object.defineProperty(window.navigator, "serviceWorker", worker)
  })
  Object.defineProperty(window.navigator, "serviceWorker", { configurable: true, value: workers })
  const render = async (path, enabled = true) => {
    await act(() => root.render(null))
    Object.defineProperty(window, "isSecureContext", { configurable: true, value: enabled })
    window.history.replaceState({}, "", path)
    const router = createRouter()
    t.after(() => router.dispose())
    await act(() => root.render(h(PwaSupport, { router })))
  }
  await render("/login", false)
  assert.ok(!manifest())
  await render("/tg/")
  assert.ok(!manifest())
  current = { waiting: { scriptURL: "http://localhost/other.js" } }
  await render("/profile")
  assert.equal(new URL(manifest().href).pathname, "/manifest.webmanifest")
  assert.equal(registered.length, 0)
  current = undefined
  await render("/admin?section=users")
  assert.deepEqual(registered, [["http://localhost/service-worker.js", { scope: "/", updateViaCache: "none" }]])
  workers.getRegistration = async () => { throw new Error("blocked") }
  await render("/")
  assert.equal(registered.length, 1)
})

test("a route change withdraws install links and cancels a late worker lookup in the mini app", async (t) => {
  const router = createRouter()
  const root = createRoot(document.getElementById("root"))
  const lookup = Promise.withResolvers()
  let checks = 0
  let registrations = 0
  const workers = {
    getRegistration: () => { checks++; return lookup.promise },
    register: async () => { registrations++ },
  }
  Object.defineProperty(window.navigator, "serviceWorker", { configurable: true, value: workers })
  Object.defineProperty(window, "isSecureContext", { configurable: true, value: true })
  t.after(async () => {
    await act(async () => root.unmount())
    router.dispose()
    window.history.replaceState({}, "", "/")
    delete window.navigator.serviceWorker
    delete window.isSecureContext
  })
  const manifest = () => document.head.querySelector('link[rel="manifest"]')
  await act(async () => root.render(h(PwaSupport, { router })))
  assert.ok(manifest())
  assert.equal(checks, 1)
  await act(async () => router.navigate("/TG/"))
  assert.ok(!manifest())
  assert.equal(document.head.querySelector('link[rel="apple-touch-icon"]'), null)
  await act(async () => lookup.resolve(undefined))
  assert.equal(registrations, 0)
  await act(async () => router.navigate("/profile"))
  assert.ok(manifest())
  assert.equal(registrations, 1)
  await act(async () => router.navigate("/profile?section=overview"))
  assert.equal(checks, 2)
  await act(async () => router.navigate("/%74g"))
  assert.ok(!manifest())
})

test("the offline response authorizes only its fixed script and retries once on request", async () => {
  const source = readFileSync(new URL("../../public/service-worker.js", import.meta.url), "utf8")
  const location = { origin: "https://example.test", reload: () => reloads++ }
  let reloads = 0
  let fetchPage
  const self = { location, addEventListener(type, fn) { if (type === "fetch") fetchPage = fn } }
  runInNewContext(source, { self, URL, Response, fetch: async () => { throw new TypeError("offline") } })
  const response = await new Promise((respondWith) => fetchPage({
    request: { url: location.origin + "/login", method: "GET", mode: "navigate", destination: "document" },
    respondWith,
  }))
  const page = new window.DOMParser().parseFromString(await response.text(), "text/html")
  const script = page.scripts[0].textContent
  const hash = createHash("sha256").update(script).digest("base64")
  const policy = response.headers.get("Content-Security-Policy").split(";").map((part) => part.trim())
  assert.ok(policy.includes("script-src 'sha256-" + hash + "'"))
  const network = new EventTarget()
  const navigator = { onLine: true }
  runInNewContext(script, { document: page, navigator, window: network, location })
  const label = page.querySelector("label")
  const status = page.querySelector('[role="status"]')
  const retry = page.querySelector("input")
  assert.equal(label.hidden, true)
  assert.equal(reloads, 0)
  navigator.onLine = false
  network.dispatchEvent(new Event("offline"))
  assert.equal(label.hidden, false)
  assert.match(status.textContent, /离线/)
  retry.click()
  retry.click()
  navigator.onLine = true
  network.dispatchEvent(new Event("online"))
  assert.equal(reloads, 0)
  assert.equal(label.hidden, true)
  assert.match(status.textContent, /已联网/)
  navigator.onLine = false
  network.dispatchEvent(new Event("offline"))
  retry.click()
  navigator.onLine = true
  network.dispatchEvent(new Event("pageshow"))
  network.dispatchEvent(new Event("online"))
  assert.equal(reloads, 1)
  assert.equal(retry.checked, false)
  const click = new Event("click", { cancelable: true })
  page.querySelector("a").dispatchEvent(click)
  assert.equal(click.defaultPrevented, true)
  assert.equal(reloads, 2)
})
