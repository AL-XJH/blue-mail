import { test } from "node:test"
import assert from "node:assert/strict"
import { button, click } from "./setup.mjs"
const { readContactFile } = await import("@/lib/profile-contact-import")
const { contactsToVCard } = await import("@/lib/contact-vcard")
const file = (text) => new File([text], "contacts.vcf")
const first = {
  email: "a@example.org",
  name: "李,四;\\🌟".repeat(8),
  note: "One\nEND:VCARD\nBEGIN:VCARD\nEMAIL:other@example.org\\n",
}
const second = { email: "b@example.org", name: "Second", note: "two" }

test("Blue Mail cards round-trip folded Unicode, escaped text and multiline notes", async () => {
  const items = [first, second]
  const exported = contactsToVCard(items, true)
  assert.deepEqual(await readContactFile(file("\ufeff" + exported)), { items, skipped: 0 })
  assert.deepEqual(
    (await readContactFile(file(contactsToVCard(items)))).items,
    items.map((item) => ({ ...item, note: "" }))
  )
})

test("duplicate, conflicting, ambiguous, oversized and unsafe cards do not become new contacts", async () => {
  const plain =
    "BEGIN:VCARD\nVERSION:3.0\nitem1.EMAIL;TYPE=WORK:C@example.org\nPHOTO:https://example.org/unused\nEND:VCARD\n"
  const exported = contactsToVCard(
    [
      first,
      first,
      second,
      { ...second, name: "different" },
      { ...first, email: "bad@-example.org" },
      { ...second, name: "A\u200bB" },
      { ...first, note: "x".repeat(2001) },
    ],
    true
  )
  const multiple = plain.replace("PHOTO:", "EMAIL:second@example.org\nPHOTO:")
  const unsupported = plain.replace("TYPE=WORK", "ENCODING=QUOTED-PRINTABLE")
  assert.deepEqual(await readContactFile(file(exported + multiple + unsupported + plain)), {
    items: [first, { email: "c@example.org", name: "c@example.org", note: "" }],
    skipped: 8,
  })
})

test("reject incomplete, excessive or non-UTF-8 files before allowing a partial import", async () => {
  const one = contactsToVCard([first])
  for (const bad of [
    "",
    "not a card",
    one + "BEGIN:VCARD",
    "BEGIN:VCARD\n" + one,
    one + "END:VCARD",
  ]) {
    await assert.rejects(readContactFile(file(bad)), /完整名片/)
  }
  await assert.rejects(readContactFile(file(new Uint8Array([0xff]))), /UTF-8/)
  await assert.rejects(readContactFile(file(one.repeat(501))), /500/)
  await assert.rejects(readContactFile({ size: 2097153 }), /2 MB/)
})

import { setTimeout as delay } from "node:timers/promises"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { MemoryRouter } from "react-router-dom"
Object.defineProperty(globalThis, "localStorage", { value: window.localStorage })
window.matchMedia = () => Object.assign(new window.EventTarget(), { matches: true })
const { ProfilePage } = await import("@/pages/profile")
const { api } = await import("@/lib/api")
const { startAuthSession } = await import("@/lib/auth-session")
const third = { name: "Third", email: "c@example.org", note: "three" }
const record = (draft) => ({
  ...draft,
  id: "ctc-" + draft.email[0],
  createdAt: "2026-01-02T03:04:05Z",
})
const dialog = () => document.querySelector("[role=dialog]")
const byLabel = (label) => dialog().querySelector('[aria-label="' + label + '"]')
async function waitFor(check) {
  for (let i = 0; i < 150 && !check(); i++) await act(async () => delay(10))
  assert.ok(check())
}
async function pickFile(items) {
  await chooseFile(file(contactsToVCard(items, true)))
}
async function chooseFile(upload) {
  const input = dialog().querySelector("input[type=file]")
  Object.defineProperty(input, "files", {
    configurable: true,
    value: [upload],
  })
  await act(async () => input.dispatchEvent(new Event("change", { bubbles: true })))
}
async function mount(t, existing = []) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60000, gcTime: Infinity } },
  })
  const root = createRoot(document.getElementById("root"))
  t.after(async () => {
    await act(async () => root.unmount())
    client.clear()
  })
  t.mock.method(api, "me", async () => ({
    user: {
      id: "u",
      role: "user",
      displayName: "Test",
      email: "test@example.org",
      permissions: ["mail.contacts.manage"],
    },
  }))
  const server = {
    rows: existing.map(record),
    reads: 0,
    writes: [],
    respond: (row) => Response.json(row),
  }
  t.mock.method(globalThis, "fetch", async (url, options) => {
    assert.equal(url, "/api/me/contacts")
    if (options.method === "POST") {
      const draft = JSON.parse(options.body)
      server.writes.push(draft)
      const row = record(draft)
      server.rows.push(row)
      return server.respond(row)
    }
    server.reads++
    return Response.json({ items: server.rows })
  })
  await act(async () =>
    root.render(
      h(
        QueryClientProvider,
        { client },
        h(MemoryRouter, { initialEntries: ["/profile?tab=contacts"] }, h(ProfilePage))
      )
    )
  )
  await waitFor(() => button("导入 vCard 或 CSV") && !button("导入 vCard 或 CSV").disabled)
  await click(button("导入 vCard 或 CSV"))
  await waitFor(() => dialog()?.querySelector("input[type=file]"))
  return { server, client, root }
}

