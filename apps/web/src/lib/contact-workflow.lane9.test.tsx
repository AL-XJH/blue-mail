// NODE_PATH=<jsdom dependencies> node --import ./scripts/dom/setup.mjs --test src/lib/contact-workflow.lane9.test.tsx
import assert from "node:assert/strict"
import { after, test, type TestContext } from "node:test"
import { QueryClient } from "@tanstack/react-query"
import { act } from "react"
import { createRoot } from "react-dom/client"
import ContactsSection from "../components/profile-contacts"
import { api, type Contact } from "./api"
import { contactSuggestions, replaceCurrentRecipient, reviewRecipients } from "./compose-recipients"
import { writeContact } from "./profile-cache"

const initial: Contact = {
  id: "desk",
  email: "desk@example.test",
  name: "Accounts",
  note: "existing note",
  createdAt: "2026-01-01T00:00:00Z",
}
const other = {
  ...initial,
  id: "field",
  name: "Field",
  email: "field@example.test",
  note: "unrelated",
}
const originalFormData = globalThis.FormData
globalThis.FormData = window.FormData
after(() => {
  globalThis.FormData = originalFormData
  window.close()
})

function element<T extends HTMLElement>(selector: string) {
  const node = document.querySelector<T>(selector)
  assert.ok(node, selector)
  return node
}
function button(label: string) {
  const node = [...document.querySelectorAll("button")].find(
    (b) => b.textContent === label || b.getAttribute("aria-label") === label
  )
  assert.ok(node, label)
  return node
}
async function click(node: HTMLButtonElement) {
  assert.ok(!node.matches(":disabled"))
  await act(async () => node.click())
}
function directory(t: TestContext, onSave: (form: FormData) => Promise<boolean>) {
  const root = createRoot(element("#root"))
  t.after(async () => {
    await act(async () => root.unmount())
  })
  return async (items: Contact[], loading = false) => {
    await act(async () =>
      root.render(
        <ContactsSection
          items={items}
          loading={loading}
          failed={false}
          pending={false}
          onRetry={() => assert.fail("unexpected retry")}
          onSave={onSave}
          onCopy={() => assert.fail("unexpected copy")}
          onDelete={async () => assert.fail("unexpected delete")}
        />
      )
    )
  }
}

test("duplicate autofill opens the original record and only a confirmed retry changes composer suggestions", async (t) => {
  const client = new QueryClient()
  t.after(() => client.clear())
  client.setQueryData(["contacts"], { items: [initial, other] })
  const items = () => client.getQueryData<{ items: Contact[] }>(["contacts"])!.items
  const updated = { ...initial, name: 'Billing, "East"', note: "new note" }
  const requests: unknown[] = []
  let release!: (r: Response) => void
  const pending = new Promise<Response>((resolve) => {
    release = resolve
  })
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    requests.push([path, init.method, JSON.parse(String(init.body))])
    return requests.length === 1 ? pending : Response.json(updated)
  })
  const failures: unknown[] = []
  const render = directory(t, async (form) => {
    try {
      await writeContact(client, () =>
        api.createContact({
          name: String(form.get("name")),
          email: String(form.get("email")),
          note: String(form.get("note")),
        })
      )
      return true
    } catch (error) {
      failures.push(error)
      return false
    }
  })
  await render(items())
  assert.deepEqual(contactSuggestions(items(), "acc"), [initial])
  const draft = element<HTMLInputElement>('#root input[name="name"]')
  await act(async () => {
    Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, "value")!.set!.call(
      draft,
      "Unsaved person"
    )
    draft.dispatchEvent(new window.Event("input", { bubbles: true }))
  })
  // Autofill did not dispatch input. Submit must recheck before the upsert.
  element<HTMLInputElement>('#root input[name="email"]').value = initial.email.toUpperCase()
  await click(button("保存联系人"))
  assert.equal(requests.length, 0)
  const email = element<HTMLInputElement>('[role="dialog"] input[name="email"]')
  const name = element<HTMLInputElement>('[role="dialog"] input[name="name"]')
  const note = element<HTMLTextAreaElement>('[role="dialog"] textarea')
  assert.equal(email.readOnly, true)
  assert.deepEqual(
    [email.value, name.value, note.value],
    [initial.email, initial.name, initial.note]
  )
  name.value = updated.name
  note.value = updated.note
  const save = button("保存修改")
  await act(async () => {
    save.click()
    save.click()
  })
  assert.equal(requests.length, 1)
  await act(async () => release(Response.json({ id: initial.id, email: initial.email })))
  assert.equal(failures.length, 1)
  assert.equal(note.isConnected, true)
  assert.equal(note.value, updated.note)
  assert.deepEqual(contactSuggestions(items(), "acc"), [initial])
  assert.deepEqual(contactSuggestions(items(), "bill"), [])
  await click(save)
  const expected = [
    "/api/me/contacts",
    "POST",
    { email: initial.email, name: updated.name, note: updated.note },
  ]
  assert.deepEqual(requests, [expected, expected])
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.equal(draft.value, "Unsaved person")
  assert.deepEqual(items(), [updated, other])
  assert.deepEqual(contactSuggestions(items(), "acc"), [])
  const suggestions = contactSuggestions(items(), "bill")
  assert.deepEqual(suggestions, [updated])
  const to = replaceCurrentRecipient("field@example.test, bill", suggestions[0])
  const review = reviewRecipients({ to, cc: "", bcc: "" })
  assert.deepEqual(
    review.map((row) => row.address),
    [other.email, '"Billing, \\"East\\"" <desk@example.test>']
  )
  assert.ok(review.every((row) => row.valid && !row.duplicate))
})

