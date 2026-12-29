import assert from "node:assert/strict"
import { registerHooks } from "node:module"
import { test } from "node:test"
import { MutationObserver, onlineManager, QueryClient, QueryObserver } from "@tanstack/react-query"
import ts from "typescript"
import { createElement } from "react"
import { renderToStaticMarkup } from "react-dom/server"

// Resolve the extensionless imports that Vite ordinarily handles.
const hook = registerHooks({
  load(url, context, nextLoad) {
    const loaded = nextLoad(url, context)
    if (!url.endsWith(".ts")) return loaded
    const source = ts.transpileModule(Buffer.from(loaded.source).toString(), {
      compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext },
    }).outputText
    return { ...loaded, format: "module", source }
  },
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith("@/")) {
      return nextResolve(
        new URL("../src/" + specifier.slice(2) + ".ts", import.meta.url).href,
        context
      )
    }
    if (
      context.parentURL?.endsWith(".ts") &&
      specifier.startsWith("./") &&
      !specifier.endsWith(".ts")
    ) {
      return nextResolve(specifier + ".ts", context)
    }
    return nextResolve(specifier, context)
  },
})
const { toast, useToasts } = await import("../src/hooks/use-toast.ts")
const { fetchMe, patchMe } = await import("../src/hooks/use-me.ts")
const { api } = await import("../src/lib/api.ts")
const { adminApi } = await import("../src/lib/admin-api.ts")
const { backupApi } = await import("../src/lib/backup-api.ts")
const { domainWriteOptions } = await import("../src/lib/admin-domain-write.ts")
const { ruleWriteOptions } = await import("../src/lib/rule-write.ts")
const { createMiniAppSession, readTelegramInitData } = await import("../src/lib/miniapp-session.ts")
const { authSessionGeneration, clearAccountCache, credentialMutationOptions, startAuthSession, expireAuthSession } =
  await import("../src/lib/auth-session.ts")
const { TimeoutError } = await import("../src/lib/ui-errors.ts")
hook.deregister()

function mockRequest(t, handler) {
  let expire
  const originalWindow = globalThis.window
  globalThis.window = {
    setTimeout(callback) {
      expire = callback
      return 1
    },
    clearTimeout() {},
  }
  t.after(() => {
    if (originalWindow === undefined) delete globalThis.window
    else globalThis.window = originalWindow
  })
  const fetch = t.mock.method(globalThis, "fetch", handler)
  return { fetch, expire: () => expire() }
}

test("a cancelled identity request never starts a fetch", async (t) => {
  const { fetch } = mockRequest(t, () => assert.fail("fetch should not be called"))
  await assert.rejects(api.me(AbortSignal.abort()), { name: "AbortError" })
  assert.equal(fetch.mock.callCount(), 0)
})

test("a cancelled identity request cannot expire the session", async (t) => {
  const cancelled = new AbortController()
  const previousGeneration = authSessionGeneration()
  mockRequest(t, (path, { signal }) => {
    assert.equal(path, "/api/me")
    return new Promise((resolve) => {
      signal.addEventListener("abort", () => resolve(new Response(null, { status: 401 })), {
        once: true,
      })
    })
  })
  const result = api.me(cancelled.signal)
  cancelled.abort()
  await assert.rejects(result, { name: "AbortError" })
  assert.equal(authSessionGeneration(), previousGeneration)
})

test("a deadline while reading an HTTP error body is reported as a timeout", async (t) => {
  let reading
  const readingBody = new Promise((resolve) => {
    reading = resolve
  })
  const request = mockRequest(
    t,
    async (_path, { signal }) =>
      new Response(
        new ReadableStream({
          start(stream) {
            signal.addEventListener("abort", () => stream.error(signal.reason), { once: true })
          },
          pull() {
            reading()
          },
        }),
        { status: 503 }
      )
  )
  const result = api.me()
  const rejected = assert.rejects(result, TimeoutError)
  await readingBody
  request.expire()
  await rejected
})

test("a later deadline cannot reclassify an already cancelled request", async (t) => {
  let fail
  const request = mockRequest(
    t,
    () =>
      new Promise((_resolve, reject) => {
        fail = reject
      })
  )
  const cancelled = new AbortController()
  const result = api.me(cancelled.signal)
  const rejected = assert.rejects(result, { name: "AbortError" })
  cancelled.abort()
  request.expire()
  fail(new DOMException("aborted", "AbortError"))
  await rejected
})

test("only a bounded delay in seconds on a 429 response can pause login", async (t) => {
  let status = 429
  let header
  mockRequest(
    t,
    () => new Response("", { status, headers: header ? { "Retry-After": header } : {} })
  )
  for (const [httpStatus, value, expected] of [
    [429, "900", 900],
    [429, "1", 1],
    [429, undefined, undefined],
    [429, "0", undefined],
    [429, "-1", undefined],
    [429, "1.5", undefined],
    [429, "1e2", undefined],
    [429, "999999999999", undefined],
    [401, "900", undefined],
  ]) {
    status = httpStatus
    header = value
    await assert.rejects(api.login({ email: "test@example.test", password: "example" }), {
      name: "ApiError",
      status,
      retryAfterSeconds: expected,
    })
  }
})

test("an invalid Telegram exchange does not expire an existing cookie session", async (t) => {
  const generation = authSessionGeneration()
  mockRequest(t, () => new Response(null, { status: 401 }))
  await assert.rejects(api.miniAppSession("invalid"), { status: 401 })
  assert.equal(authSessionGeneration(), generation)
})

test("Mini App boots share one exchange but cannot revive it after a mailbox 401", async (t) => {
  const client = new QueryClient()
  const authenticate = createMiniAppSession()
  const generation = authSessionGeneration()
  const { fetch } = mockRequest(t, () => Response.json({ ok: true, user: { id: "a" } }))
  const boot = (cancelled = false) => authenticate(client, "init", () => cancelled)
  assert.deepEqual(await Promise.all([boot(true), boot(), boot()]), [
    undefined,
    generation + 1,
    generation + 1,
  ])
  assert.equal(await boot(), generation + 1)
  expireAuthSession(generation + 1, () => {})
  await assert.rejects(boot(), /登录会话已失效/)
  assert.equal(authSessionGeneration(), generation + 2)
  assert.equal(fetch.mock.callCount(), 1)
})

test("Mini App retries malformed exchanges and rejects a late success across login", async (t) => {
  const client = new QueryClient()
  const authenticate = createMiniAppSession()
  let valid = false
  const { fetch } = mockRequest(t, () =>
    Response.json(valid ? { ok: true, user: { id: "a" } } : {})
  )
  await assert.rejects(
    authenticate(client, "init", () => false),
    /Telegram 登录失败/
  )
  valid = true
  const late = authenticate(client, "init", () => false)
  startAuthSession(client)
  const generation = authSessionGeneration()
  await assert.rejects(late, { status: 401 })
  assert.equal(authSessionGeneration(), generation)
  assert.equal(fetch.mock.callCount(), 2)
})

test("old share conflicts and invite misses cannot reconcile a new account's cache", async (t) => {
  const client = new QueryClient()
  const pending = []
  mockRequest(t, () => new Promise((resolve) => pending.push(resolve)))
  const leave = api.leaveMailboxShare("share")
  const remove = adminApi.deleteRegistrationInvite("invite")
  const settings = api.publicSettings()
  startAuthSession(client)
  pending[0](new Response(null, { status: 409 }))
  pending[1](new Response(null, { status: 404 }))
  pending[2](Response.json({ siteTitle: "Public" }))
  await Promise.all([
    assert.rejects(leave, { status: 401 }),
    assert.rejects(remove, { status: 401 }),
    settings.then((value) => assert.equal(value.siteTitle, "Public")),
  ])
  const current = api.leaveMailboxShare("share")
  pending[3](new Response(null, { status: 409 }))
  await assert.rejects(current, { status: 409 })
})

test("stale transport and malformed response errors are isolated from the next account", async (t) => {
  const client = new QueryClient()
  const pending = []
  mockRequest(t, () => {
    const reply = Promise.withResolvers()
    pending.push(reply)
    return reply.promise
  })
  const oldRead = api.mailboxShares()
  const oldWrite = api.leaveMailboxShare("share")
  startAuthSession(client)
  const rejected = [
    assert.rejects(oldRead, { name: "ApiError", status: 401 }),
    assert.rejects(oldWrite, { name: "ApiError", status: 401 }),
  ]
  pending[0].resolve(new Response("<html>unexpected response</html>"))
  pending[1].reject(new TypeError("offline"))
  await Promise.all(rejected)

  const currentRead = api.mailboxShares()
  pending[2].resolve(new Response("<html>unexpected response</html>"))
  await assert.rejects(currentRead, { name: "ApiError", status: 0 })
  const currentWrite = api.leaveMailboxShare("share")
  pending[3].reject(new TypeError("offline"))
  await assert.rejects(currentWrite, { name: "Error", message: "网络请求失败" })
})

test("logout requires explicit server confirmation before clearing the session", async (t) => {
  const generation = authSessionGeneration()
  let response
  mockRequest(t, (path, init) => {
    assert.equal(path, "/api/auth/logout")
    assert.equal(init.method, "POST")
    return response
  })
  for (response of [
    new Response(null, { status: 204 }),
    Response.json(null),
    Response.json({}),
    Response.json({ ok: false }),
    Response.json({ ok: "true" }),
  ]) {
    await assert.rejects(api.logout(), { name: "ApiError", status: 0 })
  }
  response = Response.json({ ok: true })
  assert.deepEqual(await api.logout(), { ok: true })
  assert.equal(authSessionGeneration(), generation)
})

test("compose writes cannot discard edits on missing or malformed receipts", async (t) => {
  const payload = { clientToken: "same-attempt", subject: "draft", to: ["a@example.test"] }
  let response
  mockRequest(t, (_path, init) => {
    assert.equal(JSON.parse(init.body).clientToken, payload.clientToken)
    return response
  })
  for (const write of [api.send, api.scheduleSend, api.saveDraft]) {
    for (response of [
      new Response(null, { status: 204 }),
      Response.json({ ok: true }),
      Response.json({ id: " " }),
      Response.json({ id: 123 }),
    ]) {
      await assert.rejects(write(payload), { name: "ApiError", status: 0 })
    }
    const item = { id: "message", sendAt: "2026-01-01T10:00:00Z" }
    for (const status of [200, 201]) {
      response = Response.json(item, { status })
      assert.deepEqual(await write(payload), item)
    }
  }
  response = Response.json({ id: "different" })
  await assert.rejects(api.saveDraft(payload, "original"), { status: 0 })
  response = Response.json({ id: "schedule", sendAt: "invalid" })
  await assert.rejects(api.scheduleSend(payload), { status: 0 })
})

test("identity verification drops privileged reads and pending responses on a same-user downgrade", async (t) => {
  const client = new QueryClient()
  let user = { id: "a", role: "admin", permissions: [] }
  let resolveRead
  mockRequest(t, (path) => {
    if (path === "/api/me") return Response.json({ user })
    return new Promise((resolve) => {
      resolveRead = resolve
    })
  })
  const verify = () => client.fetchQuery({ queryKey: ["me"], queryFn: fetchMe, staleTime: 0 })
  await verify()
  client.setQueryData(["public-settings"], { siteTitle: "Public" })
  const key = ["admin", "settings"]
  for (const reduced of [
    { ...user, role: "user", permissions: ["admin.overview.view", "admin.settings.view"] },
    { ...user, role: "user", permissions: ["admin.overview.view"] },
  ]) {
    const generation = authSessionGeneration()
    const pending = adminApi.systemSettings()
    client.setQueryData(key, { smtpHost: "internal" })
    user = reduced
    await verify()
    resolveRead(Response.json({ smtpHost: "old" }))
    await assert.rejects(pending, { status: 401 })
    assert.equal(authSessionGeneration(), generation + 1)
    assert.equal(client.getQueryData(key), undefined)
    assert.deepEqual(client.getQueryData(["me"]), { user })
    assert.deepEqual(client.getQueryData(["public-settings"]), { siteTitle: "Public" })
  }
})