test("preview stays local, skips existing and newly taken addresses, and omits notes by default", async (t) => {
  const { server, client } = await mount(t, [third])
  await pickFile([first, second, third, first])
  assert.ok(dialog().textContent.includes("可新增 2 人，已有 1 人，重复或格式不支持 1 条"))
  assert.equal(byLabel("导入 c@example.org"), null)
  assert.equal(server.reads, 1)
  assert.deepEqual(server.writes, [])
  server.rows.push(record({ ...second, name: "Already added" }))
  await click(button("导入已选（2）"))
  await waitFor(() => dialog().textContent.includes("导入完成，新增 1 人，跳过已有邮箱 1 个"))
  assert.equal(server.reads, 2)
  assert.deepEqual(server.writes, [{ ...first, note: "" }])
  assert.equal(client.getQueryData(["contacts"]).items.length, 3)
  await waitFor(() => button("导入已选（0）")?.disabled)
  await pickFile([first, second, third])
  assert.ok(button("导入已选（0）").disabled)
  assert.equal(server.writes.length, 1)
})

test("choose rows and notes, stop after an in-flight request, then resume only outstanding rows", async (t) => {
  const { server } = await mount(t)
  const gate = Promise.withResolvers()
  server.respond = async (row) => {
    await gate.promise
    return Response.json(row)
  }
  await pickFile([first, second, third])
  await click(byLabel("导入 b@example.org"))
  await click(
    [...dialog().querySelectorAll("label")].find((node) => node.textContent === "同时导入备注")
  )
  assert.ok(dialog().textContent.includes(first.note))
  await click(button("导入已选（2）"))
  await waitFor(() => button("停止后续导入"))
  assert.deepEqual(server.writes, [first])
  await click(button("停止后续导入"))
  await act(async () => gate.resolve())
  await waitFor(() => dialog().textContent.includes("已停止，导入 1 人"))
  assert.deepEqual(server.writes, [first])
  await waitFor(() => button("导入已选（1）") && !button("导入已选（1）").disabled)
  await click(button("导入已选（1）"))
  await waitFor(() => dialog().textContent.includes("导入完成"))
  assert.deepEqual(server.writes, [first, third])
})

test("an ambiguous receipt stops the batch and rechecks the directory before retry", async (t) => {
  const { server } = await mount(t)
  server.respond = (row) => Response.json({ ...row, email: "wrong@example.org" })
  await pickFile([first, second])
  await click(button("导入已选（2）"))
  await waitFor(() => dialog().textContent.includes("导入已暂停") && button("导入已选（1）"))
  assert.equal(server.reads, 3)
  assert.deepEqual(server.writes, [{ ...first, note: "" }])
  server.respond = (row) => Response.json(row)
  await click(button("导入已选（1）"))
  await waitFor(() => dialog().textContent.includes("导入完成"))
  assert.deepEqual(
    server.writes.map((row) => row.email),
    [first.email, second.email]
  )
})

