import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, button, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter, Routes, Route, useLocation } from "react-router-dom"

const { authApi } = await import("@/lib/auth-api")
const { LoginPage } = await import("@/pages/login")
const { RegisterPage } = await import("@/pages/register")
const { authSessionGeneration, expireAuthSession, clearAccountCache } =
  await import("@/lib/auth-session")
globalThis.FormData = window.FormData
after(() => window.close())

function Destination() {
  const { pathname, search, hash } = useLocation()
  return h("output", null, pathname + search + hash)
}
async function setup(
  t,
  path = "/login",
  from = "/profile?tab=rules#section",
  settings = async () => ({ openRegistration: true })
) {
  const { pathname, search } = new URL(path, window.location.href)
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(authApi, "me", () => new Promise(() => {}))
  t.mock.method(authApi, "publicSettings", settings)
  await act(async () =>
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(
          MemoryRouter,
          { initialEntries: [{ pathname, search, state: { from } }] },
          h(
            Routes,
            null,
            h(Route, { path: "/login", element: h(LoginPage) }),
            h(Route, { path: "/register", element: h(RegisterPage) }),
            h(Route, { path: "*", element: h(Destination) })
          )
        )
      )
    )
  )
  await settle()
  return client
}
async function settle() {
  await act(async () => delay(20))
}
async function login() {
  await input(document.getElementById("email"), "test@example.org")
  await input(document.getElementById("password"), "example")
  await click(button("登录"))
}

for (const [path, siteTitle, expected] of [
  ["/login", " Email ", "LapisMail"],
  ["/register", "EMAIL", "LapisMail"],
  ["/login", "Blue-MAIL", "LapisMail"],
  ["/login", "Team Email", "Team Email"],
]) {
  test(path + " displays the product title for " + siteTitle, async (t) => {
    await setup(t, path, undefined, async () => ({ openRegistration: true, siteTitle }))
    assert.equal(document.querySelector(".auth-card").previousElementSibling.textContent, expected)
  })
}

test("an in-flight login still blocks registration after an anonymous check and navigation", async (t) => {
  const client = await setup(t)
  const pending = Promise.withResolvers()
  t.mock.method(authApi, "login", () => pending.promise)
  await login()
  await act(async () =>
    expireAuthSession(authSessionGeneration(), () => clearAccountCache(client, "registration"))
  )
  await click(document.querySelector('a[href="/register"]'))
  await settle()
  assert.ok(document.querySelector("form button:not([type=button])").disabled)
  await act(async () => pending.reject(new Error("offline")))
  await settle()
  assert.equal(button("注册").disabled, false)
})

test("registration blocks login until the original request settles, even after leaving", async (t) => {
  await setup(t, "/register")
  const pending = Promise.withResolvers()
  const registration = t.mock.method(authApi, "register", () => pending.promise)
  await input(document.getElementById("email"), "test@example.org")
  for (const name of ["password", "confirmPassword"])
    await input(document.getElementById(name), "Example01234")
  await click(button("注册"))
  assert.equal(registration.mock.callCount(), 1)
  await click(document.querySelector('a[href="/login"]'))
  await settle()
  assert.ok(document.querySelector("form button:not([type=button])").disabled)
  await act(async () => pending.reject(new Error("offline")))
  await settle()
  assert.equal(button("登录").disabled, false)
})
test("a detour through registration retains the safe post-login destination through 2FA", async (t) => {
  await setup(t)
  await click(document.querySelector('a[href="/register"]'))
  await settle()
  await click(document.querySelector('a[href="/login"]'))
  t.mock.method(authApi, "login", async (payload) =>
    payload.challengeToken
      ? { user: { id: "user" } }
      : { twoFactorRequired: true, challengeToken: "fixture" }
  )
  await login()
  await settle()
  await input(document.getElementById("twoFactorCode"), "000000")
  await click(button("验证登录"))
  await settle()
  assert.equal(document.querySelector("output").textContent, "/profile?tab=rules#section")
})

test("post-login navigation still rejects an external destination", async (t) => {
  await setup(t, "/login", "//external.example.org")
  t.mock.method(authApi, "login", async () => ({ user: { id: "user" } }))
  await login()
  await settle()
  assert.equal(document.querySelector("output").textContent, "/")
})

test("registration announces both loading steps before exposing the verified account form", async (t) => {
  const settings = Promise.withResolvers()
  const identity = Promise.withResolvers()
  t.mock.method(authApi, "linuxDoPendingRegistration", () => identity.promise)
  await setup(t, "/register?linuxdo=complete", undefined, () => settings.promise)
  const status = () => document.querySelector('[role="status"]')?.textContent
  assert.equal(status(), "正在加载注册设置…")
  assert.equal(document.querySelector("form"), null)
  await act(async () => settings.resolve({ openRegistration: true }))
  await settle()
  assert.equal(status(), "正在加载已验证的 Linux.do 账号...")
  assert.equal(document.querySelector("form"), null)
  await act(async () =>
    identity.resolve({ username: "sample", domains: [{ id: "domain", name: "example.org" }] })
  )
  await settle()
  assert.ok(document.getElementById("localPart"))
  assert.ok(document.body.textContent.includes("@sample"))
})

test("login completed on the registration screen forwards to the original destination", async (t) => {
  const client = await setup(t)
  const pending = Promise.withResolvers()
  t.mock.method(authApi, "login", () => pending.promise)
  await login()
  await act(async () =>
    expireAuthSession(authSessionGeneration(), () => clearAccountCache(client, "registration"))
  )
  await click(document.querySelector('a[href="/register"]'))
  await settle()
  await act(async () => pending.resolve({ user: { id: "user" } }))
  await settle()
  assert.equal(document.querySelector("output")?.textContent, "/profile?tab=rules#section")
})

test("registration completed on the login screen still leads to the profile", async (t) => {
  await setup(t, "/register")
  const pending = Promise.withResolvers()
  t.mock.method(authApi, "register", () => pending.promise)
  await input(document.getElementById("email"), "test@example.org")
  for (const name of ["password", "confirmPassword"])
    await input(document.getElementById(name), "Example01234")
  await click(button("注册"))
  await click(document.querySelector('a[href="/login"]'))
  await settle()
  await act(async () => pending.resolve({ user: { id: "user" } }))
  await settle()
  assert.equal(document.querySelector("output")?.textContent, "/profile")
})
