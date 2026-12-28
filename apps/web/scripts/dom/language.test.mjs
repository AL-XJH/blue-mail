import assert from "node:assert/strict"
import { test } from "node:test"
import "./setup.mjs"
import { act, createElement as h } from "react"
import { createRoot } from "react-dom/client"

test("locked language is shared across rows even when legacy preferences cannot be deleted", async (t) => {
  window.localStorage.setItem("blue-mail:language", "en")
  t.mock.method(window.Storage.prototype, "removeItem", () => {
    throw new DOMException("Read only", "SecurityError")
  })
  const { getInitialLanguage, LanguageDomSync, useLanguage, uiText } = await import("@/lib/language")
  const host = document.getElementById("root")
  const root = createRoot(host)
  t.after(() => act(() => root.unmount()))
  const seen = new Set()
  function Row() {
    const tuple = useLanguage()
    seen.add(tuple)
    return tuple[0]
  }
  const render = () => act(() => root.render(h("div", null, h(LanguageDomSync), h(Row), h(Row))))
  await render()
  const [tuple] = seen
  tuple[1]("en")
  await render()
  assert.equal(getInitialLanguage(), "zh-CN")
  assert.equal(document.documentElement.lang, "zh-CN")
  assert.equal(host.textContent, "zh-CNzh-CN")
  assert.equal(seen.size, 1)
  assert.equal(uiText("{0}", [1234], "en"), "1,234")
})
