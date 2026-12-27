// 复制到剪贴板。navigator.clipboard 只在 HTTPS / localhost 可用，
// 局域网 http 部署（以及部分老浏览器）会拿到 undefined，这里回退到 execCommand。
export async function copyToClipboard(text: string): Promise<boolean> {
  // 必须在 await 之前决定走哪条路径：异步调用被拒后用户手势通常已失效，
  // 此时再执行 execCommand 回退并不可靠。
  const canUseAsyncClipboard =
    window.isSecureContext && typeof navigator.clipboard?.writeText === "function"
  if (canUseAsyncClipboard) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      return false
    }
  }
  const previousActiveElement =
    document.activeElement instanceof HTMLElement ? document.activeElement : null
  const area = document.createElement("textarea")
  try {
    area.value = text
    area.setAttribute("readonly", "")
    area.style.position = "fixed"
    area.style.top = "-1000px"
    area.style.opacity = "0"
    // Radix 会把移到模态框外的焦点拉回。临时选区必须和触发按钮在同一个焦点范围内。
    const dialog = previousActiveElement?.closest(
      '[role="dialog"], [role="alertdialog"], dialog[open]'
    )
    const container = dialog ?? document.body
    container.appendChild(area)
    // iOS Safari 对 readonly textarea 的 select() 可能不选中或只选中一部分。
    area.focus()
    area.select()
    area.setSelectionRange(0, area.value.length)
    return document.activeElement === area && document.execCommand("copy")
  } catch {
    return false
  } finally {
    area.remove()
    if (previousActiveElement?.isConnected) {
      previousActiveElement.focus()
    }
  }
}
