import assert from "node:assert/strict"
import { test } from "node:test"
import { api } from "./api"
import { DraftRevision, settleDraftBeforeClose } from "./draft-revision"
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

test("lost create responses cannot replay a token against another window's draft", async () => {
  const input = { ...payload, clientToken: "original" }
  for (const error of [
    new TypeError("network error"),
    new DOMException("timeout", "TimeoutError"),
    new ApiError(500, "failed to load saved draft"),
  ]) {
    const revision = new DraftRevision()
    let calls = 0
    const create = async () => {
      // A retry with this token would update the committed draft without a version check.
      if (++calls === 1) throw error
      return receipt
    }
    await assert.rejects(revision.save(create, input, ""), error)
    assert.equal(revision.planSave(), null)
    assert.equal(revision.canReuseSnapshot, false)
    await assert.rejects(revision.save(create, input, ""), /另存/)
    assert.equal(calls, 1)

    const update = new DraftRevision(11)
    await assert.rejects(
      update.save(
        async () => {
          throw error
        },
        input,
        "d"
      ),
      error
    )
    assert.deepEqual(update.planSave(), { baseModseq: 11 })
  }
})

test("an explicitly rejected creation can reuse its token after correction", async () => {
  const revision = new DraftRevision()
  const input = { ...payload, clientToken: "original" }
  const reject = async () => {
    throw new ApiError(413, "too large")
  }
  await assert.rejects(revision.save(reject, input, ""))
  assert.equal(revision.requiresCopy, false)
  assert.equal(await revision.save(async () => receipt, input, ""), receipt)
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
    await assert.rejects(
      revision.save(async () => assert.fail(), input, ""),
      /另存/
    )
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
  await assert.rejects(
    revision.save(
      async () => {
        throw new ApiError(409, "conflict")
      },
      payload,
      "d"
    )
  )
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
  const request = t.mock.method(
    globalThis,
    "fetch",
    async () => new Response("not JSON", { status: 201 })
  )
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

const originalFile = {
  id: "a",
  messageId: "d",
  filename: "a.txt",
  sizeBytes: 1,
  contentType: "text/plain",
  createdAt: "",
}

test("body-only saves cannot adopt a concurrent attachment change or authorize cleanup", async () => {
  for (const attachments of [[], [{ ...originalFile, id: "b" }], [originalFile, originalFile]]) {
    const revision = new DraftRevision(11, ["a"])
    await assert.rejects(
      revision.save(async () => ({ ...receipt, attachments }), payload, "d"),
      /附件/
    )
    assert.equal(revision.requiresCopy, true)
    assert.equal(revision.confirmedVersion, undefined)
    assert.equal(revision.planSave(12), null)
  }
})

test("overwriting a conflict stops before writing if another window added a file", () => {
  const revision = new DraftRevision(10)
  revision.markConflict()
  assert.equal(
    revision.verifyPreservedAttachments({ ...receipt, attachments: [originalFile] }),
    false
  )
  assert.equal(revision.planSave(12), null)
  assert.equal(revision.requiresCopy, true)
})

test("confirmed uploads establish the file identities for later body-only saves", async () => {
  const revision = new DraftRevision()
  const files = [originalFile, { ...originalFile, id: "b" }]
  const upload = { filename: "a.txt", contentType: "text/plain", contentBase64: "YQ==" }
  await revision.save(
    async () => ({ ...receipt, attachments: files }),
    {
      ...payload,
      attachments: [upload, upload],
    },
    ""
  )
  const updated = { ...receipt, imapModseq: 13, attachments: [...files].reverse() }
  await revision.save(async () => updated, payload, "d")
  assert.equal(revision.confirmedVersion, 13)
  await assert.rejects(
    revision.save(async () => ({ ...receipt, imapModseq: 14 }), payload, "d"),
    /附件/
  )
  assert.equal(revision.confirmedVersion, undefined)
})

test("closing a failed pending autosave cannot enqueue a duplicate save", async () => {
  let pending: Promise<boolean> | null = Promise.resolve(false)
  void pending.finally(() => {
    pending = null
  })
  const result = await settleDraftBeforeClose(
    () => true,
    () => true,
    () => pending,
    () => assert.fail("duplicate save")
  )
  assert.equal(result, "failed")
})

test("close waits for the actual follow-up before showing a discard prompt", async () => {
  for (const success of [true, false]) {
    let dirty = true
    let pending: Promise<boolean> | null = Promise.resolve(false)
    void pending.finally(() => {
      pending = Promise.resolve(success)
      void pending.finally(() => {
        dirty = !success
        pending = null
      })
    })
    const result = await settleDraftBeforeClose(
      () => true,
      () => dirty,
      () => pending,
      () => assert.fail("duplicate save")
    )
    assert.equal(result, success ? "saved" : "failed")
    assert.equal(pending, null)
  }
})

test("a superseding send or continued typing keeps the editor open", async () => {
  let current = true
  assert.equal(
    await settleDraftBeforeClose(
      () => current,
      () => true,
      () => null,
      async () => {
        current = false
        return true
      }
    ),
    "canceled"
  )
  let saves = 0
  assert.equal(
    await settleDraftBeforeClose(
      () => true,
      () => true,
      () => null,
      async () => {
        saves++
        return true
      }
    ),
    "editing"
  )
  assert.equal(saves, 3)
})

test("copy receipts cannot rebind any previously detached draft even after retry", async () => {
  const original = new DraftRevision(11)
  original.markConflict()
  const copy = original.forCopy(receipt.id)
  await assert.rejects(copy.save(async () => receipt, payload, ""))
  assert.ok(copy.unverified)
  assert.ok(original.conflicted)
  const retry = copy.forCopy("")
  await retry.save(async () => ({ ...receipt, id: "copy" }), payload, "")
  assert.equal(retry.confirmedVersion, receipt.imapModseq)
  for (const id of [receipt.id, "copy"]) {
    const next = retry.forCopy("copy")
    await assert.rejects(next.save(async () => ({ ...receipt, id }), payload, ""))
    assert.ok(next.requiresCopy)
  }
})

test("a replacement receipt cannot reuse even one of the prior attachment IDs", async () => {
  const upload = { filename: "a.txt", contentType: "text/plain", contentBase64: "Yg==" }
  const input = { ...payload, attachments: [upload, upload] }
  const saved = {
    ...receipt,
    attachments: [{ ...originalFile, id: "new" }, originalFile],
  }
  for (const overwrite of [true, false]) {
    const revision = new DraftRevision(10, ["a", "b"])
    if (overwrite) revision.markConflict()
    await assert.rejects(
      revision.save(async () => saved, { ...input, baseModseq: 11 }, "d"),
      /附件/
    )
    assert.equal(revision.confirmedVersion, undefined)
    assert.equal(revision.planSave(12), null)
    assert.ok(revision.requiresCopy)
  }
})

test("body-only writes preserve IDs but every subsequent replacement needs fresh ones", async () => {
  const revision = new DraftRevision(10, ["a"])
  const upload = { filename: "a.txt", contentType: "text/plain", contentBase64: "Yg==" }
  const replacement = { ...payload, attachments: [upload] }
  const saved = { ...receipt, attachments: [{ ...originalFile, id: "b" }] }
  await revision.save(async () => saved, replacement, "d")
  await revision.save(async () => ({ ...saved, imapModseq: 13 }), payload, "d")
  assert.equal(revision.confirmedVersion, 13)
  await assert.rejects(
    revision.save(async () => ({ ...saved, imapModseq: 14 }), replacement, "d"),
    /附件/
  )
  assert.equal(revision.confirmedVersion, undefined)
  assert.ok(revision.requiresCopy)
})