test("grants, reordered permissions and profile edits preserve current queries", async (t) => {
  const client = new QueryClient()
  const generation = authSessionGeneration()
  const permissions = ["mail.access", "mail.messages.read"]
  const user = { id: "a", role: "user", permissions }
  client.setQueryData(["me"], { user })
  client.setQueryData(["messages"], ["kept"])
  mockRequest(t, () =>
    Response.json({
      user: {
        ...user,
        displayName: "A",
        permissions: [...permissions].reverse().concat("mail.messages.send"),
      },
    })
  )
  await client.fetchQuery({ queryKey: ["me"], queryFn: fetchMe })
  assert.equal(authSessionGeneration(), generation)
  assert.deepEqual(client.getQueryData(["messages"]), ["kept"])
})

test("an invalid mailbox directory cannot complete cookie-based Mini App boot", async (t) => {
  let items
  mockRequest(t, () => Response.json({ items }))
  const item = { id: "box", address: "box@example.test" }
  for (items of [null, undefined, {}, [null], [{ id: "box" }], [{ ...item, access: "unknown" }]]) {
    await assert.rejects(api.myMailboxes(), { name: "ApiError", status: 0 })
  }
  for (items of [[], [item], [{ ...item, access: "read" }]]) {
    assert.deepEqual(await api.myMailboxes(), { items })
  }
})

test("avatar writes require confirmation before changing the identity cache", async (t) => {
  const file = new File(["image"], "avatar.png")
  const replies = [{ ok: true, avatarUrl: "https://example.org/tracker" }, {}, { ok: false }]
  mockRequest(t, () => Response.json(replies.shift()))
  await assert.rejects(api.updateAvatar(file), { status: 0 })
  await assert.rejects(api.updateAvatar(file), { status: 0 })
  await assert.rejects(api.deleteAvatar(), { status: 0 })
})

test("avatar patches preserve preferences, account boundaries and permission freshness", () => {
  const client = new QueryClient()
  const key = ["me"]
  const original = { user: { id: "one", role: "user" }, preferences: { showRemoteImages: true } }
  client.setQueryData(key, original, { updatedAt: 50 })
  const avatarUrl = "/api/me/avatar?v=123"
  patchMe(client, "one", { user: { avatarUrl } })
  assert.deepEqual(client.getQueryData(key), { ...original, user: { ...original.user, avatarUrl } })
  patchMe(client, "other", { user: { avatarUrl: undefined } })
  assert.equal(client.getQueryData(key).user.avatarUrl, avatarUrl)
  patchMe(client, "one", { user: { avatarUrl: undefined } })
  assert.equal(client.getQueryData(key).user.avatarUrl, undefined)
  assert.equal(client.getQueryState(key).dataUpdatedAt, 50)
})

test("password changes require a positive acknowledgement", async (t) => {
  const payload = { currentPassword: "current", newPassword: "Replacement123" }
  let response
  mockRequest(t, (path, init) => {
    assert.equal(path, "/api/me/password")
    assert.deepEqual(JSON.parse(init.body), payload)
    return response
  })
  for (response of [new Response(null, { status: 204 }), Response.json({ ok: false })]) {
    await assert.rejects(api.changePassword(payload), { status: 0 })
  }
  response = Response.json({ ok: true })
  assert.deepEqual(await api.changePassword(payload), { ok: true })
})

test("Linux.do rejects ambiguous identity and unlink replies but accepts an already absent link", async (t) => {
  let response
  mockRequest(t, (path) => {
    assert.equal(path, "/api/me/auth/linuxdo")
    return Response.json(response)
  })
  for (response of [null, {}, { linked: "false" }, { linked: true, username: {} }]) {
    await assert.rejects(api.linuxDoIdentity(), { status: 0 })
  }
  for (response of [{ linked: false }, { linked: true, username: "alice" }]) {
    assert.deepEqual(await api.linuxDoIdentity(), response)
  }
  const payload = { currentPassword: "example" }
  for (response of [null, {}, { ok: false, unlinked: true }, { ok: true }]) {
    await assert.rejects(api.unlinkLinuxDo(payload), { status: 0 })
  }
  for (response of [{ ok: true, unlinked: false }, { ok: true, unlinked: true }]) {
    assert.deepEqual(await api.unlinkLinuxDo(payload), response)
  }
})

test("token operations reject missing receipts, wrong IDs and malformed metadata", async (t) => {
  const item = {
    id: "one",
    name: "Integration",
    revoked: false,
    scopes: ["messages:read"],
    disabled: false,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
    expiresAt: "2027-01-01T00:00:00Z",
    lastUsedAt: "2026-02-01T00:00:00Z",
  }
  const payload = { name: item.name, scopes: item.scopes, currentPassword: "example" }
  let response
  mockRequest(t, () => response)
  for (const write of [
    () => api.createApiToken(payload),
    () => api.updateApiToken(item.id, { disabled: true }),
    () => api.deleteApiToken(item.id),
  ]) {
    response = new Response(null, { status: 204 })
    await assert.rejects(write(), { status: 0 })
    response = Response.json({ ok: false })
    await assert.rejects(write(), { status: 0 })
  }
  response = Response.json({ item, token: "  " })
  await assert.rejects(api.createApiToken(payload), { status: 0 })
  response = Response.json({ ...item, id: "another" })
  await assert.rejects(api.updateApiToken(item.id, {}), { status: 0 })
  for (const bad of [null, {}, { id: "" }, { scopes: [{}] }, { disabled: 1 }, { expiresAt: "?" }, { revoked: 1 }, { revoked: true }]) {
    const malformed = bad && Object.keys(bad).length ? { ...item, ...bad } : bad
    response = Response.json({ items: [malformed] })
    await assert.rejects(api.apiTokens(), { status: 0 })
    response = Response.json({ item: malformed, token: "one-time" })
    await assert.rejects(api.createApiToken(payload), { status: 0 })
  }

  const extra = { ...item, token: "secret", tokenHash: "hash" }
  response = Response.json({ token: "one-time", item: extra })
  assert.deepEqual(await api.createApiToken(payload), { token: "one-time", item })
  response = Response.json(extra)
  assert.deepEqual(await api.updateApiToken(item.id, { disabled: false }), item)
  response = Response.json({ token: "secret", items: [extra, { ...extra, id: "old", scopes: null }] })
  assert.deepEqual(await api.apiTokens(), { items: [item, { ...item, id: "old", scopes: [] }] })
  response = Response.json({ ok: true })
  assert.deepEqual(await api.deleteApiToken(item.id), { ok: true })
})

test("a late profile write cannot clear a failed identity refresh", async (t) => {
  const client = new QueryClient()
  const user = { id: "a", role: "admin", permissions: [] }
  const key = ["me"]
  const verify = () => client.fetchQuery({ queryKey: key, queryFn: fetchMe, staleTime: 0 })
  let offline = false
  mockRequest(t, () => offline ? new Response(null, { status: 503 }) : Response.json({ user }))
  await verify()
  offline = true
  await assert.rejects(verify(), { status: 503 })
  patchMe(client, user.id, { user: { displayName: "late" } })
  assert.equal(client.getQueryState(key).status, "error")
  assert.equal(client.getQueryState(key).error.status, 503)
  offline = false
  await verify()
  assert.equal(client.getQueryState(key).status, "success")
})

test("identity checks reject malformed grants and recover from broken hydrated permissions", async (t) => {
  const client = new QueryClient()
  const key = ["me"]
  const valid = { id: "a", role: "user", permissions: [] }
  let user
  mockRequest(t, () => Response.json({ user }))
  const verify = () => client.fetchQuery({ queryKey: key, queryFn: fetchMe, staleTime: 0 })
  for (const patch of [
    { id: " " }, { id: 1 }, { role: "unknown" }, { disabled: true },
    { permissions: "admin.users.view" }, { permissions: [null] }, { permissions: {} },
  ]) {
    user = { ...valid, ...patch }
    await assert.rejects(verify(), { status: 0 })
    assert.equal(client.getQueryData(key), undefined)
  }
  client.setQueryData(key, { user })
  client.setQueryData(["admin", "users"], ["old"])
  user = valid
  await verify()
  assert.equal(client.getQueryData(["admin", "users"]), undefined)
  assert.deepEqual(client.getQueryData(key), { user })
})

test("manual and QR enrollment must agree on one TOTP secret", async (t) => {
  const secret = "ABCDEFGH234567AB".repeat(2)
  const otpauthUrl = 'otpauth://totp/BlueMail%20Email:user@example.test?secret=' + secret + '&digits=6&period=30'
  let reply
  mockRequest(t, () => Response.json(reply))
  for (reply of [
    {}, { secret: {}, otpauthUrl }, { secret, otpauthUrl: "https://example.test/" },
    { secret, otpauthUrl: otpauthUrl.replace(secret, "wrong") },
    { secret, otpauthUrl: otpauthUrl + "&secret=another" },
  ]) await assert.rejects(api.setupTwoFactor("password"), { status: 0 })
  reply = { secret, otpauthUrl }
  assert.deepEqual(await api.setupTwoFactor("password"), reply)
})

test("2FA changes require the requested state for the same user", async (t) => {
  let reply
  const { fetch } = mockRequest(t, () => Response.json(reply))
  for (const enabled of [true, false]) {
    const change = () => api.setTwoFactor("a", enabled, "012345", "password")
    for (reply of [
      {}, { user: { id: "a" } }, { user: { id: "a", twoFactorEnabled: !enabled } },
      { user: { id: "b", twoFactorEnabled: enabled } },
    ]) await assert.rejects(change(), { status: 0 })
    reply = { user: { id: "a", twoFactorEnabled: enabled } }
    assert.equal(await change(), enabled)
    const [url, init] = fetch.mock.calls.at(-1).arguments
    assert.equal(url, enabled ? "/api/me/2fa/enable" : "/api/me/2fa/disable")
    assert.deepEqual(JSON.parse(init.body), { code: "012345", currentPassword: "password" })
  }
  assert.equal(fetch.mock.callCount(), 10)
})

test("offline credential submissions settle once and never resume after leaving the form", async (t) => {
  const client = new QueryClient()
  const previous = onlineManager.isOnline()
  t.after(() => {
    onlineManager.setOnline(previous)
    client.clear()
  })
  const { fetch } = mockRequest(t, () => { throw new TypeError("offline") })
  onlineManager.setOnline(false)
  const observer = new MutationObserver(client, {
    ...credentialMutationOptions,
    mutationFn: api.login,
  })
  const leave = observer.subscribe(() => {})
  const result = observer.mutate({ email: "test@example.test", password: "example" })
  const rejected = assert.rejects(result, /网络请求失败/)
  await new Promise(setImmediate)
  assert.equal(observer.getCurrentResult().isPaused, false)
  await rejected
  assert.equal(fetch.mock.callCount(), 1)
  observer.reset()
  leave()
  onlineManager.setOnline(true)
  await client.resumePausedMutations()
  assert.equal(fetch.mock.callCount(), 1)
  assert.equal(observer.getCurrentResult().variables, undefined)
})

test("invite creation verifies the code, use limit and granted groups before confirmation", async (t) => {
  const item = {
    id: "inv_1", revision: "initial", code: "TEAM-2026", usedCount: 0, maxUses: 2, remainingUses: 2,
    permissionGroupIds: ["team"], permissionGroups: [{ id: "team", name: "Team" }],
  }
  const payload = { code: "team-2026", maxUses: 2, permissionGroupIds: ["team"] }
  let reply
  mockRequest(t, () => Response.json(reply))
  for (const patch of [
    { id: "" }, { code: "OTHER" }, { maxUses: 3, remainingUses: 3 },
    { permissionGroupIds: [], permissionGroups: [] }, { permissionGroups: [] },
    { revision: "" }, { unavailableGroupIds: ["team"] },
    { usedCount: 1, remainingUses: 1 },
  ]) {
    reply = { ...item, ...patch }
    await assert.rejects(adminApi.createRegistrationInvite(payload), { status: 0 })
  }
  reply = item
  assert.deepEqual(await adminApi.createRegistrationInvite(payload), item)
  assert.deepEqual(await adminApi.createRegistrationInvite({ ...payload, code: undefined }), item)
  reply = { items: [null] }
  await assert.rejects(adminApi.registrationInvites(0, 10), { status: 0 })
  for (const patch of [{ unavailableGroupIds: ["other"] }, { usedCount: 3, remainingUses: -1 }]) {
    reply = { items: [{ ...item, ...patch }] }
    await assert.rejects(adminApi.registrationInvites(0, 10), { status: 0 })
  }
  reply = { items: [item] }
  assert.deepEqual(await adminApi.registrationInvites(0, 10), reply)
  for (reply of [null, {}, { ok: false }, { ok: "true" }])
    await assert.rejects(adminApi.deleteRegistrationInvite(item.id), { status: 0 })
  reply = { ok: true }
  assert.deepEqual(await adminApi.deleteRegistrationInvite(item.id), reply)
})

