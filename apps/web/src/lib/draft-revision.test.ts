import assert from "node:assert/strict"
import { test } from "node:test"
import { api } from "./api"
import { DraftRevision } from "./draft-revision"
import { ApiError } from "./ui-errors"

const payload = {
  mailboxId: "box",
  to: ["Alice <alice@EXAMPLE.ORG>", "alice@example.org"],
  cc: [],
  bcc: [],
  subject: " Subject ",
  text: "my text",
  html: "<p>my text</p>",
}
const receipt = {
  id: "d",
  mailboxId: "box",
  folder: "Drafts",
  imapModseq: 12,
  to: ["alice@example.org"],
  cc: [],
  subject: "Subject",
  bodyText: "my text",
}

for (const id of ["d", ""]) {
  test(
    "undo after an uncertain " + (id ? "update" : "creation") + " still requires saving",
    async () => {
      const version = id ? 11 : undefined
      const rejected = async () => {
        throw new ApiError(413, "too large")
      }
      for (const error of [new Error("offline"), new ApiError(500, "reload failed")]) {
        const revision = new DraftRevision(version)
        await assert.rejects(revision.save(rejected, payload, id))
        assert.equal(revision.canReuseSnapshot, true)
        await assert.rejects(
          revision.save(
            async () => {
              throw error
            },
            payload,
            id
          )
        )
        assert.equal(revision.canReuseSnapshot, false)
        assert.deepEqual(revision.planSave(), { baseModseq: version })
        await assert.rejects(revision.save(rejected, payload, id))
        assert.equal(revision.canReuseSnapshot, false)
        assert.equal(await revision.save(async () => receipt, payload, id), receipt)
        assert.equal(revision.canReuseSnapshot, true)
      }
    }
  )
}

test("a mismatched receipt cannot make a reverted edit clean", async () => {
  const revision = new DraftRevision(11)
  await assert.rejects(revision.save(async () => ({ ...receipt, id: "wrong" }), payload, "d"))
  assert.equal(revision.canReuseSnapshot, false)
  assert.deepEqual(revision.planSave(), { baseModseq: 11 })
  revision.markConflict()
  assert.equal(revision.planSave(), null)
  assert.equal(revision.canReuseSnapshot, false)
})

test("updates and explicit overwrites require a version newer than the submitted baseline", async () => {
  for (const override of [false, true]) {
    const revision = new DraftRevision(10)
    if (override) revision.markConflict()
    const base = revision.planSave(override ? 15 : undefined)!.baseModseq!
    for (const imapModseq of [base - 1, base]) {
      await assert.rejects(
        revision.save(
          async () => ({ ...receipt, imapModseq }),
          { ...payload, baseModseq: base },
          "d"
        ),
        /无法确认草稿版本/
      )
      assert.equal(revision.conflicted, override)
      assert.equal(revision.confirmedVersion, override ? undefined : 10)
      assert.equal(revision.canReuseSnapshot, false)
    }
    const saved = { ...receipt, imapModseq: base + 3 }
    assert.equal(
      await revision.save(async () => saved, { ...payload, baseModseq: base }, "d"),
      saved
    )
    assert.equal(revision.confirmedVersion, base + 3)
    assert.equal(revision.canReuseSnapshot, true)
  }
})

test("a concurrent write read back after saving cannot authorize updates or cleanup", async () => {
  for (const change of [
    { to: ["other@example.org"] },
    { cc: ["other@example.org"] },
    { bcc: ["hidden@example.org"] },
    { subject: "different subject" },
    { bodyText: "your text" },
    { bodyText: undefined },
  ]) {
    const revision = new DraftRevision(10)
    const newer = { ...receipt, ...change }
    await assert.rejects(
      revision.save(async () => newer, payload, "d"),
      /无法确认草稿内容/
    )
    assert.equal(revision.planSave(), null)
    assert.equal(revision.confirmedVersion, undefined)
    assert.equal(revision.canReuseSnapshot, false)
    const override = { ...payload, baseModseq: newer.imapModseq }
    const saved = { ...receipt, imapModseq: 13 }
    assert.equal(await revision.save(async () => saved, override, "d"), saved)
    assert.equal(revision.confirmedVersion, 13)
  }
})

test("an incomplete create receipt cannot confirm an attachment upload", async () => {
  const revision = new DraftRevision()
  const attachments = [{ filename: "a", contentType: "text/plain", contentBase64: "YQ==" }]
  await assert.rejects(revision.save(async () => receipt, { ...payload, attachments }, ""))
  assert.equal(revision.planSave(), null)
  assert.equal(revision.canReuseSnapshot, false)
})

