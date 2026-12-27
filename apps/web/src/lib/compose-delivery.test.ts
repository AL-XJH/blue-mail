import assert from "node:assert/strict"
import { test } from "node:test"
import { DraftRevision } from "./draft-revision"
import {
  ComposeDeliveryInterrupted,
  composeDeliveryBlock,
  composeSendSubmission,
  deliverAfterDraftSaves,
  guardComposeDelivery,
  verifyDraftDelivery,
  verifyScheduledDraft,
} from "./compose-delivery"

const ready = {
  active: true,
  canSend: true,
  canSchedule: true,
  senderId: "box",
  draftConflict: false,
}

function deferredSave() {
  let resolve!: (value: boolean) => void
  const promise = new Promise<boolean>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

test("delivery checks the actual sender and the permissions required by the intent", () => {
  assert.equal(composeDeliveryBlock({ ...ready, canSchedule: false }, "box", false), undefined)
  assert.equal(composeDeliveryBlock({ ...ready, canSchedule: false }, "box", true), "permission")
  assert.equal(composeDeliveryBlock({ ...ready, canSend: false }, "box", false), "permission")
  assert.equal(composeDeliveryBlock(ready, "other", false), "sender")
  assert.equal(
    composeDeliveryBlock({ ...ready, draftConflict: true }, "box", false),
    "draft-conflict"
  )
})

test("send submission keeps its delivery mode with the payloads", () => {
  const request = composeSendSubmission(["recipient payload"], true)
  assert.deepEqual(request, { payloads: ["recipient payload"], separate: true })
})

test("delivery sees permission revocation during a follow-up draft save", async () => {
  const state = { ...ready }
  const first = deferredSave()
  const followUp = deferredSave()
  let save: Promise<boolean> | null = first.promise
  const waiting = deliverAfterDraftSaves(
    () => composeDeliveryBlock(state, "box", true),
    () => save,
    () => assert.fail("revoked delivery must not submit")
  )
  save = followUp.promise
  first.resolve(true)
  await Promise.resolve()
  state.canSchedule = false
  save = null
  followUp.resolve(true)
  assert.equal(await waiting, "permission")
})

test("a schedule discovered during save stops both immediate and scheduled delivery", async () => {
  for (const scheduled of [false, true]) {
    const revision = new DraftRevision(2)
    const request = deferredSave()
    let save: Promise<boolean> | null = request.promise
    const waiting = deliverAfterDraftSaves(
      () =>
        composeDeliveryBlock(
          { ...ready, linkedSchedule: revision.linkedSchedule },
          "box",
          scheduled
        ),
      () => save,
      () => assert.fail("the original draft is already scheduled")
    )
    revision.protectSchedule("linked")
    save = null
    request.resolve(false)
    assert.equal(await waiting, "draft-scheduled")
    assert.equal(revision.planSave(3), null)
    assert.equal(revision.confirmedVersion, undefined)
    assert.equal(revision.requiresCopy, true)
  }
})

test("canceling an intent during save does not let it resume afterward", async () => {
  const state = { ...ready }
  const request = deferredSave()
  const waiting = deliverAfterDraftSaves(
    () => composeDeliveryBlock(state, "box", false),
    () => request.promise,
    () => assert.fail("canceled delivery must not submit")
  )
  state.active = false
  request.resolve(true)
  assert.equal(await waiting, "inactive")
})

test("permitted delivery submits once with the resolved draft ID", async () => {
  const request = deferredSave()
  let save: Promise<boolean> | null = request.promise
  let draftId = ""
  const submitted: string[] = []
  const waiting = deliverAfterDraftSaves(
    () => composeDeliveryBlock(ready, "box", true),
    () => save,
    () => submitted.push(draftId)
  )
  assert.deepEqual(submitted, [])
  draftId = "created-draft"
  save = null
  request.resolve(true)
  assert.equal(await waiting, undefined)
  assert.deepEqual(submitted, ["created-draft"])
})

for (const change of [{ active: false }, { canSend: false }, { senderId: "other" }]) {
  test("remaining deliveries stop before POST after " + JSON.stringify(change), async () => {
    const state = { ...ready }
    const pending = deferredSave()
    const submitted: string[] = []
    const submit = guardComposeDelivery(
      () => state,
      false,
      async (payload: { mailboxId: string; to: string }) => {
        submitted.push(payload.to)
        return pending.promise
      }
    )
    const run = async () => {
      for (const to of ["first", "second"]) await submit({ mailboxId: "box", to })
    }
    const batch = run()
    Object.assign(state, change)
    pending.resolve(true)
    await assert.rejects(batch, ComposeDeliveryInterrupted)
    assert.deepEqual(submitted, ["first"])
  })
}

test("an unchanged draft scheduled after opening cannot be sent again", async () => {
  for (const scheduled of [false, true]) {
    const revision = new DraftRevision(2)
    const verify = verifyDraftDelivery(
      () => ready,
      "box",
      "draft",
      scheduled,
      async (mailboxId) => ({ items: [{ mailboxId, draftId: "draft", status: "pending" }] }),
      () => revision.protectSchedule("linked")
    )
    await assert.rejects(verify, /已关联定时发送/)
    assert.equal(revision.linkedSchedule, true)
  }
})

test("delivery stops on an incomplete schedule response or permission change during verification", async () => {
  const state = { ...ready }
  const verify = (load: Parameters<typeof verifyDraftDelivery>[4]) =>
    verifyDraftDelivery(
      () => state,
      "box",
      "draft",
      false,
      load,
      () => assert.fail()
    )
  await verify(async () => ({ items: [] }))
  await assert.rejects(
    verify(async () => ({ items: undefined })),
    /无法确认/
  )
  await assert.rejects(
    verify(async () => {
      state.canSchedule = false
      return { items: [] }
    }),
    ComposeDeliveryInterrupted
  )
  await verify(() => assert.fail("immediate send without schedule access must not query schedules"))
})

const scheduledDraft = { id: "d", mailboxId: "box", folder: "Drafts", imapModseq: 4 }
const linked = { draftId: "d", mailboxId: "box" }

test("scheduling checks the linked draft version even without a pending autosave", async () => {
  const revision = new DraftRevision(3)
  await assert.rejects(
    verifyScheduledDraft(
      () => ready,
      linked,
      revision,
      async (id, options) => {
        assert.equal(id, "d")
        assert.deepEqual(options, { markRead: false })
        return scheduledDraft
      }
    ),
    /其他窗口/
  )
  assert.equal(revision.conflicted, true)
  assert.equal(revision.planSave(), null)
  await verifyScheduledDraft(
    () => ready,
    {},
    revision,
    async () => assert.fail()
  )
})

test("an uncertain schedule retry checks the original version without unlocking cleanup", async () => {
  const revision = new DraftRevision(4)
  revision.protectSchedule()
  await verifyScheduledDraft(
    () => ready,
    linked,
    revision,
    async () => scheduledDraft
  )
  revision.protectSchedule()
  await verifyScheduledDraft(
    () => ready,
    linked,
    revision,
    async () => scheduledDraft
  )
  await assert.rejects(
    verifyScheduledDraft(
      () => ready,
      linked,
      revision,
      async () => ({
        ...scheduledDraft,
        imapModseq: 5,
      })
    ),
    /其他窗口/
  )
  assert.equal(revision.confirmedVersion, undefined)
  assert.equal(revision.requiresCopy, true)
  assert.equal(revision.planSave(5), null)
})

test("invalid or late schedule checks do not adopt a foreign version", async () => {
  const revision = new DraftRevision(4)
  for (const result of [
    undefined,
    { ...scheduledDraft, id: "other" },
    { ...scheduledDraft, folder: "Trash" },
  ]) {
    await assert.rejects(
      verifyScheduledDraft(
        () => ready,
        linked,
        revision,
        async () => result
      ),
      /无法确认/
    )
  }
  const state = { ...ready }
  await assert.rejects(
    verifyScheduledDraft(
      () => state,
      linked,
      revision,
      async () => {
        state.canSchedule = false
        return { ...scheduledDraft, imapModseq: 5 }
      }
    ),
    /权限/
  )
  assert.equal(revision.confirmedVersion, 4)
})
