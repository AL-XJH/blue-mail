import assert from "node:assert/strict"
import { test } from "node:test"
import {
  hasReviewedSenderRule,
  indexSenderRules,
  planSenderRule as planIndexed,
  sameSenderRulePlan,
} from "../src/lib/sender-rule-change.ts"

function planSenderRule(input, rules, opposite, uncertain) {
  return planIndexed(input, indexSenderRules(rules), indexSenderRules(opposite), uncertain)
}

const globalRule = { id: "global", mailboxId: "", email: "a@example.org", reason: "全局" }
const local = { ...globalRule, id: "local", mailboxId: "m1", reason: "收据" }
const input = { mailboxId: "m1", email: " A@EXAMPLE.ORG ", reason: " 收据 " }

test("local writes overwrite only the same scope but can remove both opposite scopes", () => {
  const other = [{ ...local, mailboxId: "m2" }, { ...local, email: "aa@example.org" }]
  assert.equal(planSenderRule(input, other, other, false).needsConfirmation, false)
  const conflict = planSenderRule(input, [local], [globalRule], false)
  assert.equal(conflict.unchanged, false)
  assert.equal(conflict.needsConfirmation, true)
  assert.equal(conflict.globalOpposite, globalRule)
  const move = planSenderRule(input, [...other, globalRule], [...other, local, globalRule], false)
  assert.equal(move.globalOpposite, globalRule)
  assert.equal(move.opposite, local)
  assert.equal(move.existing, undefined)
  assert.equal(move.needsConfirmation, true)
  const globalMove = planSenderRule(
    { ...input, mailboxId: "" },
    [local],
    [globalRule, local],
    false
  )
  assert.equal(globalMove.opposite, globalRule)
  assert.equal(globalMove.existing, undefined)
  assert.equal(globalMove.globalOpposite, undefined)
})

test("duplicates are inert unless a note changes, a conflict remains or the lists failed", () => {
  const duplicate = planSenderRule(input, [local], [], false)
  assert.equal(duplicate.unchanged, true)
  assert.equal(duplicate.needsConfirmation, false)
  for (const change of [
    planSenderRule({ ...input, reason: "" }, [local], [], false),
    planSenderRule(input, [local], [{ ...local, id: "opposite" }], false),
    planSenderRule(input, [local], [], true),
    planSenderRule(input, [], [], true),
  ]) {
    assert.equal(change.unchanged, false)
    assert.equal(change.needsConfirmation, true)
  }
})

test("a confirmation expires on changed rules, scope, draft or list availability", () => {
  const initial = planSenderRule(input, [], [local], false)
  assert.ok(
    sameSenderRulePlan(initial, planSenderRule({ ...input }, [globalRule], [{ ...local }], false))
  )
  for (const changed of [
    planSenderRule(input, [], [], false),
    planSenderRule(input, [], [local, globalRule], false),
    planSenderRule(input, [], [{ ...local, id: "new" }], false),
    planSenderRule(input, [], [{ ...local, reason: "更新" }], false),
    planSenderRule(input, [local], [local], false),
    planSenderRule(input, [], [local], true),
    planSenderRule({ ...input, mailboxId: "" }, [], [local], false),
    planSenderRule({ ...input, reason: "新备注" }, [], [local], false),
  ])
    assert.equal(sameSenderRulePlan(initial, changed), false)
})

test("removal retries require the reviewed rule even when an upsert preserves its ID", () => {
  const reviewed = { ...local, createdAt: "2026-12-20T00:00:00Z" }
  assert.equal(hasReviewedSenderRule(reviewed, [globalRule, { ...reviewed }]), true)
  assert.equal(hasReviewedSenderRule(reviewed, []), false)
  for (const patch of [
    { id: "replacement" },
    { email: "other@example.org" },
    { mailboxId: "" },
    { reason: "changed" },
    { createdAt: "2026-12-21T00:00:00Z" },
  ])
    assert.equal(hasReviewedSenderRule(reviewed, [{ ...reviewed, ...patch }]), false)
})