test("Telegram settings expose only metadata and saves confirm the requested destination", async (t) => {
  const saved = {
    available: true, configured: true, tokenSet: true, chatId: "123456", botUsername: "robot",
    enabled: true, lastDeliveredAt: "2026-01-01T00:00:00Z", lastError: "",
  }
  const payload = { chatId: saved.chatId, enabled: true, botToken: "sensitive" }
  let reply = { ...saved, botToken: payload.botToken, webhookSecret: "secret" }
  mockRequest(t, () => Response.json(reply))
  assert.deepEqual(await api.telegramSettings(), saved)
  assert.deepEqual(await api.saveTelegramSettings(payload), saved)
  for (reply of [null, {}, { ...saved, enabled: "false" }, { ...saved, tokenSet: false }])
    await assert.rejects(api.telegramSettings(), { status: 0 })
  for (reply of [{ ...saved, chatId: "other" }, { ...saved, enabled: false }, {}])
    await assert.rejects(api.saveTelegramSettings(payload), { status: 0 })
  reply = { ...saved, configured: false, tokenSet: false, enabled: false, chatId: "", botUsername: "" }
  assert.deepEqual(await api.telegramSettings(), reply)
  for (reply of [null, {}, { ok: false }]) {
    await assert.rejects(api.testTelegramSettings(), { status: 0 })
    await assert.rejects(api.deleteTelegramSettings(), { status: 0 })
  }
  reply = { ok: true }
  assert.deepEqual(await api.testTelegramSettings(), reply)
  assert.deepEqual(await api.deleteTelegramSettings(), reply)
})

test("current Mini App launch parameters take precedence over stored SDK data", () => {
  const current = "query_id=fresh&user=a%2Bb&hash=123"
  const params = new URLSearchParams({ tgWebAppData: current })
  const stale = () => "used"
  for (const target of [
    { hash: "", search: "?" + params },
    { hash: "#" + params, search: "?tgWebAppData=old" },
    { hash: "#route?" + params, search: "" },
  ]) assert.equal(readTelegramInitData(target, stale), current)
  assert.equal(readTelegramInitData({ hash: "", search: "" }, stale), "used")
  assert.equal(readTelegramInitData({ hash: "", search: "" }, () => undefined), "")
})

test("ambiguous Mini App receipts never start an authenticated session", async (t) => {
  const client = new QueryClient()
  const authenticate = createMiniAppSession()
  const generation = authSessionGeneration()
  let reply
  mockRequest(t, () => Response.json(reply))
  for (reply of [{ ok: "false", user: { id: "a" } }, { ok: true, user: { id: " " } }, { ok: true, user: { id: 1 } }]) {
    await assert.rejects(authenticate(client, "init", () => false), /Telegram 登录失败/)
    assert.equal(authSessionGeneration(), generation)
  }
})

test("sender directories require complete, uniquely scoped rows and discard write-only fields", async (t) => {
  const row = {
    id: "r1", mailboxId: "", email: "alice@example.org", reason: "", createdAt: "2026-12-01T00:00:00Z",
  }
  const local = { ...row, id: "r2", mailboxId: "box" }
  let reply
  mockRequest(t, () => Response.json(reply))
  for (const read of [api.blockedSenders, api.allowedSenders]) {
    for (reply of [
      null, {}, { items: [null] }, { items: [row], nextCursor: "more" }, { items: [row], totalCount: 2 },
      { items: [row, { ...local, id: row.id }] },
      { items: [row, { ...row, id: "r2", email: row.email.toUpperCase() }] },
      ...[{ id: " " }, { mailboxId: null }, { email: 42 }, { reason: null }, { createdAt: "bad" }]
        .map((patch) => ({ items: [{ ...row, ...patch }] })),
    ]) await assert.rejects(read(), { status: 0 })
    // Pre-validation addresses must remain visible so the owner can remove them.
    const legacy = { ...row, id: "legacy", email: "a@b@c" }
    reply = { items: [{ ...row, removedOpposite: true, userId: "owner" }, local, legacy] }
    assert.deepEqual(await read(), { items: [row, local, legacy] })
  }
})

test("sender writes only confirm the submitted scope, address and note, without replay", async (t) => {
  const payload = { mailboxId: "box", email: " Alice@EXAMPLE.org ", reason: " note\u0085" }
  const item = {
    id: "rule", mailboxId: "box", email: "alice@example.org", reason: "note",
    createdAt: "2026-12-01T00:00:00Z",
  }
  let reply
  const { fetch } = mockRequest(t, () => reply === undefined ? new Response(null) : Response.json(reply))
  for (const [create, remove] of [
    [api.createBlockedSender, api.deleteBlockedSender],
    [api.createAllowedSender, api.deleteAllowedSender],
  ]) {
    for (reply of [
      undefined, null, {}, { ...item, id: " " }, { ...item, mailboxId: "" },
      { ...item, email: "bob@example.org" }, { ...item, reason: "concurrent overwrite" },
      { ...item, removedOpposite: "false" }, { ...item, createdAt: "bad" },
    ]) {
      const calls = fetch.mock.callCount()
      await assert.rejects(create(payload), { status: 0 })
      assert.equal(fetch.mock.callCount(), calls + 1)
    }
    reply = item
    assert.deepEqual(await create(payload), item)
    reply = { ...item, mailboxId: "", removedOpposite: true }
    for (const mailboxId of ["", "all"]) assert.deepEqual(await create({ ...payload, mailboxId }), reply)
    for (reply of [undefined, {}, { ok: false }, { ok: 1 }]) {
      await assert.rejects(remove(item.id), { status: 0 })
    }
    reply = { ok: true }
    assert.deepEqual(await remove(item.id), reply)
  }
})

test("sharing verifies the recipient, effective scope and expiry before reporting a grant", async (t) => {
  const payload = {
    mailboxId: "box", sharedWithUserId: "recipient", scope: "custom", includeStarred: false,
    folderIds: ["b", "a"], labelIds: ["tag"], allowAttachments: false,
    expiresAt: "2030-01-01T00:00:00.000Z",
  }
  const share = {
    ...payload, id: "share", version: 2, status: "active", folderIds: ["a", "b"],
    expiresAt: "2030-01-01T00:00:00Z",
  }
  let result = share
  mockRequest(t, () => Response.json(result))
  assert.deepEqual(await api.createMailboxShare(payload), share)
  for (const patch of [
    { mailboxId: "other" }, { sharedWithUserId: "other" }, { version: 0 }, { status: "left" },
    { scope: "all" }, { folderIds: ["a", "a"] }, { labelIds: [] }, { includeStarred: true },
    { allowAttachments: true }, { expiresAt: undefined }, { expiresAt: "2031-01-01T00:00:00Z" },
  ]) {
    result = { ...share, ...patch }
    await assert.rejects(api.createMailboxShare(payload), { status: 0 })
  }
  const update = { version: 2, scope: "all", folderIds: ["b"], labelIds: [], includeStarred: true, allowAttachments: false }
  const changed = { ...share, version: 3, scope: "all", folderIds: [], labelIds: [] }
  result = changed
  assert.deepEqual(await api.updateMailboxShare(share, update), changed)
  for (const patch of [{ version: 2 }, { version: 4 }, { id: "other" }, { expiresAt: undefined }]) {
    result = { ...changed, ...patch }
    await assert.rejects(api.updateMailboxShare(share, update), { status: 0 })
  }
  result = { ...changed }
  delete result.expiresAt
  await assert.rejects(api.updateMailboxShare(share, { ...update, expiresInDays: 7 }), { status: 0 })
  assert.deepEqual(await api.updateMailboxShare(share, { ...update, expiresInDays: 0 }), result)
})

test("revoking and leaving a share require positive confirmation", async (t) => {
  let receipt
  mockRequest(t, () => receipt === undefined ? new Response(null, { status: 204 }) : Response.json(receipt))
  for (const remove of [api.deleteMailboxShare, api.leaveMailboxShare]) {
    for (receipt of [undefined, {}, { ok: false }, { ok: "true" }]) {
      await assert.rejects(remove("share"), { status: 0 })
    }
    receipt = { ok: true }
    assert.deepEqual(await remove("share"), receipt)
  }
})

test("sign-out, identity changes and lost grants immediately withdraw mail notices", () => {
  function Notices() {
    return useToasts().map((notice) => notice.title).join(",")
  }
  const current = () => renderToStaticMarkup(createElement(Notices))
  const client = new QueryClient()
  startAuthSession(client)
  toast({ title: "private subject", onClick: () => {} })
  assert.equal(current(), "private subject")
  expireAuthSession(authSessionGeneration(), () => clearAccountCache(client))
  assert.equal(current(), "")
  toast({ title: "login feedback" })
  clearAccountCache(client, "registration")
  assert.equal(current(), "login feedback")
  startAuthSession(client)
  assert.equal(current(), "")
  client.setQueryData(["me"], { user: { id: "alice" } })
  toast({ title: "private snippet" })
  startAuthSession(client, "me")
  assert.equal(current(), "")
  toast({ title: "another private subject" })
  expireAuthSession(authSessionGeneration(), () => clearAccountCache(client, "registration"))
  assert.equal(current(), "")
})

test("rule writes require matching scope, execution flags, counts and a positive delete receipt", async (t) => {
  const input = {
    mailboxId: "box",
    name: "Star",
    matchMode: "all",
    enabled: true,
    conditions: [{ field: "all", operator: "equals", value: "true" }],
    actions: [{ type: "star" }],
    applyToExisting: true,
    stopProcessing: false,
  }
  const saved = { ...input, id: "rule-1" }
  let reply = saved
  mockRequest(t, () =>
    reply === undefined ? new Response(null, { status: 204 }) : Response.json(reply)
  )
  assert.deepEqual(await api.createRule(input), saved)
  reply = { ...saved, mailboxId: "", appliedExistingCount: 5, appliedExistingFailed: 1 }
  assert.deepEqual(await api.createRule({ ...input, mailboxId: "all" }), reply)
  for (reply of [
    undefined,
    {},
    { ...saved, mailboxId: "other" },
    { ...saved, enabled: false },
    { ...saved, applyToExisting: false },
    { ...saved, stopProcessing: true },
    { ...saved, actions: [{ type: "trash" }] },
    { ...saved, appliedExistingCount: -1 },
    { ...saved, appliedExistingFailed: "2" },
  ]) {
    await assert.rejects(api.createRule(input), { status: 0 })
  }
  for (reply of [undefined, {}, { ok: false }]) {
    await assert.rejects(api.deleteRule(saved.id), { status: 0 })
  }
  reply = { ok: true }
  assert.deepEqual(await api.deleteRule(saved.id), reply)
})

test("a lost bulk rule receipt replaces pre-write reads and invalidates only affected mail", async (t) => {
  const client = new QueryClient()
  t.after(() => client.clear())
  const pending = []
  const rules = new QueryObserver(client, {
    queryKey: ["rules"],
    queryFn: () => new Promise((resolve) => pending.push(resolve)),
  })
  t.after(rules.subscribe(() => {}))
  const { fetch } = mockRequest(t, () => new Response(null, { status: 204 }))
  const writer = new MutationObserver(client, ruleWriteOptions(client, api.createRule))
  client.setQueryData(["messages", "box"], ["old"])
  client.setQueryData(["messages", "other"], ["unaffected"])
  const write = assert.rejects(
    writer.mutate({ mailboxId: "box", enabled: true, applyToExisting: true }),
    { status: 0 }
  )
  await new Promise(setImmediate)
  assert.equal(pending.length, 2)
  assert.equal(client.getQueryData(["messages", "box"]), undefined)
  assert.deepEqual(client.getQueryData(["messages", "other"]), ["unaffected"])
  pending[1]({ items: ["saved"] })
  await write
  pending[0]({ items: [] })
  await new Promise(setImmediate)
  assert.deepEqual(client.getQueryData(["rules"]), { items: ["saved"] })
  assert.equal(fetch.mock.callCount(), 1)
})

