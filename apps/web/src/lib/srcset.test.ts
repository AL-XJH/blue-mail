import assert from "node:assert/strict"
import { test } from "node:test"
import { parseSrcset, rebuildSrcsetWithoutRemote } from "./srcset"

const inline = "data:image/png;base64,AAAA"
const remote = "https://example.test/img.png"
const isRemote = (url: string) => !/^(cid|data):/i.test(url)

test("preserve commas in data URLs and valid size descriptors while removing remote images", () => {
  const local = inline + " 1x, cid:art 2x"
  assert.equal(rebuildSrcsetWithoutRemote(local, isRemote), null)
  assert.equal(rebuildSrcsetWithoutRemote(remote + " 4x, " + local, isRemote), local)
  assert.equal(rebuildSrcsetWithoutRemote(remote + ", /image 2x", isRemote), "")
  assert.deepEqual(parseSrcset("cid:a 100w, cid:b .5x, cid:c 1e2x"), [
    { url: "cid:a", descriptor: "100w" },
    { url: "cid:b", descriptor: ".5x" },
    { url: "cid:c", descriptor: "1e2x" },
  ])
})

test("filtering mixed image sets never promotes invalid descriptors to default candidates", () => {
  for (const bad of ["auto", "-1x", "1x 2x", "0w", "url(b,c)", "2x 400w"]) {
    const mixed = [remote, "cid:broken " + bad, inline + " 2x"].join(", ")
    assert.equal(rebuildSrcsetWithoutRemote(mixed, isRemote), inline + " 2x", bad)
  }
})

test("nonbreaking spaces are part of a URL and do not eat the next candidate", () => {
  const url = "cid:part\u00a0two"
  assert.deepEqual(parseSrcset(url + ",\t" + inline), [
    { url, descriptor: "" },
    { url: inline, descriptor: "" },
  ])
})

test("large inline images preserve their full data across nested URL checks and trailing commas", () => {
  const image = inline + "abcd".repeat(65536)
  const checked: string[] = []
  const value = image + ",,\f" + remote + " bad, cid:part\r\n2x, " + image
  const filtered = rebuildSrcsetWithoutRemote(value, (url) => {
    checked.push(url)
    assert.deepEqual(parseSrcset("cid:nested 2x"), [{ url: "cid:nested", descriptor: "2x" }])
    return isRemote(url)
  })
  assert.deepEqual(checked, [image, remote, "cid:part", image])
  assert.equal(filtered, image + ", cid:part 2x, " + image)
})
