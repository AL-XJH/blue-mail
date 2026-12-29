// 复制到剪贴板。navigator.clipboard 只在 HTTPS / localhost 可用，
// 局域网 http 部署（以及部分老浏览器）会拿到 undefined，这里回退到 execCommand。
export async function copyToClipboard(text: string): Promise<boolean> {
  // 必须在 await 之前决定走哪条路径：异步调用被拒后用户手势通常已失效，
  // 此时再执行 execCommand 回退并不可靠。
  try {
    // 受限环境中读取 clipboard 本身也可能抛出权限异常。
    const clipboard = window.isSecureContext ? navigator.clipboard : undefined
    if (typeof clipboard?.writeText === "function") {
      await clipboard.writeText(text)
      return true
    }
  } catch {
    return false
  }
  const previousActiveElement =
    document.activeElement instanceof HTMLElement ? document.activeElement : null
  const restoreSelection = captureSelection(previousActiveElement)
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
    area.focus({ preventScroll: true })
    area.select()
    area.setSelectionRange(0, area.value.length)
    return (
      document.activeElement === area &&
      area.selectionStart === 0 &&
      area.selectionEnd === area.value.length &&
      document.execCommand("copy")
    )
  } catch {
    return false
  } finally {
    // 复制事件可能已经关闭对话框或将焦点转给其它控件。
    const restore = document.activeElement === area
    area.remove()
    if (restore && previousActiveElement?.isConnected) {
      try {
        previousActiveElement.focus({ preventScroll: true })
        if (document.activeElement === previousActiveElement) restoreSelection?.()
      } catch {
        // 编辑器可能已重绘，恢复选区失败不改变复制的结果。
      }
    }
  }
}

function captureSelection(active: HTMLElement | null) {
  try {
    // 文档选区不包含输入框内部的光标。重新聚焦时控件还可能自动全选。
    if (active instanceof window.HTMLInputElement || active instanceof window.HTMLTextAreaElement) {
      const { selectionStart, selectionEnd, selectionDirection } = active
      if (selectionStart === null || selectionEnd === null) return
      return () =>
        active.setSelectionRange(selectionStart, selectionEnd, selectionDirection ?? "none")
    }
    const selection = document.getSelection()
    if (!selection?.rangeCount) return
    const { anchorNode, anchorOffset, focusNode, focusOffset } = selection
    // 编辑器的插入点也是选区。只恢复当前控件内的光标，避免拉走其它控件的焦点。
    if (selection.isCollapsed && !active?.contains(anchorNode)) return
    return () => {
      if (anchorNode?.isConnected && focusNode?.isConnected) {
        selection.setBaseAndExtent(anchorNode, anchorOffset, focusNode, focusOffset)
      }
    }
  } catch {
    // 无法读取文档选区时仍可用 textarea 的独立选区复制。
    return
  }
}