test("rule errors from a previous account cannot reset the new account's messages or rules", async (t) => {
  const client = new QueryClient()
  t.after(() => client.clear())
  let rejectRequest
  mockRequest(
    t,
    () =>
      new Promise((_, reject) => {
        rejectRequest = reject
      })
  )
  const writer = new MutationObserver(client, ruleWriteOptions(client, api.createRule))
  const write = assert.rejects(
    writer.mutate({ mailboxId: "", enabled: true, applyToExisting: true })
  )
  await new Promise(setImmediate)
  startAuthSession(client)
  client.setQueryData(["rules"], { items: [] })
  client.setQueryData(["messages", "box"], ["current"])
  rejectRequest(new TypeError("offline"))
  await write
  assert.equal(client.getQueryState(["rules"]).isInvalidated, false)
  assert.deepEqual(client.getQueryData(["messages", "box"]), ["current"])
})

test("offline rule deletions are never replayed and a missing rule triggers a fresh list", async (t) => {
  const client = new QueryClient()
  const previous = onlineManager.isOnline()
  t.after(() => {
    onlineManager.setOnline(previous)
    client.clear()
  })
  const { fetch } = mockRequest(t, () => {
    if (!onlineManager.isOnline()) throw new TypeError("offline")
    return new Response(null, { status: 404 })
  })
  const writer = new MutationObserver(client, ruleWriteOptions(client, api.deleteRule))
  onlineManager.setOnline(false)
  await assert.rejects(writer.mutate("id"), /网络请求失败/)
  onlineManager.setOnline(true)
  await client.resumePausedMutations()
  assert.equal(fetch.mock.callCount(), 1)
  client.setQueryData(["rules"], { items: ["id"] })
  await assert.rejects(writer.mutate("id"), { status: 404 })
  assert.equal(client.getQueryState(["rules"]).isInvalidated, true)
})

test("a rejected rule preserves mail while a timeout applying a global rule resets all local mail", async (t) => {
  const client = new QueryClient()
  t.after(() => client.clear())
  let status = 400
  const { expire, fetch } = mockRequest(t, (_, { signal }) => {
    if (status) return new Response(null, { status })
    return new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason)))
  })
  const input = { mailboxId: "", enabled: true, applyToExisting: true }
  const writer = new MutationObserver(client, ruleWriteOptions(client, api.createRule))
  client.setQueryData(["rules"], { items: [] })
  client.setQueryData(["messages", "box"], ["old"])
  client.setQueryData(["messages", "other"], ["old"])
  await assert.rejects(writer.mutate(input), { status: 400 })
  assert.deepEqual(client.getQueryData(["messages", "box"]), ["old"])
  assert.equal(client.getQueryState(["rules"]).isInvalidated, false)
  status = 500
  await assert.rejects(writer.mutate({ ...input, enabled: false }), { status: 500 })
  assert.deepEqual(client.getQueryData(["messages", "box"]), ["old"])
  assert.equal(client.getQueryState(["rules"]).isInvalidated, true)
  status = 0
  const write = assert.rejects(writer.mutate(input), TimeoutError)
  await new Promise(setImmediate)
  expire()
  await write
  assert.equal(client.getQueryData(["messages", "box"]), undefined)
  assert.equal(client.getQueryData(["messages", "other"]), undefined)
  assert.equal(fetch.mock.callCount(), 3)
})

test("star changes require the server to confirm the requested flag", async (t) => {
  let response
  const { fetch } = mockRequest(t, () => response)
  for (const starred of [true, false]) {
    for (response of [
      new Response(null, { status: 204 }),
      Response.json({ ok: false, starred }),
      Response.json({ ok: true }),
      Response.json({ ok: true, starred: !starred }),
    ]) {
      await assert.rejects(api.star("message", starred), { name: "ApiError", status: 0 })
    }
    response = Response.json({ ok: true, starred: !starred })
    await assert.rejects(api.externalStar("account", "remote", starred), { status: 0 })
    response = Response.json({ ok: true, starred })
    assert.deepEqual(await api.externalStar("account", "remote", starred), { ok: true, starred })
    response = Response.json({ ok: true, starred })
    assert.deepEqual(await api.star("message", starred), { ok: true, starred })
    const [path, init] = fetch.mock.calls.at(-1).arguments
    assert.equal(path, "/api/mail/messages/message/star")
    assert.equal(init.method, "POST")
    assert.deepEqual(JSON.parse(init.body), { starred })
  }
})

test("mail reads normalize null address lists and reject mismatched or unusable messages", async (t) => {
  let body
  mockRequest(t, () => Response.json(body))
  const item = {
    id: "msg", mailboxId: "box", from: "me@example.test", subject: "Sent", folder: "Sent",
    isRead: true, isStarred: false, to: null, cc: ["copy@example.test"],
  }
  body = item
  const sent = await api.message("msg")
  assert.equal(sent.to.join(", "), "")
  assert.deepEqual(sent.cc, item.cc)
  body = { items: [item] }
  const list = () => api.messages("Sent", "", "", "box")
  assert.deepEqual((await list()).items, [sent])
  for (const invalid of [null, { ...item, from: null }, { ...item, to: "address" }, { ...item, cc: [{}] }]) {
    body = invalid
    await assert.rejects(api.message("msg"), { status: 0 })
    body = { items: [invalid] }
    await assert.rejects(list(), { status: 0 })
  }
  body = { ...item, id: "other" }
  await assert.rejects(api.message("msg"), { status: 0 })
  body = { items: [{ ...item, mailboxId: "other" }] }
  await assert.rejects(list(), { status: 0 })
  body = { items: [], nextCursor: {} }
  await assert.rejects(list(), { status: 0 })
})

test("domain writes verify the target and reconcile uncertain results without overwriting DNS", async (t) => {
  const client = new QueryClient()
  t.after(() => client.clear())
  const key = ["admin", "domains"]
  const domain = { id: "a", name: "mail.example", status: "active", dnsStatus: "ok", dkimSelector: "mail", createdAt: "2026-03-01T00:00:00Z" }
  const write = new MutationObserver(client, domainWriteOptions(client))
  const disable = { kind: "update", domain, status: "disabled" }
  let body
  const { fetch } = mockRequest(t, (path, init) =>
    Response.json(path === "/api/admin/domains" && !init.method ? { items: [domain] } : body)
  )
  for (body of [{ ...domain, status: "disabled", id: "b" }, domain, {}]) {
    client.setQueryData(key, { items: [domain] })
    client.setQueryData(["mailboxes", "mine"], {})
    await assert.rejects(write.mutate(disable), { status: 0 })
    assert.deepEqual(client.getQueryData(key).items, [domain])
    assert.equal(client.getQueryState(key).isInvalidated, true)
    assert.equal(client.getQueryState(["mailboxes", "mine"]).isInvalidated, true)
  }
  client.setQueryData(key, { items: [domain] })
  body = { ...domain, status: "disabled", dnsStatus: "stale" }
  await write.mutate(disable)
  assert.deepEqual(client.getQueryData(key).items, [{ ...domain, status: "disabled" }])
  assert.equal(client.getQueryState(key).isInvalidated, false)
  await assert.rejects(write.mutate({ kind: "delete", domain }), { status: 409 })
  assert.equal(fetch.mock.calls.filter(({ arguments: [, init] }) => init.method === "POST").length, 4)
  assert.equal(fetch.mock.callCount(), 8)
  client.setQueryData(key, { items: [domain] })
  client.setQueryData(["admin", "aliases"], {})
  body = { ok: false }
  await assert.rejects(write.mutate({ kind: "delete", domain }), { status: 0 })
  assert.equal(client.getQueryState(["admin", "aliases"]).isInvalidated, true)
  await assert.rejects(write.mutate({ kind: "create", name: "mail.example" }), { status: 0 })
  body = domain
  await write.mutate({ kind: "create", name: "Mail.Example." })
  assert.deepEqual(JSON.parse(fetch.mock.calls.at(-1).arguments[1].body), { name: domain.name })
})

test("offline domain deletion is not queued and a late failure cannot refresh a new session", async (t) => {
  const client = new QueryClient()
  const previous = onlineManager.isOnline()
  t.after(() => {
    onlineManager.setOnline(previous)
    client.clear()
  })
  const domain = { id: "a", name: "mail.example", status: "disabled", dnsStatus: "ok", dkimSelector: "mail", createdAt: "2026-03-01T00:00:00Z" }
  const key = ["admin", "domains"]
  client.setQueryData(key, { items: [domain] })
  let rejectRequest
  const { fetch } = mockRequest(t, (path) => {
    if (path === "/api/admin/domains") return Response.json({ items: [domain] })
    if (!onlineManager.isOnline()) throw new TypeError("offline")
    return new Promise((_, reject) => { rejectRequest = reject })
  })
  const writer = new MutationObserver(client, domainWriteOptions(client))
  onlineManager.setOnline(false)
  await assert.rejects(writer.mutate({ kind: "delete", domain }), /网络请求失败/)
  onlineManager.setOnline(true)
  await client.resumePausedMutations()
  assert.deepEqual(fetch.mock.calls.map(({ arguments: [, init] }) => init.method || "GET"), ["GET", "DELETE"])
  client.setQueryData(key, { items: [domain] })
  const pending = assert.rejects(writer.mutate({ kind: "delete", domain }))
  await new Promise(setImmediate)
  startAuthSession(client)
  client.setQueryData(key, { items: [] })
  rejectRequest(new TypeError("offline"))
  await pending
  assert.equal(client.getQueryState(key).isInvalidated, false)
})

test("queue filters preserve explicit false and cannot turn task IDs into extra parameters", async (t) => {
  const paths = []
  mockRequest(t, (path) => {
    paths.push(new URL(path, "https://example.org"))
    return Response.json({ items: [], totalCount: 0, truncated: true })
  })
  const data = await adminApi.adminDeliveryQueue({
    queueId: "  test#1&status=delivered  ",
    hasSmtpRejections: false,
    queueType: "send",
    deliveryState: "backoff",
    status: "all",
    page: 1,
  })
  assert.equal(data.truncated, true)
  assert.equal(paths[0].pathname, "/api/admin/delivery-queue")
  assert.deepEqual(Object.fromEntries(paths[0].searchParams), {
    queueId: "test#1&status=delivered", hasSmtpRejections: "false", queueType: "send",
    deliveryState: "backoff", page: "1",
  })
  await adminApi.adminDeliveryQueue({ queueId: " ", queueType: "all", retryState: "terminal" })
  assert.equal(paths[1].search, "?retryState=terminal")
})

test("token write receipts must confirm the requested grants, expiry and enabled state", async (t) => {
  const item = {
    id: "one",
    name: "Integration",
    scopes: ["messages:send", "messages:read"],
    disabled: false,
    revoked: false,
    lastUsedAt: undefined,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
    expiresAt: "2099-01-01T00:00:00Z",
  }
  let body
  mockRequest(t, () => Response.json(body))
  const request = {
    name: item.name,
    expiresAt: "2099-01-01T08:00:00+08:00",
    scopes: ["messages:read", "messages:send"],
  }
  for (const change of [
    { scopes: ["*"] },
    { scopes: null },
    { scopes: ["messages:read"] },
    { disabled: true },
    { expiresAt: "2099-01-02T00:00:00Z" },
    { expiresAt: undefined },
    { name: "Other" },
  ]) {
    body = { ...item, ...change }
    await assert.rejects(api.updateApiToken(item.id, { ...request, disabled: false }), { status: 0 })
    body = { item: body, token: "one-time" }
    await assert.rejects(api.createApiToken(request), { status: 0 })
  }
  body = item
  await assert.rejects(api.updateApiToken(item.id, { disabled: true }), { status: 0 })
  assert.deepEqual(await api.updateApiToken(item.id, request), item)
  body = { item, token: "one-time" }
  assert.deepEqual(await api.createApiToken(request), body)
})

test("queue writes require explicit confirmation for both retry and cancellation", async (t) => {
  let receipt
  const { fetch } = mockRequest(t, () =>
    receipt === undefined ? new Response(null, { status: 204 }) : Response.json(receipt)
  )
  for (const write of [adminApi.retryAdminDeliveryQueue, adminApi.cancelAdminDeliveryQueue]) {
    for (receipt of [undefined, null, {}, { ok: false }, { ok: "true" }]) {
      await assert.rejects(write("send", "job+1"), { name: "ApiError", status: 0 })
    }
    receipt = { ok: true }
    assert.deepEqual(await write("send", "job+1"), receipt)
    const [path, init] = fetch.mock.calls.at(-1).arguments
    const retry = write === adminApi.retryAdminDeliveryQueue
    assert.equal(path, "/api/admin/delivery-queue/send/job%2B1" + (retry ? "/retry" : ""))
    assert.equal(init.method, retry ? "POST" : "DELETE")
  }
})

