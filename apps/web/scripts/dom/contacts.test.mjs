import { test } from "node:test"
import assert from "node:assert/strict"
import { button, click, input } from "./setup.mjs"
import { act, createElement } from "react"
import { createRoot } from "react-dom/client"
const { default: ContactsSection } = await import("@/components/profile-contacts")

test("select across pages and searches, copy and export only current contacts", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    window.close()
  })
  let copied, download
  t.mock.method(URL, "createObjectURL", (file) => {
    download = file
    return "blob:contacts"
  })
  t.mock.method(window.HTMLAnchorElement.prototype, "click", () => {})
  const items = Array.from({ length: 102 }, (_, index) => ({
    id: String(index),
    name: "User " + index,
    email: index + "@example.org",
    note: "private",
  }))
  const render = (contacts, loading = false) =>
    act(async () => {
      root.render(
        createElement(ContactsSection, {
          items: contacts,
          loading,
          onCopy: (text) => {
            copied = text
          },
        })
      )
    })
  await render(items)
  const byLabel = (label) => document.querySelector('[aria-label="' + label + '"]')
  const page = () => document.querySelector('[role="checkbox"][id]')
  await click(byLabel("选择联系人 1@example.org"))
  assert.equal(page().getAttribute("aria-checked"), "mixed")
  await input(byLabel("跳转页码"), "3")
  await click(button("跳转"))
  await click(page())
  assert.equal(page().getAttribute("aria-checked"), "true")
  await click(button("复制已选邮箱（3）"))
  assert.equal(copied, "1@example.org, 100@example.org, 101@example.org")
  await click(page())
  await input(byLabel("搜索联系人"), "100@example.org")
  await click(page())
  await render(items, true)
  assert.ok(button("导出已选").disabled)
  assert.ok(button("复制已选邮箱（2）").disabled)
  await render(items)
  await click(button("导出已选"))
  await click(button("下载 vCard (.vcf)"))
  const file = await download.text()
  assert.deepEqual(
    file.split("\r\n").filter((line) => line.startsWith("EMAIL:")),
    ["EMAIL:1@example.org", "EMAIL:100@example.org"]
  )
  assert.ok(!file.includes("private"))
  await render(items.slice(2))
  await click(button("复制已选邮箱（1）"))
  assert.equal(copied, "100@example.org")
  await click(button("清空选择"))
  await click(button("导出"))
  assert.equal(
    document.querySelector('[role="dialog"] h2').textContent,
    "导出全部匹配联系人（1 人）"
  )
})
