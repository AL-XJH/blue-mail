import assert from "node:assert/strict"
import { readFileSync, readdirSync } from "node:fs"
import { test } from "node:test"

const base = new URL("../public/fonts/misans/", import.meta.url)
const css = readFileSync(new URL("MiSansVF.min.css", base), "utf8")

test("the UI font ships only referenced VF subsets, with a license and system fallback", () => {
  const referenced = new Set()
  const coverage = new Set()
  for (const [face] of css.matchAll(/@font-face\{[^}]+\}/g)) {
    assert.match(face, /font-display:swap/)
    const [, file] = face.match(/url\('(MiSansVF\.\w+\.\d+\.woff2)'\)/)
    const data = readFileSync(new URL(file, base))
    assert.equal(data.toString("ascii", 0, 4), "wOF2")
    assert.equal(data.readUInt32BE(8), data.length)
    referenced.add(file)
    for (const [, start, end] of face.matchAll(/U\+([\da-f]+)(?:-([\da-f]+))?/gi)) {
      for (let cp = parseInt(start, 16); cp <= parseInt(end ?? start, 16); cp++) coverage.add(cp)
    }
  }
  assert.deepEqual(referenced, new Set(readdirSync(base).filter((name) => name.endsWith(".woff2"))))
  for (const char of "Blue Mail 123 收件箱 草稿箱 定时发送 发送队列 外部接入邮箱 个人设置") {
    assert.ok(coverage.has(char.codePointAt(0)), char)
  }
  assert.match(readFileSync(new URL("LICENSE", base), "utf8"), /Apache License/)
  assert.match(
    readFileSync(new URL("../src/index.css", import.meta.url), "utf8"),
    /"MiSans VF",\s*system-ui/
  )
})