test("profile receipts must match the account, saved name and explicit image preference", async (t) => {
  let result
  mockRequest(t, () => Response.json(result))
  const invalid = { name: "ApiError", status: 0 }
  for (const showRemoteImages of [false, true]) {
    for (const value of [undefined, null, !showRemoteImages, String(showRemoteImages)]) {
      result = { preferences: { showRemoteImages: value } }
      await assert.rejects(api.updatePreferences({ showRemoteImages }), invalid)
    }
    result = { preferences: { showRemoteImages, extra: true } }
    assert.deepEqual(await api.updatePreferences({ showRemoteImages }), {
      preferences: { showRemoteImages },
    })
  }
  const save = () => api.updateProfile("me", { displayName: "  Alice  " })
  for (const user of [
    null,
    {},
    { id: "other", displayName: "Alice" },
    { id: "me", displayName: "Bob" },
  ]) {
    result = { user }
    await assert.rejects(save(), invalid)
  }
  result = { user: { id: "me", displayName: "Alice" } }
  assert.deepEqual(await save(), result)
})

test("cleanup never falls back to a default mailbox and requires a confirmed count", async (t) => {
  let reply
  const { fetch } = mockRequest(t, () => Response.json(reply))
  const target = "empty-trash"
  for (const mailboxId of ["", " ", " box ", undefined]) {
    await assert.rejects(api.cleanupMail({ mailboxId, target }), { status: 400 })
  }
  assert.equal(fetch.mock.callCount(), 0)
  const payload = { mailboxId: "box", target }
  for (reply of [
    null,
    {},
    { ok: false, affected: 0 },
    { ok: true },
    { ok: true, affected: -1 },
    { ok: true, affected: 1.5 },
    { ok: true, affected: "5" },
  ]) {
    await assert.rejects(api.cleanupMail(payload), { status: 0 })
  }
  for (const affected of [0, 42]) {
    reply = { ok: true, affected }
    assert.deepEqual(await api.cleanupMail(payload), reply)
    assert.deepEqual(JSON.parse(fetch.mock.calls.at(-1).arguments[1].body), payload)
  }
})

test("external account removal requires a concrete target and a positive receipt", async (t) => {
  let receipt
  const { fetch } = mockRequest(t, () =>
    receipt === undefined ? new Response(null, { status: 204 }) : Response.json(receipt)
  )
  for (const id of [" ", ".", ".."]) {
    await assert.rejects(api.deleteExternalImapAccount(id), { status: 400 })
  }
  assert.equal(fetch.mock.callCount(), 0)
  for (receipt of [undefined, { ok: false }, { ok: "true" }]) {
    await assert.rejects(api.deleteExternalImapAccount("external"), { status: 0 })
  }
  receipt = { ok: true }
  assert.deepEqual(await api.deleteExternalImapAccount("external"), receipt)
  const [path, init] = fetch.mock.calls.at(-1).arguments
  assert.equal(path, "/api/me/external-imap-accounts/external")
  assert.equal(init.method, "DELETE")
})

test("auth endpoints distinguish an authenticated user from a password-stage challenge", async (t) => {
  let body
  mockRequest(t, () =>
    body === undefined ? new Response(null, { status: 204 }) : Response.json(body)
  )
  const challenge = { twoFactorRequired: true, challengeToken: "test-challenge" }
  const done = { user: { id: "user" } }
  const invalid = { name: "ApiError", status: 0 }
  const complete = [
    () => api.login({ challengeToken: challenge.challengeToken, twoFactorCode: "000000" }),
    () => api.register({}),
    () => api.linuxDoTwoFactor("000000"),
    () => api.linuxDoRegister({}),
  ]
  for (const submit of [() => api.login({}), ...complete]) {
    for (body of [
      undefined,
      null,
      {},
      { user: { id: " " } },
      { user: { id: 1 } },
      { user: { id: "user", disabled: true } },
      { ...done, ...challenge },
      { ...done, twoFactorRequired: "false" },
      { ...done, challengeToken: "unexpected" },
    ]) {
      await assert.rejects(submit(), invalid)
    }
    body = done
    assert.deepEqual(await submit(), done)
  }
  for (const challengeToken of [" ", null, 7]) {
    body = { twoFactorRequired: true, challengeToken }
    await assert.rejects(api.login({}), invalid)
  }
  body = challenge
  assert.deepEqual(await api.login({}), challenge)
  for (const submit of complete) await assert.rejects(submit(), invalid)
})

test("backup configuration and destructive actions require explicit confirmation", async (t) => {
  let result
  mockRequest(t, () =>
    result === undefined ? new Response(null, { status: 204 }) : Response.json(result)
  )
  const payload = { revision: "one" }
  for (const save of [
    () => backupApi.updateBackupRetention("primary", payload),
    () => backupApi.saveBackupDriveClientConfiguration(payload),
    () => backupApi.saveBackupEncryptionConfiguration(payload),
    () => backupApi.updateBackupSchedule("primary", payload),
    () => backupApi.createBackupDestination(payload),
    () => backupApi.updateBackupDestination("primary", payload),
    () => backupApi.deleteBackupDestination("primary", "one"),
    () => backupApi.cancelBackupUpload("job"),
    () => backupApi.deleteBackupUpload("job"),
  ]) {
    for (result of [undefined, null, { ok: false }, { ok: 1 }]) {
      await assert.rejects(save(), { name: "ApiError", status: 0 })
    }
    result = { ok: true }
    assert.deepEqual(await save(), result)
  }
})

test("IMAP saves verify the normalized connection and mailbox before acknowledging a write", async (t) => {
  const payload = {
    mailboxId: "box",
    name: "Work   mail ",
    host: " IMAP.example.org ",
    username: " work@example.org ",
    port: 993,
    tlsMode: "tls",
    storageMode: "local",
    syncReadState: false,
    enabled: true,
  }
  const saved = {
    ...payload,
    id: "account",
    authMode: "password",
    name: "Work mail",
    host: "imap.example.org",
    username: "work@example.org",
  }
  let receipt
  const { fetch } = mockRequest(t, () =>
    receipt === undefined ? new Response(null, { status: 204 }) : Response.json(receipt)
  )
  for (const id of [undefined, "", ".", ".."]) {
    await assert.rejects(api.updateExternalImapAccount(id, payload), { status: 400 })
  }
  assert.equal(fetch.mock.callCount(), 0)
  for (receipt of [
    undefined,
    { ...saved, id: " " },
    { ...saved, name: "Old" },
    { ...saved, host: "other.example.org" },
    { ...saved, mailboxId: "other" },
    { ...saved, username: "other@example.org" },
    { ...saved, storageMode: "remote" },
    { ...saved, syncReadState: true },
    { ...saved, enabled: false },
  ]) {
    await assert.rejects(api.createExternalImapAccount(payload), { status: 0 })
    await assert.rejects(api.updateExternalImapAccount(saved.id, payload), { status: 0 })
  }
  receipt = saved
  await assert.rejects(api.updateExternalImapAccount("other", payload), { status: 0 })
  assert.deepEqual(await api.createExternalImapAccount(payload), saved)
  receipt = { ...saved, name: payload.username, authMode: "oauth2" }
  assert.deepEqual(await api.updateExternalImapAccount(saved.id, { ...payload, name: "" }), receipt)
})

test("IMAP test and sync acknowledge only successful results for the requested account", async (t) => {
  let receipt
  mockRequest(t, () => Response.json(receipt))
  for (receipt of [null, { ok: false, folders: 1 }, { ok: true }, { ok: true, folders: -1 }]) {
    await assert.rejects(api.testExternalImapAccount("a"), { status: 0 })
  }
  receipt = { ok: true, folders: 0 }
  assert.deepEqual(await api.testExternalImapAccount("a"), receipt)
  const run = { id: "run", accountId: "a", status: "ok", imported: 1, skipped: 0, failed: 0 }
  for (receipt of [
    null,
    { ...run, accountId: "b" },
    { ...run, status: "partial" },
    { ...run, failed: 1 },
    { ...run, imported: 0.5 },
    { ...run, skipped: -1 },
  ]) {
    await assert.rejects(api.syncExternalImapAccount("a"), { status: 0 })
  }
  receipt = run
  assert.deepEqual(await api.syncExternalImapAccount("a"), run)
})

test("mail template writes require a revision and a matching new server version", async (t) => {
  const original = {
    key: "welcome",
    name: "Welcome",
    subject: "Hi",
    bodyText: "Hello",
    bodyHtml: "<p>Hello</p>",
    updatedAt: null,
    revision: "v1",
    customized: false,
  }
  const { key, revision, subject, bodyText, bodyHtml } = original
  const change = { revision, subject, bodyText, bodyHtml }
  let response
  const { fetch } = mockRequest(t, () =>
    response === undefined ? new Response(null, { status: 204 }) : Response.json(response)
  )
  for (const invalid of [undefined, "", " "]) {
    await assert.rejects(adminApi.updateMailTemplate(key, { ...change, revision: invalid }), {
      status: 409,
    })
    await assert.rejects(adminApi.resetMailTemplate(key, invalid), { status: 409 })
  }
  assert.equal(fetch.mock.callCount(), 0)
  response = { items: [original] }
  assert.deepEqual(await adminApi.mailTemplates(), response)
  for (response of [
    {},
    { items: [original, original] },
    { items: [{ ...original, revision: null }] },
  ]) {
    await assert.rejects(adminApi.mailTemplates(), { status: 0 })
  }
  const result = { ...original, revision: "v2", updatedAt: "2026-01-02T00:00:00Z" }
  for (response of [
    undefined,
    original,
    { ...result, key: "other" },
    { ...result, bodyHtml: null },
    { ...result, revision: "" },
  ]) {
    await assert.rejects(adminApi.updateMailTemplate(key, change), { status: 0 })
    await assert.rejects(adminApi.resetMailTemplate(key, revision), { status: 0 })
  }
  response = { ...result, customized: true }
  await assert.rejects(adminApi.resetMailTemplate(key, revision), { status: 0 })
  assert.deepEqual(await adminApi.updateMailTemplate(key, change), response)
  assert.deepEqual(JSON.parse(fetch.mock.calls.at(-1).arguments[1].body), change)
  response = result
  assert.deepEqual(await adminApi.resetMailTemplate(key, revision), result)
  assert.deepEqual(JSON.parse(fetch.mock.calls.at(-1).arguments[1].body), { revision })
})

test("invite cursor pages reject ambiguous boundaries and duplicate rows", async (t) => {
  const row = {
    id: "row",
    revision: "initial",
    code: "TEST-ROW",
    maxUses: 2,
    usedCount: 0,
    remainingUses: 2,
    permissionGroupIds: [],
    permissionGroups: [],
  }
  let page
  mockRequest(t, () => Response.json(page))
  for (page of [
    { items: [row], hasMore: true },
    { items: [row], hasMore: false, nextCursor: "other" },
    { items: [row], hasMore: true, nextCursor: "same" },
    { items: [row], hasMore: true, nextCursor: " " },
    { items: [], hasMore: true, nextCursor: "other" },
  ]) {
    await assert.rejects(adminApi.registrationInvites("same", 1), { status: 0 })
  }
  page = { items: [row, row], hasMore: false }
  await assert.rejects(adminApi.registrationInvites("", 2), { status: 0 })
})

test("signature writes require a matching receipt before clearing edits or reporting success", async (t) => {
  const payload = { name: "\u0085Work  ", content: "  A\r\nB\t", mailboxId: "", isDefault: false }
  const saved = {
    ...payload,
    id: "sig1",
    name: "Work",
    content: "A\r\nB",
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  }
  let response
  mockRequest(t, () => response)
  const invalid = { name: "ApiError", status: 0 }
  for (const write of [
    () => api.createSignature(payload),
    () => api.updateSignature(saved.id, payload),
    () => api.setDefaultSignature(saved.id),
    () => api.deleteSignature(saved.id),
  ]) {
    for (response of [
      new Response(null, { status: 204 }),
      Response.json({ ok: false }),
      Response.json(null),
    ]) {
      await assert.rejects(write(), invalid)
    }
  }
  for (const change of [
    { name: "Home" },
    { mailboxId: "box" },
    { content: "Old" },
    { isDefault: true },
  ]) {
    response = Response.json({ ...saved, ...change })
    await assert.rejects(api.createSignature(payload), invalid)
  }
  response = Response.json(saved, { status: 201 })
  assert.deepEqual(await api.createSignature(payload), saved)
  response = Response.json(saved)
  await assert.rejects(api.updateSignature("other", { name: "Work" }), invalid)
  response = Response.json(saved)
  await assert.rejects(api.updateSignature(saved.id, { isDefault: true }), invalid)
  response = Response.json(saved)
  assert.deepEqual(await api.updateSignature(saved.id, { mailboxId: "", isDefault: false }), saved)
  response = Response.json(saved)
  await assert.rejects(api.setDefaultSignature(saved.id), invalid)
  response = Response.json({ ...saved, isDefault: true })
  assert.equal((await api.setDefaultSignature(saved.id)).isDefault, true)
  response = Response.json({ ok: true })
  assert.deepEqual(await api.deleteSignature(saved.id), { ok: true })
})

