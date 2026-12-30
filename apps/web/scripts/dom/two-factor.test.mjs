import { test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, input, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

const { authApi } = await import("@/lib/auth-api")
const { default: ProfileOverview } = await import("@/components/profile-overview")
const { api } = await import("@/lib/api")
test("2FA setup releases the submitted password on success and error while keeping manual setup available", async (t) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    window.close()
  })
  const user = {
    id: "u",
    role: "user",
    email: "a@example.org",
    displayName: "Ada",
    permissions: [],
    twoFactorEnabled: false,
  }
  t.mock.method(authApi, "me", async () => ({ user }))
  t.mock.method(api, "linuxDoIdentity", async () => ({ linked: false }))
  const secret = "A".repeat(32)
  let fail = true
  const setup = t.mock.method(api, "setupTwoFactor", async () => {
    if (fail) throw new Error("failed")
    return { secret, otpauthUrl: "otpauth://totp/Blue?secret=" + secret }
  })
  const idle = { isPending: false }
  const render = (available) =>
    act(async () =>
      root.render(
        h(
          QueryClientProvider,
          { client },
          h(
            MemoryRouter,
            null,
            h(ProfileOverview, {
              user,
              profile: idle,
              password: idle,
              updatePreferences: idle,
              twoFactorAvailable: available,
              showRemoteImages: false,
            })
          )
        )
      )
    )
  await render(true)
  const password = () => document.querySelector('[aria-label="当前登录密码"]')
  for (fail of [true, false]) {
    await input(password(), "sample-password")
    await click(button("启用双因素认证"))
    await act(async () => delay(30))
    assert.equal(client.getMutationCache().getAll().length, 0)
    if (fail) assert.equal(password().value, "")
  }
  assert.equal(setup.mock.callCount(), 2)
  const visible = () =>
    [...document.querySelectorAll("input")].some((field) => field.value === secret)
  assert.ok(visible())
  await click(button("取消"))
  assert.ok(!visible())
  await input(password(), "unfinished")
  await render(false)
  await render(true)
  assert.equal(password().value, "")
})