test("retry exports the refreshed selection and never carries note consent into another download", async (t) => {
  const render = directory(t, async () => assert.fail("unexpected save"))
  const refreshed = { ...initial, name: "财务,东区", note: "第一行\n第二行;跟进" }
  const downloads: Blob[] = []
  const links: string[][] = []
  let attempts = 0
  t.mock.method(URL, "createObjectURL", (file: Blob) => {
    if (++attempts === 1) throw new Error("temporary blob failure")
    downloads.push(file)
    return "blob:contacts-" + attempts
  })
  t.mock.method(window.HTMLAnchorElement.prototype, "click", function (this: HTMLAnchorElement) {
    links.push([this.href, this.download])
  })
  const download = () => button("下载 vCard (.vcf)")
  const notes = () => element<HTMLButtonElement>('[role="dialog"] [role="checkbox"]')
  await render([initial, other])
  await click(button("选择联系人 " + initial.email))
  await click(button("导出已选"))
  await click(notes())
  await click(download())
  assert.equal(element('[role="dialog"] [role="alert"]').textContent, "导出失败，请重试")
  assert.equal(links.length, 0)
  await render([initial, other], true)
  assert.equal(download().disabled, true)
  await render([refreshed, other])
  assert.equal(notes().getAttribute("aria-checked"), "false")
  assert.equal(notes().disabled, true)
  await click(button("重新核对"))
  assert.equal(notes().getAttribute("aria-checked"), "false")
  await click(notes())
  assert.equal(notes().getAttribute("aria-checked"), "true")
  await click(download())
  assert.deepEqual(links, [["blob:contacts-2", "LapisMail-contacts.vcf"]])
  assert.equal(downloads[0].type, "text/vcard;charset=utf-8")
  assert.deepEqual((await downloads[0].text()).split("\r\n"), [
    "BEGIN:VCARD",
    "VERSION:4.0",
    "FN:财务\\,东区",
    "EMAIL:" + initial.email,
    "NOTE:第一行\\n第二行\\;跟进",
    "END:VCARD",
    "",
  ])
  await click(button("导出已选"))
  assert.equal(notes().getAttribute("aria-checked"), "false")
  assert.equal(document.querySelector('[role="dialog"] [role="alert"]'), null)
  await click(notes())
  // If the last selected contact vanishes, an open dialog must not silently switch to all contacts.
  await render([other])
  assert.equal(document.querySelector('[role="dialog"]'), null)
  assert.equal(attempts, 2)
  await click(button("导出"))
  assert.equal(notes().getAttribute("aria-checked"), "false")
  await click(download())
  assert.equal(links.length, 2)
  assert.deepEqual((await downloads[1].text()).split("\r\n"), [
    "BEGIN:VCARD",
    "VERSION:4.0",
    "FN:Field",
    "EMAIL:" + other.email,
    "END:VCARD",
    "",
  ])
})
