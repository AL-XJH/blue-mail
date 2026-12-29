import { after, test } from "node:test"
import assert from "node:assert/strict"
import { button, click, input } from "./setup.mjs"
import { act, createElement } from "react"
import { createRoot } from "react-dom/client"
const { default: ContactsSection } = await import("@/components/profile-contacts")
after(() => window.close())

test("select across pages and searches, copy and export only current contacts", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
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

test("select and deselect an entire search across pages, review and refine the selection", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
  })
  let copied
  const items = Array.from({ length: 58 }, (_, index) => ({
    id: String(index),
    name: index < 55 ? "Project A" : "External",
    email: index + "@example.org",
    note: index === 54 ? "lead" : "",
  }))
  const render = (props = {}) =>
    act(async () =>
      root.render(
        createElement(ContactsSection, {
          items,
          onCopy: (value) => {
            copied = value
          },
          ...props,
        })
      )
    )
  const byLabel = (label) => document.querySelector('[aria-label="' + label + '"]')
  const search = (query) => input(byLabel("搜索联系人"), query)
  await render()
  await search("57@example.org")
  await click(byLabel("选择联系人 57@example.org"))
  await search("Project A")
  await render({ loading: true })
  assert.ok(button("选择全部匹配（55）").disabled)
  await render()
  await click(button("选择全部匹配（55）"))
  assert.ok(document.body.textContent.includes("搜索结果之外的 1 位已选联系人"))
  await click(button("复制已选邮箱（56）"))
  assert.deepEqual(
    copied.split(", "),
    items.filter((_, i) => i < 55 || i === 57).map((row) => row.email)
  )
  await click(button("取消选择全部匹配（55）"))
  await click(button("复制已选邮箱（1）"))
  assert.equal(copied, "57@example.org")
  await click(button("选择全部匹配（55）"))
  await click(button("只看已选"))
  assert.equal(button("只看已选").getAttribute("aria-pressed"), "true")
  await search("lead")
  await click(byLabel("选择联系人 54@example.org"))
  assert.ok(document.body.textContent.includes("已选联系人中没有匹配项"))
  assert.ok(!byLabel("选择联系人 54@example.org"))
  await click(byLabel("清空搜索"))
  await click(button("下一页"))
  assert.ok(byLabel("选择联系人 57@example.org"))
  assert.ok(!byLabel("选择联系人 56@example.org"))
  await click(document.querySelector("[role=checkbox][id]"))
  assert.equal(byLabel("联系人分页"), null)
  await click(button("复制已选邮箱（50）"))
  assert.equal(
    copied,
    items
      .slice(0, 50)
      .map((row) => row.email)
      .join(", ")
  )
  await click(button("清空选择"))
  assert.equal(button("只看已选"), undefined)
  assert.ok(byLabel("联系人分页"))
  await click(byLabel("选择联系人 0@example.org"))
  assert.equal(button("只看已选").getAttribute("aria-pressed"), "false")
})

test("export requires a new review and note consent if the directory changes at the same count", async (t) => {
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
  })
  let download
  t.mock.method(URL, "createObjectURL", (file) => {
    download = file
    return "blob:contacts"
  })
  t.mock.method(window.HTMLAnchorElement.prototype, "click", () => {})
  const person = { id: "one", email: "first@example.org", name: "First", note: "old" }
  const render = (item) =>
    act(async () => root.render(createElement(ContactsSection, { items: [item] })))
  const notes = () => document.querySelector("[role=dialog] [role=checkbox]")
  await render(person)
  await click(button("导出"))
  await click(notes())
  await render({ ...person })
  assert.equal(notes().getAttribute("aria-checked"), "true")
  await render({ ...person, note: "confidential" })
  assert.ok(button("重新核对"))
  assert.ok(notes().disabled)
  assert.equal(button("下载 vCard (.vcf)"), undefined)
  await render({ ...person, id: "two", email: "second@example.org", note: "confidential" })
  assert.equal(download, undefined)
  assert.ok(
    document.querySelector("[role=dialog] details").textContent.includes("second@example.org")
  )
  await click(button("重新核对"))
  assert.equal(notes().getAttribute("aria-checked"), "false")
  await click(button("下载 vCard (.vcf)"))
  const content = await download.text()
  assert.ok(content.includes("EMAIL:second@example.org"))
  assert.ok(!content.includes("confidential"))
  await click(button("导出"))
  await click(notes())
  await click(button("下载 vCard (.vcf)"))
  assert.ok((await download.text()).includes("NOTE:confidential"))
})

test("CSV download respects selection, requires fresh note consent and escapes spreadsheet cells", async (t) => {
  const { readContactFile } = await import("@/lib/profile-contact-import")
  const root = createRoot(document.getElementById("root"))
  t.after(async () => act(async () => root.unmount()))
  let download, filename
  t.mock.method(URL, "createObjectURL", (file) => {
    download = file
    return "blob:csv"
  })
  t.mock.method(window.HTMLAnchorElement.prototype, "click", function () {
    filename = this.download
  })
  const selected = { name: '=1+1,"测试"', email: "+first@example.org", note: "@start\nnext,field" }
  const render = (person) =>
    act(async () =>
      root.render(
        createElement(ContactsSection, {
          items: [
            { id: "one", ...person },
            { id: "two", email: "other@example.org", name: "Other" },
          ],
        })
      )
    )
  const notes = () => document.querySelector("[role=dialog] [role=checkbox]")
  const save = () => button("下载 CSV (.csv)")
  await render(selected)
  await click(document.querySelector('[role=checkbox][aria-label$="first@example.org"]'))
  await click(button("导出已选"))
  assert.ok(save())
  await click(notes())
  await render({ ...selected, note: "changed" })
  assert.equal(save(), undefined)
  await click(button("重新核对"))
  await click(save())
  assert.equal(filename, "blue-mail-contacts.csv")
  assert.equal(download.type, "text/csv;charset=utf-8")
  assert.deepEqual([...new Uint8Array(await download.slice(0, 3).arrayBuffer())], [239, 187, 191])
  assert.equal(await download.text(), '姓名,邮箱\r\n"\'=1+1,""测试""","\'+first@example.org"\r\n')
  const reimport = () => readContactFile(new File([download], filename))
  assert.deepEqual(await reimport(), { items: [{ ...selected, note: "" }], skipped: 0 })
  await render(selected)
  await click(button("导出已选"))
  await click(notes())
  await click(save())
  assert.ok((await download.text()).includes('"\'@start\r\nnext,field"'))
  assert.deepEqual(await reimport(), { items: [selected], skipped: 0 })
})

test("CSV treats formula-like prefixes as text without losing apostrophes or changing unrelated columns", async () => {
  const { contactsToCsv } = await import("@/lib/profile-contact-csv")
  const { readContactFile } = await import("@/lib/profile-contact-import")
  const read = (text) => readContactFile(new File([text], "contacts.csv"))
  for (const prefix of ["=", "+", "-", "@", "＝", "＋", "－", "＠", "'", "'="]) {
    const draft = { name: prefix + "sample", email: "-mail@example.org", note: prefix + "text" }
    const content = contactsToCsv([draft], true)
    assert.ok(
      content.includes("\"'" + draft.name + '","\'-mail@example.org","\'' + draft.note + '"')
    )
    assert.deepEqual(await read(content), { items: [draft], skipped: 0 })
  }
  const thirdParty = await read("Email,Name\ntest@example.org,'=literal")
  assert.equal(thirdParty.items[0].name, "'=literal")
})