test("a conflicting create cannot retry an unconditional update under the original token", async () => {
  for (const conflict of [false, true]) {
    const revision = new DraftRevision()
    const input = { ...payload, clientToken: "original" }
    const create = async () => {
      if (conflict) throw new ApiError(409, "conflict")
      return { ...receipt, bodyText: "concurrent edit" }
    }
    await assert.rejects(revision.save(create, input, ""))
    assert.equal(revision.requiresCopy, true)
    assert.equal(revision.scheduleProtected, false)
    assert.equal(revision.planSave(12), null)
    assert.equal(revision.confirm(receipt, "box", ""), false)
    await assert.rejects(revision.save(async () => assert.fail(), input, ""), /另存/)
    const copy = new DraftRevision()
    await copy.save(async () => receipt, { ...input, clientToken: "copy" }, "")
    assert.equal(copy.confirmedVersion, 12)
  }
})

test("a successful create without a trustworthy identity cannot replay its token", async () => {
  for (const change of [
    { id: " " },
    { id: "draft/other" },
    { id: ".." },
    { mailboxId: "other" },
    { folder: "Trash" },
    { imapModseq: Number.MAX_SAFE_INTEGER + 1 },
  ]) {
    const revision = new DraftRevision()
    const input = { ...payload, clientToken: "created" }
    let calls = 0
    const create = async () => {
      calls++
      return { ...receipt, ...change }
    }
    await assert.rejects(revision.save(create, input, ""), /无法确认草稿版本/)
    assert.equal(revision.planSave(), null)
    await assert.rejects(revision.save(create, input, ""), /另存/)
    assert.equal(calls, 1)
  }
})

test("an update conflict still permits a version-checked explicit overwrite", async () => {
  const revision = new DraftRevision(10)
  await assert.rejects(revision.save(async () => { throw new ApiError(409, "conflict") }, payload, "d"))
  assert.equal(revision.conflicted, true)
  assert.equal(revision.requiresCopy, false)
  assert.equal(revision.planSave(), null)
  assert.deepEqual(revision.planSave(11), { baseModseq: 11 })
})

test("draft receipts accept server defaults and derived text for HTML-only drafts", async () => {
  for (const [subject, stored] of [
    [" \t", "(无主题)"],
    ["A\nB", "A B"],
    ["=?UTF-8?B?QQ==?=", "A"],
  ]) {
    const revision = new DraftRevision()
    const saved = { ...receipt, subject: stored }
    const input = { ...payload, subject, text: "", attachments: [] }
    assert.equal(await revision.save(async () => saved, input, ""), saved)
  }
})

test("a same-count attachment swap cannot confirm a draft revision", async () => {
  const contentType = "text/plain"
  const long = "信".repeat(70) + ".txt"
  const input = {
    ...payload,
    attachments: [
      { filename: long, contentType, contentBase64: "YWJj" },
      { filename: "a.txt", contentType, contentBase64: "YQ==" },
      { filename: "dir\\a\u202e.txt", contentType, contentBase64: "YWI=" },
    ],
  }
  const first = {
    id: "1",
    messageId: "d",
    filename: "a.txt",
    sizeBytes: 2,
    contentType,
    createdAt: "",
  }
  const attachments = [
    first,
    { ...first, id: "2", sizeBytes: 1 },
    { ...first, id: "3", filename: "信".repeat(65) + ".txt", sizeBytes: 3 },
  ]
  const saved = { ...receipt, attachments }
  const revision = new DraftRevision(11)
  assert.equal(await revision.save(async () => saved, input, "d"), saved)
  for (const change of [
    { filename: "b.txt" },
    { sizeBytes: 1 },
    { id: "2" },
    { messageId: "other" },
  ]) {
    const changed = { ...receipt, attachments: [{ ...first, ...change }, ...attachments.slice(1)] }
    const other = new DraftRevision(11)
    await assert.rejects(
      other.save(async () => changed, input, "d"),
      /无法确认草稿内容/
    )
    assert.equal(other.conflicted, true)
    assert.equal(other.confirmedVersion, undefined)
  }
})

test("a non-JSON 2xx draft creation cannot trigger a blind same-token autosave", async (t) => {
  const prior = Object.getOwnPropertyDescriptor(globalThis, "window")
  Object.defineProperty(globalThis, "window", { configurable: true, value: globalThis })
  t.after(() => {
    if (prior) Object.defineProperty(globalThis, "window", prior)
    else Reflect.deleteProperty(globalThis, "window")
  })
  const request = t.mock.method(globalThis, "fetch", async () => new Response("not JSON", { status: 201 }))
  const input = { ...payload, clientToken: "original" }
  const revision = new DraftRevision()
  const save = () => revision.save(() => api.saveDraft(input), input, "")
  await assert.rejects(save(), (error) => error instanceof ApiError && error.status === 0)
  assert.equal(revision.requiresCopy, true)
  await assert.rejects(save(), /另存/)
  assert.equal(request.mock.callCount(), 1)
  const update = new DraftRevision(10)
  await assert.rejects(update.save(() => api.saveDraft(input, "d"), input, "d"))
  assert.deepEqual(update.planSave(), { baseModseq: 10 })
  assert.equal(update.canReuseSnapshot, false)
})
