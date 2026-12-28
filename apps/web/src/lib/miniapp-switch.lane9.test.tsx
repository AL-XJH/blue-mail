// node --import ./scripts/dom/setup.mjs --test src/lib/miniapp-switch.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test } from "node:test"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { act, StrictMode } from "react"
import { createRoot } from "react-dom/client"
import { MiniAppPage } from "../pages/miniapp"
import { authSessionGeneration } from "./auth-session"
import type { SendPayload } from "./api"

globalThis.DOMParser = window.DOMParser
after(() => window.close())

function pending() {
  let resolve!: (response: Response) => void
  const promise = new Promise<Response>((done) => {
    resolve = done
  })
  return { promise, resolve }
}
async function click(label: string) {
  const button = [...document.querySelectorAll("button")].find(
    (b) =>
      !b.closest("[hidden]") &&
      (b.getAttribute("aria-label") === label || b.textContent.includes(label))
  )
  assert.ok(button && !button.disabled, "missing enabled button " + label)
  await act(async () => button.click())
}

// A star and a reply are both outstanding. The star discovers session expiry,
// then the user opens a different account before the old send settles.
for (const status of [201, 401]) {
  test(
    "Mini App keeps the replacement account active after a late send HTTP " + status,
    async (t) => {
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false, gcTime: Infinity } },
      })
      const root = createRoot(document.getElementById("root")!)
      window.localStorage.clear()
      t.after(async () => {
        await act(async () => root.unmount())
        client.clear()
        delete window.Telegram
      })
      const back = new Set<() => void>()
      const protectedDraft: boolean[] = []
      const feedback: string[] = []
      const bridge = {
        initData: "first-launch",
        ready() {},
        expand() {},
        isVersionAtLeast: () => true,
        BackButton: {
          show() {},
          hide() {},
          onClick(handler: () => void) {
            back.add(handler)
          },
          offClick(handler: () => void) {
            back.delete(handler)
          },
        },
        enableClosingConfirmation: () => protectedDraft.push(true),
        disableClosingConfirmation: () => protectedDraft.push(false),
        HapticFeedback: { impactOccurred: (style: string) => feedback.push(style) },
      }
      window.Telegram = { WebApp: bridge }
      const star = pending(),
        send = pending()
      const launches: string[] = [],
        lists: string[] = [],
        sent: SendPayload[] = []
      let account = ""
      let stars = 0
      const letter = {
        id: "ticket",
        mailboxId: "first",
        subject: "First ticket",
        from: "desk@example.test",
        folder: "Inbox",
        snippet: "",
        receivedAt: "2026-01-05T08:00:00Z",
        to: ["first@example.test"],
        cc: [],
        isRead: true,
        isStarred: false,
      }
      t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
        const url = new URL(path, window.location.href)
        switch (url.pathname) {
          case "/api/public/settings":
            return Response.json({ telegramMiniAppEnabled: true })
          case "/api/telegram/miniapp/session": {
            const { initData } = JSON.parse(String(init.body))
            launches.push(initData)
            account = initData === "first-launch" ? "first" : "second"
            return Response.json({ ok: true, user: { id: account } })
          }
          case "/api/mail/mailboxes":
            return Response.json({
              items: [{ id: account, address: account + "@example.test", access: "owner" }],
            })
          case "/api/mail/messages": {
            const id = url.searchParams.get("mailboxId")!
            lists.push(id)
            return Response.json({
              items: [
                id === "first"
                  ? letter
                  : { ...letter, id: "other", mailboxId: id, subject: "Second ticket" },
              ],
            })
          }
          case "/api/mail/messages/ticket":
            return Response.json(letter)
          case "/api/mail/messages/ticket/star":
            stars++
            return star.promise
          case "/api/mail/send":
            sent.push(JSON.parse(String(init.body)))
            return send.promise
          default:
            throw new Error("Unexpected request " + path)
        }
      })
      await act(async () =>
        root.render(
          <StrictMode>
            <QueryClientProvider client={client}>
              <MiniAppPage />
            </QueryClientProvider>
          </StrictMode>
        )
      )
      await click(letter.subject)
      await click("星标")
      assert.equal(stars, 1)
      await click("回复")
      const draft = document.querySelector("textarea")!
      await act(async () => {
        Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, "value")!.set!.call(
          draft,
          "first account reply"
        )
        draft.dispatchEvent(new Event("input", { bubbles: true }))
      })
      await click("发送")
      assert.equal(sent.length, 1)
      assert.equal(sent[0].mailboxId, "first")
      assert.equal(sent[0].text, draft.value)
      assert.deepEqual(protectedDraft, [true])
      assert.equal(back.size, 1)
      await act(async () => {
        for (const handle of back) handle()
      })
      assert.ok(draft.isConnected && draft.disabled)
      await act(async () => star.resolve(Response.json({ error: "unauthorized" }, { status: 401 })))
      assert.match(document.body.textContent, /登录会话已失效/)
      assert.equal(back.size, 0)
      assert.deepEqual(protectedDraft, [true, false])
      assert.ok(!draft.isConnected && !document.querySelector("textarea"))
      bridge.initData = "second-launch"
      await click("重试")
      assert.deepEqual(launches, ["first-launch", "second-launch"])
      const generation = authSessionGeneration()
      client.setQueryData(["me"], { id: "second" })
      assert.match(document.body.textContent, /Second ticket/)
      await act(async () =>
        send.resolve(
          Response.json(status === 201 ? { id: "saved" } : { error: "unauthorized" }, { status })
        )
      )
      assert.equal(authSessionGeneration(), generation)
      assert.deepEqual(client.getQueryData(["me"]), { id: "second" })
      assert.deepEqual(lists, ["first", "second"])
      assert.deepEqual(feedback, [])
      assert.equal(sent.length, 1)
      assert.match(document.body.textContent, /Second ticket/)
      assert.doesNotMatch(document.body.textContent, /First ticket|first@example|已失效/)
      await click("写信")
      assert.equal(document.querySelector("textarea")?.value, "")
      assert.equal(
        document.querySelector<HTMLSelectElement>('select[aria-label="选择发件人"]')?.value,
        "second"
      )
      assert.equal(back.size, 1)
    }
  )
}
