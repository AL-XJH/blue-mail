import assert from "node:assert/strict"
import { test } from "node:test"
import { imagePreviewLayout, imageDoubleClick, imagePreviewShortcut } from "./mail-image-preview"

const image = { width: 1200, height: 400 }
const viewport = { width: 600, height: 300 }

test("image fit respects the rotated viewport, original size and unloaded dimensions", () => {
  assert.equal(imagePreviewLayout(image, { width: 0, height: 300 }, 0, null), null)
  assert.equal(imagePreviewLayout(viewport, image, 0, null)?.scale, 1)
  for (const turns of [0, 1, 2, 3, 4]) {
    const fit = imagePreviewLayout(image, viewport, turns, null)
    assert.ok(fit)
    assert.equal(fit.width, turns % 2 ? 100 : 600)
    assert.equal(fit.height, turns % 2 ? 300 : 200)
    assert.equal(fit.zoomOut, undefined)
    assert.equal(fit.zoomIn, fit.scale * 1.5)
  }
})

test("manual zoom preserves scale through rotation and snaps to actual size, fit and the limit", () => {
  const rotated = imagePreviewLayout(image, viewport, 1, 1)
  assert.equal(rotated?.width, 400)
  assert.equal(rotated?.height, 1200)
  assert.equal(imagePreviewLayout(image, viewport, 0, 0.75)?.zoomIn, 1)
  assert.equal(imagePreviewLayout(image, viewport, 0, 1.2)?.zoomOut, 1)
  assert.equal(imagePreviewLayout(image, viewport, 0, 0.6)?.zoomOut, null)
  assert.equal(imagePreviewLayout(image, viewport, 0, 3.375)?.zoomIn, 4)
  assert.equal(imagePreviewLayout(image, viewport, 0, 4)?.zoomIn, undefined)
})

test("double-click on a rotated screenshot ignores margins and centers the clicked region", () => {
  const fit = imagePreviewLayout(image, viewport, 1, null)!
  const frame = { left: 250, top: 50, width: fit.width, height: fit.height }
  assert.equal(imageDoubleClick(fit, frame, 249, 125), undefined)
  assert.equal(imageDoubleClick(fit, frame, 325, 351), undefined)
  const point = imageDoubleClick(fit, frame, 325, 125)
  assert.deepEqual(point, { x: 0.75, y: 0.25, zoom: 1 })
  const full = imagePreviewLayout(image, viewport, 1, 1)!
  assert.equal(imageDoubleClick(full, { ...full, left: 0, top: -300 }, 30, 30)?.zoom, null)
})

test("a small image doubles from natural size then returns to fit", () => {
  const frame = { ...viewport, left: 40, top: 40 }
  for (const zoom of [null, 1, 2, 4]) {
    const layout = imagePreviewLayout(viewport, image, 0, zoom)!
    assert.equal(imageDoubleClick(layout, frame, 100, 100)?.zoom, (zoom ?? 1) > 1 ? null : 2)
  }
})

test("image keyboard controls leave browser zoom and composition shortcuts alone", () => {
  const base = {
    ctrlKey: false,
    metaKey: false,
    altKey: false,
    isComposing: false,
    keyCode: 0,
    key: "+",
  }
  for (const [key, action] of Object.entries({
    "+": "zoomIn",
    "=": "zoomIn",
    "-": "zoomOut",
    r: "rotate",
    R: "rotate",
    "1": "actual",
    "0": "fit",
  })) {
    assert.equal(imagePreviewShortcut({ ...base, key }), action)
  }
  for (const override of [
    { ctrlKey: true },
    { metaKey: true },
    { altKey: true },
    { isComposing: true },
    { keyCode: 229 },
    { key: "ArrowLeft" },
  ]) {
    assert.equal(imagePreviewShortcut({ ...base, ...override }), undefined)
  }
})
