import assert from "node:assert/strict"
import { test } from "node:test"
import { requireMailTranslation, translationSnapshot } from "./mail-translation"

test("reader translation survives flag edits but not a body refresh or a revert", () => {
  const mail = { bodyHtml: "<p>old</p>", bodyText: "old", snippet: "old", isRead: false }
  const original = translationSnapshot(mail)
  const read = { ...mail, isRead: true }
  assert.equal(translationSnapshot(read, original), original)
  for (const change of [{ bodyText: "new" }, { bodyHtml: "<p>new</p>" }, { snippet: "new" }]) {
    const update = translationSnapshot({ ...read, ...change }, original)
    assert.notEqual(update.revision, original.revision)
    const reverted = translationSnapshot(mail, update)
    assert.notEqual(reverted.revision, original.revision)
    assert.notEqual(reverted.revision, update.revision)
  }
})

test("only complete translations for the selected language may replace the original", () => {
  const valid = { targetLanguage: "zh-CN", translatedText: "译文", truncated: false }
  assert.equal(requireMailTranslation(valid, "zh-CN"), valid)
  const html = { ...valid, translatedHtml: "<p>译文</p>", provider: "ai" as const, truncated: true }
  assert.equal(requireMailTranslation(html, "zh-CN"), html)
  for (const result of [
    undefined,
    { ...valid, targetLanguage: "en" },
    { ...valid, translatedText: "  " },
    { ...valid, translatedHtml: {} },
    { ...valid, truncated: "false" },
    { ...valid, provider: "other" },
  ])
    assert.throws(() => requireMailTranslation(result as typeof valid, "zh-CN"), /有效译文/)
})
