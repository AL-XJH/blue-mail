import assert from "node:assert/strict"
import { test } from "node:test"
import { button, click, input } from "../../scripts/dom/setup.mjs"
import { act, createElement } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"

const { window, document } = globalThis
globalThis.DOMParser = window.DOMParser
window.HTMLElement.prototype.scrollIntoView = () => {}
const { DetailedMessageContent, CompactMessageDetail } = await import("@/components/mail-detail")
const byLabel = (label) => document.querySelector('[aria-label="' + label + '"]')
const bodyHtml =
  '<p>一段 <b>Blue</b><br>换行</p><style>p { color: blue }</style><div hidden>secret</div><script>unsafe()</script><p>&lt;img&gt; <img src="https://example.org/remote">Mail</p>'
const message = {
  id: "first",
  subject: "首封",
  from: "support@example.org",
  to: ["me@example.org"],
  receivedAt: "2026-01-01T00:00:00Z",
  bodyHtml,
  bodyText: "İ📨 [A+b] then [a+b]\n<img>",
}
for (const compact of [true, false]) {
  test(
    "search original text without changing the " + (compact ? "compact" : "split") + " reader",
    async (t) => {
      const root = createRoot(document.getElementById("root"))
      const client = new QueryClient({
        defaultOptions: { queries: { staleTime: Infinity, gcTime: Infinity, retry: false } },
      })
      client.setQueryData(["me"], { user: { id: "me" } })
      client.setQueryData(["public-settings"], {})
      t.after(async () => {
        await act(async () => root.unmount())
        client.clear()
      })
      const render = (item, searchTerm) =>
        act(async () =>
          root.render(
            createElement(
              QueryClientProvider,
              { client },
              createElement(compact ? CompactMessageDetail : DetailedMessageContent, {
                [compact ? "selected" : "message"]: item,
                searchTerm,
                threadMessages: [],
                labels: [],
                folders: [],
                externalRoles: new Set(),
                language: "zh-CN",
              })
            )
          )
        )
      await render(message, "[a+b]")
      const frame = document.querySelector("iframe")
      const original = frame.srcdoc
      assert.ok(original.includes("Content-Security-Policy"))
      await click(button("查找原文"))
      const field = byLabel("在正文中查找")
      const mark = () => document.querySelector("pre mark")?.textContent
      const count = () => document.querySelector('[role="dialog"] [role="status"]').textContent
      const enter = (options = {}) =>
        act(async () => {
          field.dispatchEvent(
            new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true, ...options })
          )
        })
      assert.equal(field.value, "[a+b]")
      assert.equal(mark(), "[A+b]")
      assert.equal(count(), "1 / 2")
      await enter({ isComposing: true })
      assert.equal(count(), "1 / 2")
      await enter({ shiftKey: true })
      assert.equal(mark(), "[a+b]")
      assert.equal(count(), "2 / 2")
      await enter()
      assert.equal(count(), "1 / 2")
      await click(byLabel("区分大小写"))
      assert.equal(count(), "1 / 1")
      assert.equal(mark(), "[a+b]")
      assert.equal(document.querySelector("pre").textContent, message.bodyText)
      await input(field, "Blue")
      assert.equal(count(), "无匹配")
      await click(button("从 HTML 提取"))
      assert.equal(mark(), "Blue")
      const extracted = "一段 Blue\n换行\n<img> Mail"
      assert.equal(document.querySelector("pre").textContent, extracted)
      assert.equal(document.querySelector('[role="dialog"] img'), null)
      let copied
      document.execCommand = (command) => {
        if (command === "copy") copied = document.activeElement.value
        return true
      }
      await click(button("复制文本"))
      assert.equal(copied, extracted)
      assert.equal(document.querySelector("iframe"), frame)
      assert.equal(frame.srcdoc, original)
      await render({ ...message, id: "second", bodyText: undefined }, "Mail")
      assert.equal(document.querySelector('[role="dialog"]'), null)
      await click(button("查找原文"))
      assert.equal(mark(), "Mail")
      assert.equal(button("查看纯文本"), undefined)
      await click(button("关闭"))
      assert.equal(document.querySelector('[role="dialog"]'), null)
    }
  )
}

test("text extraction retains HTML table boundaries and never returns active content", async () => {
  const { searchableMailHtml } = await import("@/components/mail-frame-document")
  assert.equal(
    searchableMailHtml(
      "<table><tr><th>金额</th><th>编号</th></tr><tr><td>10</td><td>23</td></tr></table>"
    ),
    "金额\t编号\n10\t23"
  )
  assert.equal(
    searchableMailHtml('<img src="https://example.org/image"><script>bad()</script>'),
    ""
  )
})
