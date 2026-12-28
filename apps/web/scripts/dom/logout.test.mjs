import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter, Routes, Route } from "react-router-dom"

const { AuthGuard } = await import("@/components/auth-guard")
const { useLogout } = await import("@/hooks/use-logout")
const { useToasts } = await import("@/hooks/use-toast")
const { clearAccountCache, startAuthSession, setUnauthorizedHandler } =
  await import("@/lib/auth-session")
after(() => window.close())
const identity = { user: { id: "current", role: "user", permissions: [] } }
function Logout() {
  return h("button", { onClick: useLogout() }, "Logout")
}
function Notices() {
  return h("output", null, useToasts()[0]?.title)
}
async function waitFor(predicate) {
  for (let i = 0; i < 60 && !predicate(); i++) await act(async () => delay(10))
  assert.ok(predicate())
}
async function setup(t, handler) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity, staleTime: 60000 } },
  })
  startAuthSession(client)
  setUnauthorizedHandler(() => clearAccountCache(client, "registration"))
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    setUnauthorizedHandler(null)
    client.clear()
  })
  const calls = []
  t.mock.method(globalThis, "fetch", async (path, init) => {
    calls.push(path)
    if (calls.length === 1) return Response.json(identity)
    return handler(path, init)
  })
  await act(async () =>
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(
          MemoryRouter,
          null,
          h(
            Routes,
            null,
            h(Route, { path: "/", element: h(AuthGuard, null, h(Logout)) }),
            h(Route, { path: "/login", element: h("span", null, "Login") })
          ),
          h(Notices)
        )
      )
    )
  )
  await waitFor(() => button("Logout"))
  client.setQueryData(["mailboxes"], { items: [{ id: "private" }] })
  return { client, calls }
}
const me = "/api/me"
const logout = "/api/auth/logout"

test("logout revocation failure with an expired cookie removes private data and reports uncertainty", async (t) => {
  const { client, calls } = await setup(
    t,
    (path) => new Response(null, { status: path === logout ? 500 : 401 })
  )
  await click(button("Logout"))
  await waitFor(() => document.body.textContent.includes("Login"))
  assert.ok(document.body.textContent.includes("未能确认服务器已撤销会话"))
  assert.equal(client.getQueryData(["mailboxes"]), undefined)
  assert.deepEqual(calls, [me, logout, me])
})

test("a lost receipt with a valid cookie preserves the account and does not replay logout", async (t) => {
  const recheck = Promise.withResolvers()
  const { client, calls } = await setup(t, (path) =>
    path === logout ? new Response(null, { status: 204 }) : recheck.promise
  )
  await click(button("Logout"))
  await click(button("Logout"))
  await act(async () => recheck.resolve(Response.json(identity)))
  await waitFor(() => document.body.textContent.includes("退出失败"))
  assert.ok(button("Logout"))
  assert.ok(client.getQueryData(["mailboxes"]))
  assert.deepEqual(calls, [me, logout, me])
})

test("logout rechecks supersede identity responses started before logout", async (t) => {
  const prior = Promise.withResolvers()
  let reads = 0
  const { client, calls } = await setup(t, (path) => {
    if (path === logout) throw new TypeError("offline")
    if (++reads === 1) return prior.promise
    return new Response(null, { status: 401 })
  })
  await act(async () => {
    void client.refetchQueries({ queryKey: ["me"] })
  })
  await click(button("Logout"))
  await act(async () => prior.resolve(Response.json(identity)))
  await waitFor(() => document.body.textContent.includes("Login"))
  assert.equal(client.getQueryData(["me"]), undefined)
  assert.deepEqual(calls, [me, me, logout, me])
})

test("a recheck completed after login cannot clear or notify the new account", async (t) => {
  const recheck = Promise.withResolvers()
  const next = { user: { ...identity.user, id: "next" } }
  let old = true
  const { client, calls } = await setup(t, (path) => {
    if (path === logout) return new Response(null, { status: 500 })
    return old ? recheck.promise : Response.json(next)
  })
  await click(button("Logout"))
  await waitFor(() => calls.length === 3)
  await act(async () => {
    old = false
    startAuthSession(client)
  })
  await waitFor(() => client.getQueryData(["me"])?.user.id === "next")
  await act(async () => {
    client.setQueryData(["mailboxes"], { items: [{ id: "new" }] })
    recheck.resolve(new Response(null, { status: 401 }))
    await delay(10)
  })
  assert.equal(client.getQueryData(["mailboxes"])?.items[0].id, "new")
  assert.equal(document.querySelector("output").textContent, "")
})

test("a confirmed logout clears the account immediately without a second identity read", async (t) => {
  const { client, calls } = await setup(t, () => Response.json({ ok: true }))
  await click(button("Logout"))
  await waitFor(() => document.body.textContent.includes("Login"))
  assert.equal(client.getQueryData(["mailboxes"]), undefined)
  assert.deepEqual(calls, [me, logout])
})
