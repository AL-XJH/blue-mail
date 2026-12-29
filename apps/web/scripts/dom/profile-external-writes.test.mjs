import { after, test } from "node:test"
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"
import { click, button } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"

Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")

const { startAuthSession } = await import("@/lib/auth-session")

after(() => window.close())
async function mountProfile(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000 } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  const account = {
    id: "external",
    mailboxId: "box",
    name: "Work",
    host: "imap.example.org",
    username: "work@example.org",
    port: 993,
    tlsMode: "tls",
    storageMode: "local",
    enabled: true,
    lastStatus: "idle",
    authMode: "password",
    syncReadState: true,
  }
  const accounts = ["external-imap-accounts"]
  const sidebar = ["mail-external-accounts"]
  const remote = ["external-messages", account.id, "Inbox"]
  for (const key of [accounts, sidebar]) client.setQueryData(key, { items: [account] })
  client.setQueryData(remote, { items: [] })
  t.mock.method(api, "me", async () => ({
    user: {
      id: "u",
      role: "user",
      email: "user@example.org",
      displayName: "User",
      permissions: ["mail.access"],
      limits: {},
    },
  }))
  client.setQueryData(["me"], await api.me())
  client.setQueryData(["public-settings"], { externalImapEnabled: true })
  client.setQueryData(["mailboxes", "owned"], {
    items: [{ id: "box", address: "box@example.org" }],
  })
  await act(async () =>
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(MemoryRouter, { initialEntries: ["/profile?tab=mailboxes"] }, h(ProfilePage))
      )
    )
  )
  for (let i = 0; i < 40 && !button("同步"); i++) await act(async () => delay(10))
  assert.ok(button("同步"))
  return { client, root, accounts, sidebar, remote, account }
}
async function choose(action) {
  await act(async () =>
    document
      .querySelector('[data-external-account-actions] [aria-label="更多操作"]')
      .dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
  )
  const options = [...document.querySelectorAll("[role=menuitem]")]
  assert.ok(options.length)
  await click(options.find((node) => node.textContent === action))
}

test("a lost IMAP write reconciles both account lists and a late sync cannot refresh another session", async (t) => {
  const pending = Promise.withResolvers()
  const sync = t.mock.method(api, "syncExternalImapAccount", () => pending.promise)
  const { client, root, accounts, sidebar, remote, account } = await mountProfile(t)
  const reads = t.mock.method(api, "externalImapAccounts", async () => ({
    items: [{ ...account, enabled: false }],
  }))
  const save = Promise.withResolvers()
  const update = t.mock.method(api, "updateExternalImapAccount", () => save.promise)
  await choose("停用")
  assert.equal(update.mock.callCount(), 1)
  assert.equal(update.mock.calls[0].arguments[1].enabled, false)
  await act(async () => {
    save.reject(new Error("lost receipt"))
    await delay(25)
  })
  assert.equal(reads.mock.callCount(), 1)
  assert.equal(client.getQueryData(accounts).items[0].enabled, false)
  assert.ok(client.getQueryState(sidebar).isInvalidated)
  assert.equal(client.getQueryData(remote), undefined)
  await click(button("同步"))
  assert.equal(sync.mock.callCount(), 1)
  await act(async () => root.render(null))
  startAuthSession(client)
  client.setQueryData(sidebar, { items: [] })
  pending.reject(new Error("previous session"))
  await delay(15)
  assert.equal(client.getQueryState(sidebar).isInvalidated, false)
})

test("leaving mailboxes aborts the account refresh and returning starts a fresh read", async (t) => {
  const { client, accounts, account } = await mountProfile(t)
  const pending = Promise.withResolvers()
  const latest = { ...account, name: "Latest" }
  let count = 0
  const reads = t.mock.method(globalThis, "fetch", async (path) => {
    assert.equal(path, "/api/me/external-imap-accounts")
    return Response.json(count++ === 0 ? await pending.promise : { items: [latest] })
  })
  t.mock.method(api, "linuxDoIdentity", async () => ({ linked: false }))
  const start = performance.now()
  await act(async () => {
    void client.invalidateQueries({ queryKey: accounts })
  })
  const signal = reads.mock.calls[0].arguments[1].signal
  assert.equal(signal.aborted, false)
  await click(button("账户资料"))
  t.diagnostic(
    "abort at " + (performance.now() - start).toFixed(1) + " ms; signal aborted=" + signal.aborted
  )
  assert.equal(signal.aborted, true)
  await click(button("邮箱管理"))
  assert.equal(reads.mock.callCount(), 2)
  await act(async () => pending.resolve({ items: [{ ...account, name: "Obsolete" }] }))
  assert.deepEqual(client.getQueryData(accounts), { items: [latest] })
})

