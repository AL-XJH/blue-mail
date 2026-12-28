import { test } from "node:test"
import assert from "node:assert/strict"
import { button, click } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { MailboxManagement } = await import("@/components/profile-mailboxes")

test("external mailbox deletion requires the reviewed connection even if its ID is reused", async (t) => {
  const client = new QueryClient()
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
    window.close()
  })
  const remove = t.mock.fn()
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
  }
  async function show(externalAccounts) {
    const props = {
      mailboxes: [],
      externalAccounts,
      externalImapEnabled: true,
      onDeleteExternal: remove,
    }
    await act(async () =>
      root.render(h(QueryClientProvider, { client }, h(MailboxManagement, props)))
    )
  }
  async function ask() {
    await act(async () =>
      document
        .querySelector('[aria-label="更多操作"]')
        .dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }))
    )
    await click(
      [...document.querySelectorAll("[role=menuitem]")].find((node) => node.textContent === "删除")
    )
    assert.ok(button("删除"))
  }
  await show([account])
  await ask()
  await show([{ ...account, lastStatus: "success" }])
  assert.equal(button("删除").disabled, false)
  await show([{ ...account, username: "other@example.org" }])
  assert.ok(button("删除").disabled)
  await click(button("删除"))
  assert.equal(remove.mock.callCount(), 0)
  await show([])
  assert.ok(button("删除").disabled)
  await click(button("取消"))
  await show([account])
  await ask()
  assert.ok(document.querySelector("[role=dialog]").textContent.includes(account.username))
  await click(button("删除"))
  assert.equal(remove.mock.callCount(), 1)
})
