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
