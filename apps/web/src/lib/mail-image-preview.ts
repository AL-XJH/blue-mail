type Size = { width: number; height: number }

// 外层滚动范围必须是旋转后的边界，图片自身仍按原比例缩放。
// 自动适配时小图不放大，手动缩放保留原图比例并允许随时回到适配模式。
export function imagePreviewLayout(
  image: Size,
  viewport: Size,
  turns: number,
  zoom: number | null
) {
  if (!image.width || !image.height || !viewport.width || !viewport.height) return null
  const sideways = turns % 2 !== 0
  const width = sideways ? image.height : image.width
  const height = sideways ? image.width : image.height
  const fit = Math.min(1, viewport.width / width, viewport.height / height)
  const scale = zoom ?? fit
  // 经过原始大小时停在 100%，长截图也能从很小的适配比例逐级放大。
  const larger = Math.min(scale < 1 ? 1 : 4, scale * 1.5)
  const smaller = Math.max(scale > 1 ? 1 : fit, scale / 1.5)
  return {
    width: width * scale,
    height: height * scale,
    scale,
    zoomIn: larger > scale ? larger : undefined,
    zoomOut: scale <= fit ? undefined : smaller <= fit ? null : smaller,
  }
}

// 以旋转后的实际图片矩形定位。适配模式下，长截图两侧的大段留白不参与计算。
export function imageDoubleClick(
  layout: NonNullable<ReturnType<typeof imagePreviewLayout>>,
  bounds: Size & { left: number; top: number },
  clientX: number,
  clientY: number
) {
  if (!bounds.width || !bounds.height) return
  const x = (clientX - bounds.left) / bounds.width
  const y = (clientY - bounds.top) / bounds.height
  if (x < 0 || x > 1 || y < 0 || y > 1) return
  // 大图切回原始大小，小图适配时已经是原始大小，先放大到两倍。
  return { x, y, zoom: layout.zoomOut !== undefined ? null : layout.scale < 1 ? 1 : 2 }
}

export function imagePreviewShortcut(
  event: Pick<KeyboardEvent, "key" | "ctrlKey" | "metaKey" | "altKey" | "isComposing" | "keyCode">
) {
  if (event.ctrlKey || event.metaKey || event.altKey || event.isComposing || event.keyCode === 229)
    return
  switch (event.key.toLowerCase()) {
    case "=":
    case "+":
      return "zoomIn"
    case "-":
      return "zoomOut"
    case "0":
      return "fit"
    case "1":
      return "actual"
    case "r":
      return "rotate"
  }
}
