const textLikeTypes = new Set([
  "text",
  "search",
  "email",
  "url",
  "tel",
  "password",
  "number",
  "date",
  "datetime-local",
  "month",
  "week",
  "time",
  "textarea",
])

function selectChanged(select: HTMLSelectElement) {
  const options = Array.from(select.options)
  if (select.multiple) return options.some((option) => option.selected !== option.defaultSelected)
  // 单选若声明多个 selected，重置后以最后一项为准。普通下拉框无显式默认时
  // 自动选中首个可用项，展开为列表的 select 则允许无选中项。
  let baseline = -1
  for (const option of options) if (option.defaultSelected) baseline = option.index
  if (baseline === -1 && select.size <= 1) {
    baseline = options.findIndex(
      (option) => !option.disabled && !option.closest("optgroup[disabled]")
    )
  }
  return select.selectedIndex !== baseline
}

/**
 * 只比较当前可见、可编辑且有 name 的控件与它们首次渲染时的值。
 * 设置页很多开关/下拉由 React state 驱动，切换标签不会丢；真正会丢的是
 * 未受控的输入框，所以用 DOM 的 defaultValue/defaultChecked 作基线，避免
 * Radix 隐藏 input 在挂载/同步时触发的 change 被误判成用户编辑。
 */
export function formHasUnsavedChanges(form: HTMLFormElement): boolean {
  for (const element of Array.from(form.elements)) {
    if (!(
      element instanceof HTMLInputElement ||
      element instanceof HTMLTextAreaElement ||
      element instanceof HTMLSelectElement
    )) {
      continue
    }
    if (!element.name || element.matches(":disabled") || element.type === "hidden") continue
    if (!(element instanceof HTMLSelectElement) && element.readOnly) continue
    if (element.offsetParent === null && !element.getClientRects().length) continue
    if (element instanceof HTMLSelectElement) {
      if (selectChanged(element)) return true
    } else if (element instanceof HTMLInputElement && element.type === "file") {
      if (element.files?.length) return true
    } else if (
      element instanceof HTMLInputElement &&
      (element.type === "checkbox" || element.type === "radio")
    ) {
      if (element.checked !== element.defaultChecked) return true
    } else if (textLikeTypes.has(element.type) && element.value !== element.defaultValue) {
      return true
    }
  }
  return false
}