test("confirmed IMAP deletion removes both account entries and local mail even when reload fails", async (t) => {
  const { client, accounts, sidebar, account } = await mountProfile(t)
  const local = ["messages", account.mailboxId, "folder", "Inbox"]
  client.setQueryData(local, { items: [{ id: "m" }] })
  const remove = t.mock.method(api, "deleteExternalImapAccount", async () => ({ ok: true }))
  t.mock.method(api, "externalImapAccounts", async () => {
    throw new Error("offline")
  })
  await choose("删除")
  await click(button("删除"))
  await act(async () => delay(20))
  assert.equal(remove.mock.callCount(), 1)
  assert.equal(remove.mock.calls[0].arguments[0], account.id)
  assert.equal(client.getQueryState(accounts).status, "error")
  for (const key of [accounts, sidebar]) assert.deepEqual(client.getQueryData(key).items, [])
  assert.equal(client.getQueryData(local), undefined)
})

test("same-turn IMAP actions serialize and deletion rechecks the cache before React catches up", async (t) => {
  const pending = Promise.withResolvers()
  const sync = t.mock.method(api, "syncExternalImapAccount", () => pending.promise)
  const probe = t.mock.method(api, "testExternalImapAccount", async () => ({
    ok: true,
    folders: 0,
  }))
  const { client, accounts, account } = await mountProfile(t)
  const remove = t.mock.method(api, "deleteExternalImapAccount", async () => ({ ok: true }))
  await choose("删除")
  const confirm = button("删除")
  await act(async () => {
    client.setQueryData(accounts, { items: [{ ...account, host: "new.example.org" }] })
    confirm.click()
    await delay(15)
  })
  assert.equal(remove.mock.callCount(), 0)
  await click(button("取消"))
  await act(async () => {
    button("同步").click()
    button("测试").click()
  })
  assert.equal(sync.mock.callCount(), 1)
  assert.equal(probe.mock.callCount(), 0)
  t.mock.method(api, "externalImapAccounts", async () => ({ items: [account] }))
  await act(async () => pending.resolve({ imported: 0, skipped: 0 }))
})

for (const change of ["connection", "session", "status"]) {
  test("IMAP folder visibility after reordering rechecks the " + change, async (t) => {
    const { client, root, accounts, account, sidebar } = await mountProfile(t)
    const items = [
      { name: "INBOX", role: "Inbox" },
      { name: "Archive", role: "Archive" },
    ]
    t.mock.method(api, "externalFolders", async () => ({ items }))
    const order = Promise.withResolvers()
    const sort = t.mock.method(api, "setExternalFolderOrder", () => order.promise)
    const hide = t.mock.method(api, "setExternalHiddenFolders", async (_id, hiddenFolders) => ({
      ok: true,
      hiddenFolders,
    }))
    t.mock.method(api, "externalImapAccounts", async () => client.getQueryData(accounts))
    await choose("文件夹显示")
    const toggle = () => document.querySelector('[aria-label="显示文件夹 Archive"]')
    for (let i = 0; i < 30 && !toggle(); i++) await act(async () => delay(10))
    await click(toggle())
    await click(document.querySelector('[aria-label="下移"]'))
    await click(button("保存"))
    assert.equal(sort.mock.callCount(), 1)
    assert.deepEqual(sort.mock.calls[0].arguments[1], ["Archive", "INBOX"])
    if (change === "session") {
      await act(async () => root.render(null))
      startAuthSession(client)
      client.setQueryData(sidebar, { items: [] })
      client.setQueryData(accounts, { items: [account] })
    }
    await act(async () => {
      if (change !== "session")
        client.setQueryData(accounts, {
          items: [
            {
              ...account,
              ...(change === "connection"
                ? { username: "other@example.org" }
                : { lastStatus: "ok" }),
            },
          ],
        })
      order.resolve({ ok: true, folders: ["Archive", "INBOX"] })
      await delay(20)
    })
    assert.equal(hide.mock.callCount(), change === "status" ? 1 : 0)
    if (change === "session") assert.equal(client.getQueryState(sidebar).isInvalidated, false)
    else assert.equal(client.getQueryState(sidebar).isInvalidated, true)
  })
}