test("closing the import on logout never sends the next contact or replaces the next directory", async (t) => {
  const { server, client, root } = await mount(t)
  const gate = Promise.withResolvers()
  server.respond = async (row) => {
    await gate.promise
    return Response.json(row)
  }
  await pickFile([first, second])
  await click(button("导入已选（2）"))
  await waitFor(() => server.writes.length)
  await act(async () => root.render(null))
  await act(async () => {
    startAuthSession(client)
    client.setQueryData(["contacts"], { items: [record(third)] })
    gate.resolve()
    await delay(10)
  })
  assert.equal(server.writes.length, 1)
  assert.deepEqual(client.getQueryData(["contacts"]), { items: [record(third)] })
  assert.equal(client.getQueryState(["contacts"]).isInvalidated, false)
})

const csv = (text) => new File([text], "通讯录.CSV", { type: "text/csv" })

test("CSV maps columns by header and keeps quoted notes, punctuation and embedded rows together", async () => {
  const upload = csv(
    "\ufeffEmail,unused,Notes,Name\r\n" +
      ' A@Example.org ,ignore,"first, ""line""\r\nother@example.org,,,X","李,四"\r\n' +
      "\r\nb@example.org,,,\r\n"
  )
  assert.deepEqual(await readContactFile(upload), {
    items: [
      { email: first.email, name: "李,四", note: 'first, "line"\nother@example.org,,,X' },
      { email: second.email, name: second.email, note: "" },
    ],
    skipped: 0,
  })
  assert.deepEqual(
    await readContactFile(csv("First Name,Last Name,E-mail Address\nA,B,a@example.org")),
    {
      items: [{ name: "A B", email: first.email, note: "" }],
      skipped: 0,
    }
  )
})

test("CSV shares validation and conflict handling with vCard and rejects broken file structure", async () => {
  const rows = [
    "姓名,邮箱,备注",
    "A,a@example.org,one",
    "A,A@example.org,one",
    "B,b@example.org,two",
    "B,B@example.org,changed",
    "C,c@-example.org,three",
    "D\u200b,d@example.org,four",
    "E,e@example.org," + "x".repeat(2001),
  ]
  assert.deepEqual(await readContactFile(csv(rows.join("\n"))), {
    items: [{ email: first.email, name: "A", note: "one" }],
    skipped: 6,
  })
  for (const bad of [
    "Name,Note\nA,a@example.org",
    "邮箱,Email\na@example.org,b@example.org",
    "Name,Email,姓名\nA,a@example.org,B",
    "Email\n\n",
    'Email,Name\na@example.org,"open',
    'Email,Name\na@example.org,"finished"oops',
    'Email,Name\na@example.org,b"c',
    "Email,Name\na@example.org,A\nb@example.org,B,C",
    "Email,Name\na@example.org,A\nb@example.org",
    "Email" + ",".repeat(50000),
  ])
    await assert.rejects(readContactFile(csv(bad)), /CSV/)
  await assert.rejects(readContactFile(csv("Email\n" + "a@example.org\n".repeat(501))), /500/)
  await assert.rejects(readContactFile(csv(new Uint8Array([0xff]))), /UTF-8/)
})

test("CSV preview is local, resets note consent and only saves new selected addresses once", async (t) => {
  const { server } = await mount(t, [third])
  assert.match(dialog().querySelector("input[type=file]").accept, /[.]csv/)
  const upload = csv(
    "姓名,邮箱,备注\nA,a@example.org,private\nSecond,b@example.org,two\nThird,c@example.org,three"
  )
  const notes = () =>
    [...dialog().querySelectorAll("label")].find((node) => node.textContent === "同时导入备注")
  await chooseFile(upload)
  await click(notes())
  assert.ok(dialog().textContent.includes("private"))
  await chooseFile(csv("Email\na@example.org\ninvalid,extra"))
  assert.match(dialog().querySelector('[role="alert"]').textContent, /CSV/)
  assert.ok(button("导入已选（0）").disabled)
  await chooseFile(upload)
  assert.ok(!dialog().textContent.includes("private"))
  assert.equal(byLabel("导入 c@example.org"), null)
  assert.equal(server.reads, 1)
  assert.deepEqual(server.writes, [])
  await click(byLabel("导入 a@example.org"))
  await click(button("导入已选（1）"))
  await waitFor(() => dialog().textContent.includes("导入完成"))
  assert.deepEqual(server.writes, [{ ...second, note: "" }])
  await chooseFile(upload)
  await click(notes())
  await click(button("导入已选（1）"))
  await waitFor(() => dialog().textContent.includes("导入完成") && button("导入已选（0）"))
  assert.deepEqual(server.writes, [
    { ...second, note: "" },
    { name: "A", email: first.email, note: "private" },
  ])
})
