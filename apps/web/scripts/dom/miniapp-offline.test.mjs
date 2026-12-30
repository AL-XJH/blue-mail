import { test } from "node:test"
import assert from "node:assert/strict"
import { registerHooks } from "node:module"
import { click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

test("the inbox skips the discard dialog and an unavailable chunk never discards a draft", async (t) => {
  let requests = 0
  const hook = registerHooks({
    resolve(specifier, context, next) {
      if (specifier === "@/components/confirm-dialog") {
        requests++
        throw new Error("offline")
      }
      return next(specifier, context)
    },
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    hook.deregister()
    await act(async () => root.unmount())
    client.clear()
    window.close()
  })
  const { MiniAppPage } = await import("@/pages/miniapp")
  const { api } = await import("@/lib/api")
  const { authApi } = await import("@/lib/auth-api")
  t.mock.method(authApi, "publicSettings", async () => ({}))
  t.mock.method(api, "myMailboxes", async () => ({
    items: [{ id: "box", address: "me@example.org" }],
  }))
  t.mock.method(api, "messages", async () => ({ items: [] }))
  const button = (text) =>
    [...document.querySelectorAll("button")].find((el) => el.textContent.trim() === text)
  const back = () => click(document.querySelector('[aria-label="返回"]'))
  await act(async () => root.render(h(QueryClientProvider, { client }, h(MiniAppPage))))
  assert.equal(requests, 0)
  await click(button("写信"))
  await input(document.querySelector("input[inputmode=email]"), "draft@example.org")
  await back()
  assert.equal(requests, 1)
  assert.ok(button("发送").disabled)
  await click(button("继续编辑"))
  assert.equal(document.querySelector("input[inputmode=email]").value, "draft@example.org")
  assert.ok(!button("发送").disabled)
  await back()
  await click(button("放弃编辑"))
  assert.ok(button("写信"))
})