test("signature reads reject ambiguous lists and accept only a mailbox default or global fallback", async (t) => {
  const item = {
    id: "sig1",
    name: "Work",
    content: "Hello",
    mailboxId: "box",
    isDefault: true,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  }
  let body
  mockRequest(t, () => Response.json(body))
  for (body of [
    {},
    { items: [null] },
    { items: [{ ...item, content: 1 }] },
    { items: [item, item] },
  ]) {
    await assert.rejects(api.signatures(), { status: 0 })
  }
  body = { items: [item] }
  assert.deepEqual(await api.signatures(), body)
  for (body of [
    {},
    { signature: { ...item, mailboxId: "other" } },
    { signature: { ...item, isDefault: false } },
  ]) {
    await assert.rejects(api.defaultSignature("box"), { status: 0 })
  }
  for (const signature of [null, item, { ...item, mailboxId: "" }]) {
    body = { signature }
    assert.deepEqual(await api.defaultSignature("box"), body)
  }
})

const pendingForward = {
  id: "forward-1",
  email: "O'Brien+work@example.org",
  createdAt: "2026-03-02T03:04:05Z",
  verified: false,
  expiresAt: "2026-03-02T03:14:05Z",
}
const verifiedForward = {
  ...pendingForward,
  expiresAt: undefined,
  verified: true,
  verifiedAt: "2026-03-02T03:05:05Z",
}

test("forwarding receipts match the exact recipient and verification state before reporting success", async (t) => {
  let response
  mockRequest(t, () => response)
  const send = () => api.requestForwardAddressVerification(" O'Brien+work@EXAMPLE.ORG ")
  const verify = () => api.verifyForwardAddress(pendingForward.id, "000000", pendingForward.email)
  const remove = () => api.deleteForwardAddress(pendingForward.id)
  const invalid = { name: "ApiError", status: 0 }
  for (const write of [send, verify, remove]) {
    response = new Response(null, { status: 204 })
    await assert.rejects(write(), invalid)
    response = Response.json({ ok: false })
    await assert.rejects(write(), invalid)
  }
  for (const email of ["obrien+work@example.org", "o'Brien+work@example.org"]) {
    response = Response.json({ ...verifiedForward, email })
    await assert.rejects(send(), invalid)
    response = Response.json({ ...verifiedForward, email })
    await assert.rejects(verify(), invalid)
  }
  for (const item of [pendingForward, { ...verifiedForward, id: "other" }]) {
    response = Response.json(item)
    await assert.rejects(verify(), invalid)
  }
  for (const item of [pendingForward, verifiedForward]) {
    response = Response.json(item)
    assert.equal((await send()).verified, item.verified)
  }
  response = Response.json(verifiedForward)
  assert.equal((await verify()).verified, true)
  response = Response.json({ ok: true })
  assert.deepEqual(await remove(), { ok: true })
})

test("forwarding directory rejects ambiguous or malformed recipients and caches only public fields", async (t) => {
  let body
  mockRequest(t, () => Response.json(body))
  for (body of [
    null,
    {},
    { items: [null] },
    { items: [pendingForward, verifiedForward] },
    { items: [pendingForward, { ...verifiedForward, id: "other" }] },
    { items: [{ ...pendingForward, verified: "false" }] },
    { items: [{ ...pendingForward, email: "" }] },
    { items: [{ ...pendingForward, expiresAt: "invalid" }] },
    { items: [{ ...pendingForward, verifiedAt: pendingForward.createdAt }] },
  ]) {
    await assert.rejects(api.forwardAddresses(), { status: 0 })
  }
  body = { items: [{ ...pendingForward, unexpected: true }] }
  assert.deepEqual(await api.forwardAddresses(), { items: [pendingForward] })
})

test("rule receipts must preserve nested matching logic, label identity and exact delivery targets", async (t) => {
  const payload = {
    mailboxId: "box",
    name: "Routing",
    enabled: true,
    stopProcessing: true,
    applyToExisting: false,
    matchMode: "all",
    conditions: [
      { field: "from", value: " example.org " },
      { matchMode: "any", conditions: [{ field: "all" }, { field: "subject", operator: "equals", value: "notice" }] },
    ],
    actions: [
      { type: "forward", value: "O'Brien@EXAMPLE.ORG" },
      { type: "label", labelId: "tag", value: " Work " },
      { type: "move", value: " Archive " },
    ],
  }
  const saved = {
    ...payload,
    id: "rule",
    conditions: [
      { field: "from", operator: "contains", value: "example.org" },
      { matchMode: "any", conditions: [{ field: "all", operator: "equals", value: "true" }, { field: "subject", operator: "equals", value: "notice" }] },
    ],
    actions: [
      { type: "forward", value: "O'Brien@example.org" },
      { type: "label", labelId: "tag", value: "Work" },
      { type: "move", value: "Archive" },
    ],
  }
  let reply = saved
  mockRequest(t, () => Response.json(reply))
  assert.deepEqual(await api.createRule(payload), saved)
  for (const alter of [
    (r) => (r.conditions[0] = null),
    (r) => (r.conditions[0].field = "all"),
    (r) => (r.conditions[0].conditions = [r.conditions[1]]),
    (r) => (r.conditions[1].matchMode = "all"),
    (r) => (r.conditions[1].conditions[1].operator = "not-equals"),
    (r) => (r.conditions[1].conditions[1].value = "other"),
    (r) => (r.actions[0].value = "obrien@example.org"),
    (r) => (r.actions[1].labelId = "other"),
    (r) => (r.actions[2].value = "Trash"),
  ]) {
    reply = structuredClone(saved)
    alter(reply)
    await assert.rejects(api.createRule(payload), { status: 0 })
  }
  reply = { ...saved, mailboxId: "", actions: [{ type: "label", value: "Work" }] }
  assert.deepEqual(await api.createRule({ ...payload, mailboxId: "", actions: [payload.actions[1]] }), reply)
})

test("admin user changes verify the exact target, submitted fields and effective group fallback", async (t) => {
  const user = {
    id: "account",
    email: "new@example.org",
    displayName: "Name",
    role: "user",
    disabled: false,
    permissionGroupIds: ["a", "b"],
  }
  const create = {
    email: "NEW@example.org",
    displayName: " Name ",
    role: "user",
    disabled: false,
    permissionGroupIds: ["b", "a"],
  }
  let body = user
  mockRequest(t, () => Response.json(body))
  assert.deepEqual(await adminApi.createUser(create), user)
  assert.deepEqual(await adminApi.updateUser(user.id, { disabled: false }), user)
  for (const change of [
    { email: "other@example.org" },
    { displayName: "Other" },
    { role: "admin" },
    { disabled: true },
    { permissionGroupIds: ["a", "a"] },
  ]) {
    body = { ...user, ...change }
    await assert.rejects(adminApi.createUser(create), { status: 0 })
  }
  body = { ...user, id: "other" }
  await assert.rejects(adminApi.updateUser(user.id, { disabled: false }), { status: 0 })
  body = user
  for (const patch of [{ role: "admin" }, { disabled: true }, { displayName: "New" }, { permissionGroupIds: [] }]) {
    await assert.rejects(adminApi.updateUser(user.id, patch), { status: 0 })
  }
  body = { ...user, permissionGroupIds: ["pg_regular_user"] }
  assert.deepEqual(await adminApi.updateUser(user.id, { permissionGroupIds: [] }), body)
  body = { ...user, role: "admin", permissionGroupIds: ["pg_super_admin"] }
  assert.deepEqual(await adminApi.updateUser(user.id, { role: "admin" }), body)
  await assert.rejects(adminApi.updateUser(user.id, { permissionGroupIds: ["a"] }), { status: 0 })
})

test("admin account deletion and resets require positive acknowledgement", async (t) => {
  let response
  mockRequest(t, () => response)
  for (const write of [
    () => adminApi.deleteUser("account"),
    () => adminApi.resetUserPassword("account", "", ""),
    () => adminApi.resetUserTwoFactor("account", ""),
  ]) {
    for (response of [new Response(null, { status: 204 }), Response.json({ ok: false }), Response.json({ ok: 1 })]) {
      await assert.rejects(write(), { status: 0 })
    }
    response = Response.json({ ok: true })
    assert.deepEqual(await write(), { ok: true })
  }
})

test("contacts require a complete unambiguous directory and return only contact fields", async (t) => {
  const row = {
    id: "ctc1",
    name: "Ada",
    email: "ada@example.org",
    note: "",
    createdAt: "2026-01-02T03:04:05Z",
  }
  let body
  mockRequest(t, () => Response.json(body))
  for (body of [
    null,
    { items: null },
    { items: [null] },
    { items: [{ ...row, id: " " }] },
    { items: [{ ...row, name: {} }] },
    { items: [{ ...row, note: null }] },
    { items: [{ ...row, createdAt: "invalid" }] },
    { items: [{ ...row, email: "ada@example.org,b@example.org" }] },
    { items: [row, { ...row, email: "b@example.org" }] },
    { items: [row, { ...row, id: "other", email: "ADA@example.org" }] },
    { items: [row], nextCursor: "more" },
    { items: [row], totalCount: 2 },
  ]) {
    await assert.rejects(api.contacts(), { name: "ApiError", status: 0 })
  }
  body = { items: [] }
  assert.deepEqual(await api.contacts(), body)
  body = { items: [{ ...row, deletedId: "other" }] }
  assert.deepEqual(await api.contacts(), { items: [row] })
})

test("contact receipts match the reviewed ID and the server's normalized upsert fields", async (t) => {
  const draft = { email: " Ada@Example.org ", name: "\u0085 Ada ", note: " A\nB\t" }
  const saved = {
    id: "ctc1",
    name: "Ada",
    email: "ada@example.org",
    note: "A\nB",
    createdAt: "2026-01-02T03:04:05Z",
  }
  let body
  const { fetch } = mockRequest(t, () => Response.json(body))
  const invalid = { name: "ApiError", status: 0 }
  for (body of [
    null,
    { ...saved, id: "other" },
    { ...saved, name: "Other" },
    { ...saved, note: "old" },
    { ...saved, email: "other@example.org" },
  ]) {
    await assert.rejects(api.createContact(draft, saved.id), invalid)
  }
  body = { ...saved, deletedId: "other" }
  assert.deepEqual(await api.createContact(draft, saved.id), saved)
  assert.deepEqual(JSON.parse(fetch.mock.calls.at(-1).arguments[1].body), draft)
  body = { ...saved, name: saved.email }
  assert.deepEqual(await api.createContact({ ...draft, name: "  " }), body)
  for (body of [null, {}, { ok: false }, { ok: 1 }]) {
    await assert.rejects(api.deleteContact(saved.id), invalid)
  }
  body = { ok: true }
  assert.deepEqual(await api.deleteContact("ctc/1?x"), body)
  assert.equal(fetch.mock.calls.at(-1).arguments[0], "/api/me/contacts/ctc%2F1%3Fx")
})

const groupLimits = {
  maxAttachmentMb: 25,
  smtpDailyLimit: 200,
  smtpMinuteLimit: 20,
  imapMinuteLimit: 200,
  pop3MinuteLimit: 150,
  maxMailboxes: 0,
  maxMailboxesPerDay: 1,
}
const team = {
  id: "team",
  name: "Team",
  description: "Inbox",
  system: false,
  userCount: 0,
  permissions: ["mail.access", "mail.messages.read"],
  limits: groupLimits,
}

