import assert from "node:assert/strict"
import { test } from "node:test"
import { createTextMatcher } from "../src/lib/text-matcher.ts"

test("all terms must match a single row, across fields and in any order", () => {
  const matches = createTextMatcher("  回复　MAIL.Messages\t邮箱前台  ")
  assert.ok(matches("邮箱前台", "mail.messages.send", "发送、回复和转发邮件"))
  assert.equal(matches("邮箱前台", "mail.messages.read", "阅读邮件"), false)
  assert.equal(matches("邮箱前台", "mail.messages.send", "回复"), true)
})

test("empty searches match all rows and punctuation stays literal", () => {
  assert.ok(createTextMatcher("  \t ")())
  assert.ok(createTextMatcher("*")("旧 Token", "*"))
  assert.equal(createTextMatcher("*")("普通 Token", "messages:read"), false)
  assert.equal(createTextMatcher("mail.read")("mailXread"), false)
  assert.equal(createTextMatcher("abc")("ab", "c"), false)
})
