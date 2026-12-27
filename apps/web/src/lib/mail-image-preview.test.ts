import assert from "node:assert/strict"
import { test } from "node:test"
import { imagePreviewLayout } from "./mail-image-preview"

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
