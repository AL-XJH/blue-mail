import { mergeAttributes } from "@tiptap/core"
import { TextStyle } from "@tiptap/extension-text-style"
import { DOMSerializer } from "@tiptap/pm/model"

const lightHighlights = new Map<string, boolean>()
let colorContext: CanvasRenderingContext2D | null | undefined

function isLightHighlight(color: string, doc: Document) {
  const cached = lightHighlights.get(color)
  if (cached !== undefined) return cached
  if (colorContext === undefined) {
    const canvas = doc.createElement("canvas")
    canvas.width = canvas.height = 1
    colorContext = canvas.getContext("2d", { willReadFrequently: true })
  }
  if (!colorContext) return false

  // 由浏览器解析各种 CSS 颜色写法；透明度合成到深色底后再判断高亮明度。
  colorContext.clearRect(0, 0, 1, 1)
  colorContext.fillStyle = "transparent"
  colorContext.fillStyle = color
  colorContext.fillRect(0, 0, 1, 1)
  const [red, green, blue, alpha] = colorContext.getImageData(0, 0, 1, 1).data
  const channels = [red, green, blue].map((channel) => {
    const value = (channel / 255) * (alpha / 255)
    return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
  })
  const light = channels[0] * 0.2126 + channels[1] * 0.7152 + channels[2] * 0.0722 > 0.25
  if (lightHighlights.size >= 64) lightHighlights.clear()
  lightHighlights.set(color, light)
  return light
}

// Mark view 只改变编辑器 DOM，草稿、发信和预览仍由原 TextStyle 序列化。
export const ComposerTextStyle = TextStyle.extend({
  addMarkView() {
    return ({ mark, view, HTMLAttributes }) => {
      const doc = view.dom.ownerDocument
      const rendered = DOMSerializer.renderSpec(doc, [
        "span",
        mergeAttributes(this.options.HTMLAttributes, HTMLAttributes),
        0,
      ])
      if (
        !mark.attrs.color &&
        mark.attrs.backgroundColor &&
        isLightHighlight(mark.attrs.backgroundColor, doc)
      )
        (rendered.dom as HTMLElement).classList.add("composer-light-highlight")
      return rendered
    }
  },
})
