import assert from "node:assert/strict"
import { test } from "node:test"
import { singleLineSubject, withPrefix } from "./compose-subject"

test("reply and forward prefixes replace existing localized prefixes", () => {
  assert.equal(withPrefix("  Re: 回复: 项目更新  ", "Re:"), "Re: 项目更新")
  assert.equal(withPrefix("Fwd: 轉寄：報告", "Fwd:"), "Fwd: 報告")
  assert.equal(withPrefix("Original", "Re:"), "Re: Original")
})

test("subject paste unfolds wrapped text without joining words or changing ordinary spacing", () => {
  const value = "  Project  Alpha \r\n  年度\n\n报告\tQ1\u2028Q2\u2029Q3\rQ4  "
  const single = singleLineSubject(value)
  assert.equal(single, "  Project  Alpha 年度 报告 Q1 Q2 Q3 Q4  ")
  assert.equal(singleLineSubject(single), single)
  assert.equal(singleLineSubject("\r\nBcc: other@example.org"), " Bcc: other@example.org")
  assert.equal(singleLineSubject(""), "")
})