test("permission group reads reject ambiguous grants and partial quotas", async (t) => {
  const catalog = team.permissions.map((key) => ({ key, category: "Mail", label: key, description: "" }))
  let body = { items: [team], catalog }
  mockRequest(t, () => Response.json(body))
  assert.deepEqual(await adminApi.permissionGroups(), body)
  for (const items of [
    [team, team],
    [{ ...team, permissions: null }],
    [{ ...team, permissions: ["mail.access", "mail.access"] }],
    [{ ...team, permissions: ["missing"] }],
    [{ ...team, limits: { maxMailboxes: 0 } }],
    [{ ...team, userCount: -1 }],
    [{ ...team, id: "pg_regular_user" }],
  ]) {
    body = { items, catalog }
    await assert.rejects(adminApi.permissionGroups(), { status: 0 })
  }
  body = { items: [team], catalog: [...catalog, catalog[0]] }
  await assert.rejects(adminApi.permissionGroups(), { status: 0 })
  body = groupLimits
  assert.deepEqual(await adminApi.defaultPermissionLimits(), groupLimits)
  body = { ...groupLimits, smtpDailyLimit: null }
  await assert.rejects(adminApi.defaultPermissionLimits(), { status: 0 })
})

test("group receipts match normalized text, exact grants and explicit unlimited quotas", async (t) => {
  const input = {
    name: " Team ", description: " Inbox ", permissions: [...team.permissions].reverse(), limits: groupLimits,
  }
  let body = team
  const { fetch } = mockRequest(t, () => Response.json(body))
  assert.deepEqual(await adminApi.createPermissionGroup(input), team)
  assert.deepEqual(await adminApi.updatePermissionGroup(team.id, input), team)
  body = { ...team, permissions: [] }
  assert.deepEqual(await adminApi.updatePermissionGroup(team.id, { ...input, permissions: [] }), body)
  for (const change of [
    { id: "other" }, { name: "Other" }, { description: "Changed" }, { permissions: [] },
    { permissions: ["mail.access", "mail.access"] },
    { permissions: ["mail.access", "mail.messages.send"] },
    { limits: { ...groupLimits, maxMailboxes: 1 } },
    { limits: { ...groupLimits, smtpMinuteLimit: 0 } },
  ]) {
    body = { ...team, ...change }
    await assert.rejects(adminApi.updatePermissionGroup(team.id, input), { status: 0 })
  }
  body = { ...team, system: true }
  await assert.rejects(adminApi.createPermissionGroup(input), { status: 0 })
  body = { ok: false }
  await assert.rejects(adminApi.deletePermissionGroup(team.id), { status: 0 })
  body = { ok: true }
  await adminApi.deletePermissionGroup("a/b")
  assert.equal(fetch.mock.calls.at(-1).arguments[0], "/api/admin/permission-groups/a%2Fb")
  const count = fetch.mock.callCount()
  await assert.rejects(adminApi.deletePermissionGroup(".."), { status: 400 })
  await assert.rejects(adminApi.updatePermissionGroup("", input), { status: 400 })
  assert.equal(fetch.mock.callCount(), count)
})

test("mailbox transfer requires all four valid counts, including explicit zeroes", async (t) => {
  const counts = { importedMessages: 0, externalAccounts: 1, scheduledSends: 2, activeShares: 3 }
  let body = counts
  const { fetch } = mockRequest(t, () => Response.json(body))
  assert.deepEqual(await adminApi.mailboxTransferImpact("mail/box"), counts)
  assert.equal(fetch.mock.calls[0].arguments[0], "/api/admin/mailboxes/mail%2Fbox/transfer-impact")
  for (const key of Object.keys(counts)) {
    for (const value of [undefined, null, "0", -1, 0.5, Number.MAX_SAFE_INTEGER + 1]) {
      body = { ...counts, [key]: value }
      await assert.rejects(adminApi.mailboxTransferImpact("box"), { status: 0 })
    }
  }
})

test("admin mailbox writes confirm ownership, quota, address, status and deletion", async (t) => {
  const input = { domainId: "domain", userId: "owner", localPart: " Team ", displayName: " Inbox ", quotaMb: 0 }
  const row = { ...input, id: "box", localPart: "team", address: "team@example.org", displayName: "Inbox", status: "active" }
  let body = row
  const { fetch } = mockRequest(t, () => Response.json(body))
  assert.deepEqual(await adminApi.createMailbox(input), row)
  assert.deepEqual(await adminApi.updateMailbox(row.id, { quotaMb: 0 }), row)
  for (const change of [{ userId: "other" }, { quotaMb: 1024 }, { status: "disabled" }, { displayName: "Other" }]) {
    await assert.rejects(adminApi.updateMailbox(row.id, change), { status: 0 })
    body = { ...row, ...change }
    await assert.rejects(adminApi.createMailbox(input), { status: 0 })
    body = row
  }
  await assert.rejects(adminApi.updateMailbox("other", {}), { status: 0 })
  await assert.rejects(adminApi.createMailbox({ ...input, domainId: "another" }), { status: 0 })
  await assert.rejects(adminApi.createMailbox({ ...input, localPart: "another" }), { status: 0 })
  body = { items: [row] }
  assert.deepEqual(await adminApi.mailboxes(), body)
  for (const items of [[row, row], [{ ...row, userId: "" }], [{ ...row, address: "another@example.org" }]]) {
    body = { items }
    await assert.rejects(adminApi.mailboxes(), { status: 0 })
  }
  body = { ok: false }
  await assert.rejects(adminApi.deleteMailbox(row.id), { status: 0 })
  body = { ok: true }
  assert.deepEqual(await adminApi.deleteMailbox(row.id), body)
  const count = fetch.mock.callCount()
  await assert.rejects(adminApi.deleteMailbox(".."), { status: 400 })
  await assert.rejects(adminApi.mailboxTransferImpact(""), { status: 400 })
  assert.equal(fetch.mock.callCount(), count)
})

test("queue pages bind actionable rows to the requested page, filters and task identity", async (t) => {
  const row = {
    id: "job", queueType: "send", status: "failed", attemptCount: 1, maxAttempts: 3,
    createdAt: "2026-01-01T00:00:00Z", updatedAt: "2026-01-01T01:00:00Z",
    cancelable: true, retryable: true, payloadAvailable: true, inFlight: false,
  }
  const page = { items: [row], page: 1, limit: 50, hasMore: false, totalCount: 1 }
  let reply
  mockRequest(t, () => Response.json(reply))
  const read = () => adminApi.adminDeliveryQueue({ queueId: " job ", queueType: "send", status: "failed" })
  for (reply of [
    null, {}, { ...page, items: [null] }, { ...page, page: 2 }, { ...page, limit: 1 },
    { ...page, hasMore: "false" }, { ...page, totalCount: -1 }, { ...page, items: [row, row] },
    ...[
      { id: "different" }, { queueType: "telegram" }, { status: "pending" }, { attemptCount: -1 },
      { updatedAt: null }, { lastError: {} }, { retryable: 1 }, { cancelable: "true" },
      { inFlight: true }, { retryBlockedReason: "outcome_unknown" }, { payloadAvailable: false },
    ].map((patch) => ({ ...page, items: [{ ...row, ...patch }] })),
  ]) await assert.rejects(read(), { status: 0 })
  reply = page
  assert.deepEqual(await read(), page)
  reply = { ...page, totalCount: 2, items: [row, { ...row, queueType: "webhook" }] }
  assert.deepEqual(await adminApi.adminDeliveryQueue({ queueId: "job" }), reply)
  // The count and page reads can race a worker. A changed count is not an identity mismatch.
  reply = { ...page, totalCount: 0 }
  assert.deepEqual(await read(), reply)
})

test("alias receipts preserve the selected domain, source and ordered list of destinations", async (t) => {
  const row = {
    id: "alias", domainId: "domain", source: "sales@example.org",
    destination: "a@example.org,b+team@example.org", enabled: true,
  }
  const input = { domainId: row.domainId, source: " Sales ", destination: " A@example.org, B+Team@EXAMPLE.ORG ", enabled: true }
  let body = row
  mockRequest(t, () => Response.json(body))
  assert.deepEqual(await adminApi.createAlias(input), row)
  assert.deepEqual(await adminApi.createAlias({ ...input, source: "SALES@example.org" }), row)
  for (const change of [
    { domainId: "other" }, { source: "s@example.org" }, { destination: "a@example.org" },
    { destination: "b+team@example.org,a@example.org" }, { enabled: false },
  ]) {
    body = { ...row, ...change }
    await assert.rejects(adminApi.createAlias(input), { status: 0 })
  }
  body = { ...row, source: "invalid", destination: "", enabled: false }
  assert.deepEqual(await adminApi.updateAlias(row.id, { enabled: false }), body)
  await assert.rejects(adminApi.updateAlias("other", { enabled: false }), { status: 0 })
  await assert.rejects(adminApi.updateAlias(row.id, { enabled: true }), { status: 0 })
  body = { items: [body] }
  assert.deepEqual(await adminApi.aliases(), body)
  body = { items: [row, row] }
  await assert.rejects(adminApi.aliases(), { status: 0 })
  body = { ok: false }
  await assert.rejects(adminApi.deleteAlias(row.id), { status: 0 })
  body = { ok: true }
  assert.deepEqual(await adminApi.deleteAlias(row.id), body)
})

test("notification pages preserve legacy reads and encode unread cursors with cancellation", async (t) => {
  const item = {
    id: "notice-1",
    type: "mailbox_share_created",
    title: "Share",
    body: "New share",
    createdAt: "2026-03-01T00:00:00Z",
    data: {},
  }
  let response = { items: [item] }
  const { fetch } = mockRequest(t, async () => Response.json(response))
  assert.deepEqual(await api.notifications(), response)
  assert.equal(fetch.mock.calls[0].arguments[0], "/api/me/notifications")
  const options = { unread: true, limit: 5, cursor: "next+/=" }
  response = { items: [item], nextCursor: "after", unreadCount: 12 }
  assert.deepEqual(await api.notifications(options), response)
  const url = new URL(fetch.mock.calls[1].arguments[0], "https://example.org")
  assert.deepEqual(Object.fromEntries(url.searchParams), {
    unread: "true",
    limit: "5",
    cursor: "next+/=",
  })
  await assert.rejects(api.notifications({ ...options, signal: AbortSignal.abort() }), {
    name: "AbortError",
  })
  assert.equal(fetch.mock.callCount(), 2)
  for (const bad of [
    null,
    { items: [item, item] },
    { items: [{ ...item, id: "bad/id" }] },
    { items: [{ ...item, title: 1 }] },
    { items: [item], unreadCount: 0 },
    { items: [], unreadCount: -1 },
    { items: [item], nextCursor: options.cursor },
    { items: [], nextCursor: "next" },
  ]) {
    response = bad
    await assert.rejects(api.notifications(options), { status: 0 })
  }
})

test("notification read receipts only acknowledge explicit distinct IDs and bounded counts", async (t) => {
  let response = { ok: true }
  const { fetch } = mockRequest(t, async () => Response.json(response))
  const ids = ["notice-1", "notice-2"]
  assert.deepEqual(await api.readNotification(ids[0]), response)
  assert.equal(fetch.mock.calls[0].arguments[0], "/api/me/notifications/notice-1/read")
  for (const invalid of [
    [],
    [ids[0], ids[0]],
    ["bad/path"],
    Array.from({ length: 101 }, (_, i) => "n" + i),
  ]) {
    await assert.rejects(api.readNotifications(invalid))
  }
  await assert.rejects(api.readNotification(".."))
  assert.equal(fetch.mock.callCount(), 1)
  response = { ok: true, updated: 1, unreadCount: 4 }
  assert.deepEqual(await api.readNotifications(ids), response)
  const [path, init] = fetch.mock.calls[1].arguments
  assert.equal(path, "/api/me/notifications/read")
  assert.equal(init.method, "POST")
  assert.deepEqual(JSON.parse(init.body), { ids })
  for (const bad of [
    null,
    { ok: true },
    { ...response, updated: 3 },
    { ...response, updated: 0.5 },
    { ...response, unreadCount: -1 },
    { ...response, ok: false },
  ]) {
    response = bad
    await assert.rejects(api.readNotifications(ids), { status: 0 })
  }
  await assert.rejects(api.readNotification(ids[1]), { status: 0 })
})

