// From apps/web with jsdom available on NODE_PATH:
// node --import ./scripts/dom/setup.mjs --test src/lib/miniapp-draft-discard.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import { MiniAppPage } from "../pages/miniapp"

after(() => window.close())

function button(label: string) {
  const found = [...document.querySelectorAll("button")].find(
    (node) => node.getAttribute("aria-label") === label || node.textContent.trim() === label
  )
  assert.ok(found && !found.disabled, "missing enabled button " + label)
  return found
}

async function click(label: string) {
  await act(async () => button(label).click())
}

const dialog = () => document.querySelector('[role="dialog"]')

test("Mini App native Back and page Back keep edits until discard is confirmed", async (t) => {
  window.localStorage.clear()
  const handlers = new Set<() => void>()
  const calls: string[] = []
  const bridge = {
    initData: "",
    ready() {},
    expand() {},
    isVersionAtLeast: () => true,
    isClosingConfirmationEnabled: false,
    enableClosingConfirmation() {
      calls.push("protect")
      bridge.isClosingConfirmationEnabled = true
    },
    disableClosingConfirmation() {
      calls.push("unprotect")
      bridge.isClosingConfirmationEnabled = false
    },
    BackButton: {
      show: () => calls.push("show"),
      hide: () => calls.push("hide"),
      onClick: (handler: () => void) => handlers.add(handler),
      offClick: (handler: () => void) => handlers.delete(handler),
    },
  }
  window.Telegram = { WebApp: bridge }
  const requests: string[] = []
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    const url = new URL(path, window.location.href)
    requests.push((init.method ?? "GET") + " " + url.pathname)
    switch (url.pathname) {
      case "/api/public/settings":
        return Response.json({})
      case "/api/mail/mailboxes":
        return Response.json({
          items: [{ id: "owner", address: "writer@example.test", access: "owner" }],
        })
      case "/api/mail/messages":
        return Response.json({ items: [] })
      default:
        return new Response(null, { status: 404 })
    }
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root")!)
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    delete window.Telegram
  })
  await act(async () =>
    root.render(
      <QueryClientProvider client={client}>
        <MiniAppPage />
      </QueryClientProvider>
    )
  )
  async function pressNativeBack() {
    const [handler] = handlers
    assert.equal(handlers.size, 1)
    await act(async () => handler())
  }

  await click("写信")
  assert.deepEqual(calls, ["show"])
  const body = document.querySelector("textarea")!
  const text = "Keep this draft until I confirm."
  await act(async () => {
    const setValue = Object.getOwnPropertyDescriptor(
      window.HTMLTextAreaElement.prototype,
      "value"
    )!.set!
    setValue.call(body, text)
    body.dispatchEvent(new Event("input", { bubbles: true }))
  })
  assert.deepEqual(calls, ["show", "protect"])
  await pressNativeBack()
  assert.match(dialog()?.textContent ?? "", /放弃这封邮件/)
  await pressNativeBack()
  assert.equal(dialog(), null)
  assert.ok(body.isConnected)
  assert.equal(body.value, text)

  await click("返回")
  assert.ok(dialog())
  await click("继续编辑")
  assert.equal(dialog(), null)
  assert.equal(body.value, text)
  assert.deepEqual(calls, ["show", "protect"])

  await pressNativeBack()
  await click("放弃编辑")
  assert.equal(dialog(), null)
  assert.equal(document.querySelector("textarea"), null)
  assert.equal(handlers.size, 0)
  assert.equal(bridge.isClosingConfirmationEnabled, false)
  assert.deepEqual(calls, ["show", "protect", "hide", "unprotect"])

  await click("写信")
  assert.equal(document.querySelector("textarea")?.value, "")
  await pressNativeBack()
  assert.equal(dialog(), null, "untouched draft needs no confirmation")
  assert.equal(handlers.size, 0)
  assert.deepEqual(calls, ["show", "protect", "hide", "unprotect", "show", "hide"])
  assert.deepEqual(requests, [
    "GET /api/public/settings",
    "GET /api/mail/mailboxes",
    "GET /api/mail/messages",
  ])
})
