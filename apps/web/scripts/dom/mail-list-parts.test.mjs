import { after, test } from "node:test"
import assert from "node:assert/strict"
import { click } from "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"

const { MailPagination } = await import("@/components/mail-list-parts")
after(() => window.close())

test("page size menu exposes the selection, keeps the current page on reselect and locks during loads", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  const changes = []
  const render = (pageSize, loading = false) =>
    act(async () =>
      root.render(
        h(MailPagination, {
          pageIndex: 1,
          pageSize,
          loading,
          itemCount: pageSize,
          totalCount: 120,
          hasPreviousPage: true,
          hasNextPage: true,
          onPageSizeChange: (size) => changes.push(size),
        })
      )
    )
  const trigger = () => document.querySelector('button[aria-label^="每页邮件数"]')
  async function open() {
    const button = trigger()
    await act(async () => {
      button.focus()
      button.dispatchEvent(
        new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })
      )
    })
    return [...document.querySelectorAll('[role="menuitemradio"]')]
  }
  await render(30)
  assert.ok(document.body.textContent.includes("31–60 / 120"))
  const items = await open()
  assert.deepEqual(
    items.map((item) => item.textContent),
    ["20", "30", "50"]
  )
  assert.deepEqual(
    items.map((item) => item.getAttribute("aria-checked")),
    ["false", "true", "false"]
  )
  await click(items[1])
  assert.deepEqual(changes, [])
  await click((await open())[2])
  assert.deepEqual(changes, [50])
  await render(50, true)
  assert.equal(trigger().disabled, true)
  assert.match(trigger().getAttribute("aria-label"), /50/)
  assert.ok(document.body.textContent.includes("51–100 / 120"))
})