test("IMAP reauthorization follows the reviewed connection and stops on session change", async (t) => {
  const { client, accounts, account } = await mountProfile(t)
  const target = { ...account, authMode: "oauth2", oauthProvider: "gmail" }
  const attempts = []
  t.mock.method(api, "startExternalImapOAuth", (_provider, payload, signal) => {
    const response = Promise.withResolvers()
    attempts.push({ ...response, payload, signal })
    return response.promise
  })
  async function refresh(item) {
    await act(async () => {
      client.setQueryData(accounts, { items: [item] })
      await delay(15)
    })
  }
  await act(async () =>
    client.setQueryData(["public-settings"], {
      externalImapEnabled: true,
      externalImapGmailOAuth: true,
    })
  )
  await refresh(target)
  await choose("重新授权")
  assert.equal(attempts[0].payload.accountId, account.id)
  await refresh({ ...target, lastStatus: "ok" })
  assert.equal(attempts[0].signal.aborted, false)
  await refresh({ ...target, username: "new@example.org" })
  assert.ok(attempts[0].signal.aborted)
  await choose("重新授权")
  await act(async () => attempts[0].resolve({ url: "invalid" }))
  assert.equal(attempts[1].signal.aborted, false)
  assert.equal(button("测试").disabled, true)
  await act(async () => startAuthSession(client))
  assert.ok(attempts[1].signal.aborted)
  await act(async () => attempts[1].resolve({ url: "invalid" }))
})

test("IMAP sync stays locked across profile tabs and settles after the mailbox UI unmounts", async (t) => {
  const pending = Promise.withResolvers()
  const sync = t.mock.method(api, "syncExternalImapAccount", () => pending.promise)
  const { client, sidebar, accounts, account } = await mountProfile(t)
  client.setQueryData(["api-tokens"], { items: [] })
  const reads = t.mock.method(api, "externalImapAccounts", async () => ({ items: [account] }))
  await click(button("同步"))
  await act(async () => delay(20))
  assert.ok(button("同步中..."))
  await click(button("API Token"))
  assert.equal(button("同步中..."), undefined)
  await click(button("邮箱管理"))
  assert.ok(button("同步中...").disabled)
  assert.ok(button("测试").disabled)
  assert.equal(sync.mock.callCount(), 1)
  await click(button("API Token"))
  await act(async () => {
    pending.resolve({ imported: 1, skipped: 0 })
    await delay(15)
  })
  assert.equal(reads.mock.callCount(), 0)
  assert.ok(client.getQueryState(sidebar).isInvalidated)
  assert.ok(client.getQueryState(accounts).isInvalidated)
  await click(button("邮箱管理"))
  await act(async () => delay(20))
  assert.equal(reads.mock.callCount(), 1)
  assert.equal(button("同步").disabled, false)
})

test("only active mailbox settings refresh once when a hidden tab resumes", async (t) => {
  const { client, account } = await mountProfile(t)
  const reads = t.mock.method(api, "externalImapAccounts", async () => ({ items: [account] }))
  async function visibility(value) {
    await act(async () => {
      Object.defineProperty(document, "hidden", { value, configurable: true })
      document.dispatchEvent(new Event("visibilitychange"))
    })
  }
  await visibility(true)
  await visibility(false)
  await visibility(false)
  assert.equal(reads.mock.callCount(), 1)
  client.setQueryData(["api-tokens"], { items: [] })
  await click(button("API Token"))
  await visibility(true)
  await visibility(false)
  await click(button("邮箱管理"))
  assert.equal(reads.mock.callCount(), 1)
  await visibility(true)
  await visibility(false)
  assert.equal(reads.mock.callCount(), 2)
})

for (const [action, method] of [
  ["同步", "syncExternalImapAccount"],
  ["测试", "testExternalImapAccount"],
  ["删除", "deleteExternalImapAccount"],
  ["停用", "updateExternalImapAccount"],
]) {
  test(method + " checks the connection again when dispatch follows a cache change", async (t) => {
    const write = t.mock.method(api, method, async () => ({ ok: true, folders: 1 }))
    const { account, client, accounts, remote, sidebar } = await mountProfile(t)
    const replacement = { ...account, username: "next@example.org" }
    const reads = t.mock.method(api, "externalImapAccounts", async () => ({ items: [replacement] }))
    if (action === "删除") await choose(action)
    if (action === "停用") {
      await act(async () =>
        document
          .querySelector('[data-external-account-actions] [aria-label="更多操作"]')
          .dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
      )
    }
    const submit =
      action === "停用"
        ? [...document.querySelectorAll("[role=menuitem]")].find(
            (node) => node.textContent === action
          )
        : button(action)
    await act(async () => {
      submit.click()
      assert.equal(client.isMutating(), 1)
      client.setQueryData(accounts, { items: [replacement] })
      await delay(20)
    })
    assert.equal(write.mock.callCount(), 0)
    assert.equal(reads.mock.callCount(), 0)
    assert.equal(client.getQueryData(accounts).items[0].username, replacement.username)
    assert.equal(client.getQueryState(sidebar).isInvalidated, false)
    assert.deepEqual(client.getQueryData(remote), { items: [] })
  })
}