test("admin branding writes require explicit success and valid pack metadata", async (t) => {
  const pack = { ok: true, version: "v1", files: 1, bytes: 0, durationMs: 0 }
  let body
  const { fetch } = mockRequest(t, () => body ? Response.json(body) : new Response(null, { status: 204 }))
  for (body of [undefined, {}, { ok: false }]) {
    await assert.rejects(adminApi.deleteFavicon(), { status: 0 })
    await assert.rejects(adminApi.uploadFavicon(new File([], "sample.ico")), { status: 0 })
    await assert.rejects(adminApi.updateSenderLogoPack(), { status: 0 })
  }
  for (const patch of [{ version: "" }, { files: 0 }, { bytes: -1 }, { durationMs: null }]) {
    body = { ...pack, ...patch }
    await assert.rejects(adminApi.updateSenderLogoPack(), { status: 0 })
  }
  body = pack
  assert.deepEqual(await adminApi.updateSenderLogoPack(), pack)
  body = { ok: true }
  await adminApi.uploadFavicon(new File([], "sample.ico"))
  const upload = fetch.mock.calls.at(-1).arguments[1]
  assert.equal(upload.body.get("file").name, "sample.ico")
  assert.equal(upload.headers["Content-Type"], undefined)
})

const adminMail = {
  id: "mail-1",
  mailboxId: "box-1",
  folder: "Inbox",
  receivedAt: "2026-01-01T00:00:00Z",
  from: "sender@example.org",
  to: null,
  cc: null,
  subject: "subject",
  snippet: "summary",
  isRead: true,
  isStarred: false,
  bodyText: "full text",
  bodyHtml: "<p>full text</p>",
  attachments: [{ id: "file-1", messageId: "mail-1", filename: "a.txt", sizeBytes: 1 }],
}

test("admin message summaries omit details and reject broken or misdirected pages", async (t) => {
  let page = { items: [adminMail], nextCursor: "next" }
  mockRequest(t, () => Response.json(page))
  const { items: [summary] } = await adminApi.adminMessages({ mailboxId: "box-1" })
  for (const key of ["bodyText", "bodyHtml", "attachments"]) assert.equal(key in summary, false)
  assert.deepEqual(summary.to, [])
  for (page of [
    {},
    { items: [adminMail, adminMail] },
    { items: [{ ...adminMail, from: null }] },
    { items: [{ ...adminMail, mailboxId: "other" }] },
    { items: [adminMail], nextCursor: "previous" },
  ]) {
    await assert.rejects(adminApi.adminMessages({ mailboxId: "box-1", cursor: "previous" }), { status: 0 })
  }
  page = { items: [{ ...adminMail, mailboxId: undefined, folder: "Unregistered" }] }
  assert.equal((await adminApi.adminMessages({ mailboxId: "unregistered" })).items.length, 1)
})

test("admin message detail binds the body and attachments to the requested message", async (t) => {
  let item = adminMail
  const { fetch } = mockRequest(t, () => Response.json(item))
  const detail = await adminApi.adminMessage("mail-1")
  assert.equal(detail.bodyText, adminMail.bodyText)
  assert.deepEqual(detail.attachments, adminMail.attachments)
  for (item of [
    { ...adminMail, id: "other" },
    { ...adminMail, bodyHtml: {} },
    { ...adminMail, attachments: [{ ...adminMail.attachments[0], messageId: "other" }] },
    { ...adminMail, attachments: [null] },
  ]) await assert.rejects(adminApi.adminMessage("mail-1"), { status: 0 })
  const before = fetch.mock.callCount()
  await assert.rejects(adminApi.adminMessage(".."), { status: 400 })
  assert.equal(fetch.mock.callCount(), before)
})

test("settings probes require positive confirmation and a result from the requested engine", async (t) => {
  let result
  mockRequest(t, () => result ? Response.json(result) : new Response(null, { status: 204 }))
  for (result of [undefined, { ok: false }, { ok: "true" }]) {
    await assert.rejects(adminApi.testSmtp("test@example.org"), { status: 0 })
    await assert.rejects(adminApi.testTranslate(), { status: 0 })
  }
  result = { ok: true }
  await adminApi.testSmtp("test@example.org")
  const valid = { ok: true, provider: "ai", translatedText: "测试" }
  for (result of [{ ok: true }, { ...valid, translatedText: " " }, { ...valid, provider: "builtin" }]) {
    await assert.rejects(adminApi.testTranslate({ provider: "ai" }), { status: 0 })
  }
  result = valid
  assert.deepEqual(await adminApi.testTranslate({ provider: "ai" }), valid)
})

test("settings snapshots exclude write-only fields and confirm changed switches and deletions", async (t) => {
  const snapshot = {
    siteTitle: "Test", publicHostname: "example.org", publicBaseUrl: "",
    smtpHost: "", smtpPort: "25", smtpPasswordSet: false,
    sessionTtlHours: 168, maildirScanSeconds: 5,
    openRegistration: false, inviteRegistrationEnabled: false, twoFactorEnabled: true,
    turnstileEnabled: false, allowInsecureHttp: false, smtpRequireTls: false,
  }
  let reply = { ...snapshot, smtpPassword: "unexpected", summaryAiKey: "unexpected" }
  mockRequest(t, () => reply ? Response.json(reply) : new Response(null, { status: 204 }))
  const changes = { twoFactorEnabled: true, clearSecrets: ["smtpPassword"] }
  assert.deepEqual(await adminApi.systemSettings(), snapshot)
  assert.deepEqual(await adminApi.updateSystemSettings(changes), snapshot)
  for (reply of [
    undefined, { ok: true }, { ...snapshot, twoFactorEnabled: false },
    { ...snapshot, smtpPasswordSet: true }, { ...snapshot, sessionTtlHours: "168" },
  ]) await assert.rejects(adminApi.updateSystemSettings(changes), { status: 0 })
})

test("pending registration requires a verified identity and unambiguous domain options", async (t) => {
  const domain = { id: "domain", name: "example.org" }
  const valid = { username: "sample", displayName: "Sample", domains: [domain] }
  let reply = valid
  mockRequest(t, () => Response.json(reply))
  assert.deepEqual(await api.linuxDoPendingRegistration(), valid)
  for (reply of [
    null, { ...valid, username: " " }, { ...valid, domains: {} },
    { ...valid, domains: [null] }, { ...valid, domains: [domain, { ...domain, name: "other.org" }] },
  ]) await assert.rejects(api.linuxDoPendingRegistration(), { status: 0 })
})

test("mailbox application receipts must match the applicant and reviewed address", async (t) => {
  const payload = { domainId: "domain", localPart: " NewBox ", displayName: "" }
  const saved = {
    id: "new", domainId: "domain", userId: "user", localPart: "newbox",
    address: "newbox@example.org", displayName: "newbox@example.org", quotaMb: 1024, status: "active",
  }
  let reply = saved
  mockRequest(t, (_path, init) => {
    assert.deepEqual(JSON.parse(init.body), payload)
    return Response.json(reply)
  })
  const apply = () => api.applyMailbox(payload, "user", "example.org")
  assert.deepEqual(await apply(), saved)
  for (reply of [
    {}, { ...saved, userId: "other" }, { ...saved, address: "newbox@other.org" },
    { ...saved, domainId: "other" }, { ...saved, status: "disabled" }, { ...saved, access: "read" },
  ]) await assert.rejects(apply(), { status: 0 })
})

test("the admin domain directory rejects malformed and ambiguous delivery targets", async (t) => {
  const row = { id: "d", name: "mail.example", status: "active", dnsStatus: "unchecked", dkimSelector: "mail", createdAt: "2026-04-02T00:00:00Z" }
  let body
  mockRequest(t, () => Response.json(body))
  for (body of [
    {}, { items: [null] }, { items: [row, row] }, { items: [row, { ...row, id: "other" }] },
    { items: [{ ...row, id: ".." }] }, { items: [{ ...row, status: "other" }] },
    { items: [{ ...row, name: [] }] }, { items: [{ ...row, dnsStatus: "other" }] },
  ]) await assert.rejects(adminApi.domains(), { status: 0 })
  body = { items: [row] }
  assert.deepEqual(await adminApi.domains(), body)
})

test("admin DNS checks match the requested domain, individual verdicts and aggregate status", async (t) => {
  let body
  const { fetch } = mockRequest(t, () => Response.json(body))
  const read = () => adminApi.checkDns("domain/one", "example.org")
  const checks = Object.fromEntries(["mx", "spf", "helo_spf", "dkim", "dmarc"].map((key) => [key, { ok: true, message: "OK" }]))
  const valid = { domain: "example.org", status: "ok", checks }
  const missed = { ok: false, message: "Missing" }
  const uncertain = { ...missed, uncertain: true }
  for (body of [
    {}, { ...valid, domain: "other.example" }, { ...valid, checks: {} },
    { ...valid, checks: { ...checks, mx: null } },
    { ...valid, checks: { ...checks, dkim: { ok: true, message: {} } } },
    { ...valid, checks: { ...checks, mx: missed } },
    { ...valid, checks: { ...checks, spf: uncertain } },
    { ...valid, status: "unknown" }, { ...valid, status: "error" },
  ]) await assert.rejects(read(), { status: 0 })
  for (body of [
    valid,
    { ...valid, status: "unknown", checks: { ...checks, spf: uncertain } },
    { ...valid, status: "error", checks: { ...checks, spf: uncertain, mx: missed } },
  ]) assert.deepEqual(await read(), body)
  const [path, init] = fetch.mock.calls.at(-1).arguments
  assert.equal(path, "/api/admin/domains/domain%2Fone/check-dns")
  assert.equal(init.method, "POST")
})

test("DNS record lists require usable fields and the requested MX domain", async (t) => {
  const mx = { type: "MX", name: "example.org", value: "10 mail.example.org.", ttl: 300 }
  let body
  mockRequest(t, () => Response.json(body))
  const read = () => adminApi.dnsRecords("domain", mx.name)
  for (body of [
    {}, { items: [] }, { items: [{ ...mx, name: "other.example" }] },
    { items: [mx, { type: "TXT", name: null, value: {} }] }, { items: [{ ...mx, ttl: -1 }] },
  ]) await assert.rejects(read(), { status: 0 })
  body = { items: [mx, { ...mx, type: "TXT", name: "mail.example.org", value: "v=spf1 a -all" }] }
  assert.deepEqual(await read(), body)
})

test("mailbox directories reject duplicate identities and cannot promote shares to owned mailboxes", async (t) => {
  const owned = { id: "a", address: "a@example.org", access: "owner", userId: "u", status: "active" }
  const shared = { id: "b", address: "b@example.org", access: "read", userId: "v", sharedBy: "v@example.org" }
  let items
  const { fetch } = mockRequest(t, () => Response.json({ items }))
  for (items of [
    [owned, { ...shared, id: owned.id }], [owned, { ...shared, address: owned.address }],
    [{ ...owned, status: "disabled" }], [{ ...shared, access: "owner" }],
    [{ ...shared, access: undefined }], [{ ...owned, shareScope: "custom" }],
  ]) await assert.rejects(api.myMailboxes(), { status: 0 })
  items = [owned, shared]
  assert.deepEqual(await api.myMailboxes(), { items })
  for (items of [[shared], [owned, owned], [{ ...owned, userId: "v" }], [{ ...owned, userId: undefined }]])
    await assert.rejects(api.myOwnedMailboxes("u"), { status: 0 })
  items = [owned]
  assert.deepEqual(await api.myOwnedMailboxes("u"), { items })
  assert.equal(fetch.mock.calls.at(-1).arguments[0], "/api/mail/mailboxes?owned=1")
})

test("statistics reject unusable counts and folder lists without rejecting over-quota mailboxes", async (t) => {
  let body
  mockRequest(t, () => Response.json(body))
  const summary = {
    totalMessages: 3, unreadMessages: 2, starredMessages: 1,
    storageBytes: 125, quotaBytes: 100, quotaUsedPct: 125,
  }
  const folder = { folder: "Inbox", role: "inbox", count: 2, unread: 1, bytes: 100 }
  const full = { ...summary, autoSpamCount: 4, attachmentCount: 0, attachmentBytes: 0, byFolder: [folder] }
  for (const field of [{ unreadMessages: 4 }, { starredMessages: -1 }, { totalMessages: 2.5 }, { quotaUsedPct: "0" }]) {
    body = { ...full, ...field }
    await assert.rejects(api.mailStats("box"), { status: 0 })
    await assert.rejects(api.mailStatsSummary("box"), { status: 0 })
  }
  for (const byFolder of [null, {}, [null], [{ ...folder, bytes: -1 }], [{ ...folder, folder: {} }]]) {
    body = { ...full, byFolder }
    await assert.rejects(api.mailStats("box"), { status: 0 })
  }
  body = full
  assert.deepEqual(await api.mailStats("box"), full)
  assert.deepEqual(await api.mailStatsSummary("box"), summary)
})
