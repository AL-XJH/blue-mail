import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { button, click, input } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query"

const { default: RulesTab } = await import("@/components/profile-rules-tab")
const { api } = await import("@/lib/api")
const { startAuthSession } = await import("@/lib/auth-session")
after(() => window.close())

const telegramKey = ["telegram-settings"]
const original = {
  configured: true,
  tokenSet: true,
  available: true,
  enabled: true,
  chatId: "123",
  botUsername: "example",
}
const rule = { id: "rule-1", name: "Example", enabled: true, actions: [{ type: "archive" }] }
const deleteTelegram = () => document.querySelector('[aria-label="删除 Telegram 配置"]')
const deleteRule = () => document.querySelector('[aria-label="删除规则：Example"]')
const chat = () => document.querySelector('input[id$="-chat-id"]')
async function waitFor(check) {
  for (let i = 0; i < 80 && !check(); i++) await act(async () => delay(10))
  assert.ok(check())
}
async function mount(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const reads = t.mock.method(api, "telegramSettings", async () => original)
  const rules = t.mock.method(api, "rules", async () => ({ items: [rule] }))
  function Host() {
    const list = useQuery({ queryKey: ["rules"], queryFn: api.rules })
    const telegram = useQuery({ queryKey: telegramKey, queryFn: api.telegramSettings })
    return h(RulesTab, {
      mailboxes: [],
      items: list.data?.items || [],
      loading: list.isPending,
      failed: list.isError,
      retrying: list.isFetching,
      onRetry: list.refetch,
      telegram: telegram.isError ? undefined : telegram.data,
      telegramPending: telegram.isFetching,
      telegramFailed: telegram.isError,
      onRetryTelegram: telegram.refetch,
    })
  }
  await act(async () => root.render(h(QueryClientProvider, { client }, h(Host))))
  await waitFor(() => chat()?.value === original.chatId && deleteRule())
  return { client, reads, rules }
}

const submitters = {
  async deleteRule() {
    await click(deleteRule())
    return button("删除规则")
  },
  async createRule() {
    await click(button("新建规则"))
    const condition = () => document.querySelector('[aria-label="条件 1 的值"]')
    await waitFor(condition)
    await input(condition(), "sample")
    await input(document.querySelector('[placeholder="标签名称"]'), "work")
    return button("创建")
  },
  async deleteTelegramSettings() {
    await click(deleteTelegram())
    return button("删除配置")
  },
  async testTelegramSettings() {
    return button("发送测试")
  },
  async saveTelegramSettings() {
    await click(document.querySelector('[aria-label="启用 Telegram 通知"]'))
    return button("保存")
  },
}

for (const [method, prepare] of Object.entries(submitters)) {
  test(
    method + " cannot dispatch from the old form after a same-turn account switch",
    async (t) => {
      const write = t.mock.method(api, method, async () => ({ ok: true }))
      const { client } = await mount(t)
      const submit = await prepare()
      assert.equal(submit.disabled, false)
      await act(async () => {
        submit.click()
        assert.equal(client.isMutating(), 1)
        startAuthSession(client)
        await delay(15)
      })
      assert.equal(write.mock.callCount(), 0)
      assert.equal(client.getQueryData(telegramKey), undefined)
    }
  )
}

test("same-session actions dispatch once and refresh their own directories", async (t) => {
  const remove = t.mock.method(api, "deleteRule", async () => ({ ok: true }))
  const send = t.mock.method(api, "testTelegramSettings", async () => ({ ok: true }))
  const { reads, rules } = await mount(t)
  rules.mock.mockImplementation(async () => ({ items: [] }))
  await click(await submitters.deleteRule())
  await waitFor(() => !deleteRule())
  assert.equal(remove.mock.callCount(), 1)
  assert.equal(remove.mock.calls[0].arguments[0], rule.id)
  assert.deepEqual([rules.mock.callCount(), reads.mock.callCount()], [2, 1])
  await click(await submitters.testTelegramSettings())
  await waitFor(() => reads.mock.callCount() === 2)
  assert.equal(send.mock.callCount(), 1)
  assert.equal(rules.mock.callCount(), 2)
})

const replacement = { ...original, botUsername: "replacement", chatId: "456" }

test("a replacement Telegram binding drops the old confirmation and secrets, delivery updates do not", async (t) => {
  const { client } = await mount(t)
  const token = () => document.querySelector('input[id$="-bot-token"]')
  await input(token(), "draft")
  await input(document.querySelector('input[autocomplete="current-password"]'), "local-only")
  await click(deleteTelegram())
  await act(async () => {
    client.setQueryData(telegramKey, { ...original, lastDeliveredAt: "2026-03-02T00:00:00Z" })
    await delay(20)
  })
  assert.ok(button("删除配置"))
  assert.equal(token().value, "draft")
  await act(async () => {
    client.setQueryData(telegramKey, replacement)
    await delay(20)
  })
  assert.ok(!button("删除配置"))
  assert.equal(token().value, "")
  assert.equal(chat().value, replacement.chatId)
  assert.ok(!document.querySelector('input[autocomplete="current-password"]'))
})

for (const method of ["saveTelegramSettings", "testTelegramSettings", "deleteTelegramSettings"]) {
  test(method + " rechecks the reviewed target between click and dispatch", async (t) => {
    const write = t.mock.method(api, method, async () => ({ ok: true }))
    const { client, reads } = await mount(t)
    const submit = await submitters[method]()
    await act(async () => {
      submit.click()
      client.setQueryData(telegramKey, replacement)
      await delay(20)
    })
    assert.equal(write.mock.callCount(), 0)
    assert.equal(reads.mock.callCount(), 1)
    assert.equal(client.getQueryData(telegramKey).chatId, replacement.chatId)
  })
}

for (const method of ["saveTelegramSettings", "deleteTelegramSettings"]) {
  test(method + " cannot overwrite a later binding while refreshing the receipt", async (t) => {
    const pending = Promise.withResolvers()
    const write = t.mock.method(api, method, () => pending.promise)
    const { client, reads } = await mount(t)
    const lookup = Promise.withResolvers()
    reads.mock.mockImplementation(() => lookup.promise)
    const submit = await submitters[method]()
    await act(async () => {
      submit.click()
      submit.click()
      await delay(10)
    })
    assert.equal(write.mock.callCount(), 1)
    await act(async () => {
      client.setQueryData(telegramKey, replacement)
      pending.resolve(
        method === "saveTelegramSettings" ? { ...original, enabled: false } : { ok: true }
      )
      await delay(20)
    })
    assert.equal(client.getQueryData(telegramKey).chatId, replacement.chatId)
    assert.equal(reads.mock.callCount(), 2)
    await act(async () => lookup.resolve(replacement))
    await waitFor(() => !chat().disabled)
    assert.equal(chat().value, replacement.chatId)
    assert.equal(write.mock.callCount(), 1)
  })
}

for (const status of [408, 409]) {
  test("a Telegram save returning " + status + " rechecks the server without replay", async (t) => {
    const post = t.mock.method(globalThis, "fetch", () =>
      Response.json({ error: "changed" }, { status })
    )
    const { reads } = await mount(t)
    reads.mock.mockImplementation(async () => replacement)
    await click(await submitters.saveTelegramSettings())
    await waitFor(() => chat().value === replacement.chatId)
    assert.equal(reads.mock.callCount(), 2)
    assert.equal(post.mock.callCount(), 1)
    assert.equal(post.mock.calls[0].arguments[1].method, "POST")
  })
}
