import { after, test } from "node:test"
import assert from "node:assert/strict"
import { button, click } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { MailboxManagement } = await import("@/components/profile-mailboxes")
const { BackupDriveAuthorization } = await import("@/components/backup-drive-authorization")
const { backupApi } = await import("@/lib/backup-api")
const { useToasts } = await import("@/hooks/use-toast")
globalThis.FormData = window.FormData
after(() => window.close())

function Notices() {
  return h(
    "output",
    null,
    useToasts().map((notice) => notice.description)
  )
}
function mount(t) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  return (component, props) =>
    act(async () => {
      root.render(h(QueryClientProvider, { client }, h(component, props), h(Notices)))
    })
}

test("closing the IMAP OAuth dialog cancels navigation, including late failures", async (t) => {
  const render = mount(t)
  const attempts = []
  t.mock.method(globalThis, "fetch", async (_path, init) => {
    const attempt = Promise.withResolvers()
    attempts.push({ ...attempt, signal: init.signal })
    return attempt.promise
  })
  const box = { id: "box", address: "box@example.org" }
  const props = {
    mailboxes: [box],
    selectedMailboxId: box.id,
    externalImapEnabled: true,
    externalGmailOAuthConfigured: true,
    externalAccounts: [],
  }
  await render(MailboxManagement, props)
  await click(button("Gmail OAuth"))
  await click(button("前往授权"))
  await click(button("取消"))
  assert.ok(attempts[0].signal.aborted)
  await click(button("Gmail OAuth"))
  await click(button("前往授权"))
  await act(async () => attempts[0].resolve(Response.json({ url: "bad" })))
  assert.equal(document.querySelector("output").textContent, "")
  assert.ok(button("跳转中...").disabled)
  await act(async () =>
    attempts[1].resolve(Response.json({ url: "https://accounts.google.com/other" }))
  )
  assert.match(document.querySelector("output").textContent, /授权地址无效/)
  await click(button("前往授权"))
  await render(MailboxManagement, { ...props, selectedMailboxId: "" })
  assert.ok(attempts[2].signal.aborted)
  assert.equal(document.querySelector("[role=dialog]"), null)
  await act(async () => attempts[2].resolve(Response.json({})))
})

test("backup Drive authorization stops on a configuration change or unmount", async (t) => {
  const render = mount(t)
  t.mock.method(backupApi, "backupCapabilities", async () => ({ driveOAuthAvailable: true }))
  t.mock.method(backupApi, "backupDriveClientConfiguration", async () => ({}))
  const requests = []
  t.mock.method(globalThis, "fetch", async (_url, init) => {
    const response = Promise.withResolvers()
    requests.push({ ...response, signal: init.signal })
    return response.promise
  })
  const props = { destination: { id: "drive" }, userId: "u", revision: "one", editable: true }
  await render(BackupDriveAuthorization, props)
  await act(async () => new Promise((resolve) => setTimeout(resolve, 20)))
  await click(button("授权 Google Drive"))
  await render(BackupDriveAuthorization, { ...props, revision: "two" })
  assert.ok(requests[0].signal.aborted)
  await click(button("授权 Google Drive"))
  await render("div", {})
  assert.ok(requests[1].signal.aborted)
  await act(async () => {
    for (const request of requests) request.resolve(Response.json({}))
  })
})

test("only the matching provider endpoint with one OAuth state is accepted", async () => {
  const { oauthRedirectUrl } = await import("@/hooks/use-oauth-redirect")
  const google = "https://accounts.google.com/o/oauth2/v2/auth?state=example"
  const microsoft = "https://login.microsoftonline.com/common/oauth2/v2.0/authorize?state=example"
  for (const provider of ["drive", "gmail", "outlook"]) {
    const url = provider === "outlook" ? microsoft : google
    assert.equal(oauthRedirectUrl(provider, url), url)
    for (const invalid of [
      url === google ? microsoft : google,
      url.split("?")[0],
      url + "&state=other",
      url + "#fragment",
      url.replace("https:", "http:"),
      url.replace("//", "//name@"),
    ]) {
      assert.equal(oauthRedirectUrl(provider, invalid), null)
    }
  }
})
