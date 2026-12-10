type FormControlState = {
  name: string
  type: string
  value: string
  defaultValue: string
  checked: boolean
  defaultChecked: boolean
  disabled: boolean
  readOnly: boolean
  hidden: boolean
  fileCount: number
}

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

function hasUnsavedChanges(controls: Iterable<FormControlState>): boolean {
  for (const control of controls) {
    if (!control.name || control.disabled || control.readOnly || control.hidden) continue
    if (control.type === "file") {
      if (control.fileCount > 0) return true
      continue
    }
    if (control.type === "checkbox" || control.type === "radio") {
      if (control.checked !== control.defaultChecked) return true
      continue
    }
    if (textLikeTypes.has(control.type) && control.value !== control.defaultValue) return true
  }
  return false
}

/**
 * 只比较当前可见、可编辑且有 name 的控件与它们首次渲染时的值。
 * 设置页很多开关/下拉由 React state 驱动，切换标签不会丢；真正会丢的是
 * 未受控的输入框，所以用 DOM 的 defaultValue/defaultChecked 作基线，避免
 * Radix 隐藏 input 在挂载/同步时触发的 change 被误判成用户编辑。
 */
export function formHasUnsavedChanges(form: HTMLFormElement): boolean {
  const controls: FormControlState[] = []
  for (const element of Array.from(form.elements)) {
    if (!(
      element instanceof HTMLInputElement ||
      element instanceof HTMLTextAreaElement ||
      element instanceof HTMLSelectElement
    )) {
      continue
    }
    if (!element.name || element.disabled || element.type === "hidden") continue
    if (!(element instanceof HTMLSelectElement) && element.readOnly) continue
    if (element.offsetParent === null) continue
    if (element instanceof HTMLSelectElement) {
      if (
        Array.from(element.options).some((option) => option.selected !== option.defaultSelected)
      ) {
        return true
      }
      continue
    }
    controls.push({
      name: element.name,
      type: element.type,
      value: element.value,
      defaultValue: element.defaultValue,
      checked: element instanceof HTMLInputElement ? element.checked : false,
      defaultChecked: element instanceof HTMLInputElement ? element.defaultChecked : false,
      disabled: element.disabled,
      readOnly: element.readOnly,
      hidden: false,
      fileCount: element instanceof HTMLInputElement ? (element.files?.length ?? 0) : 0,
    })
  }
  return hasUnsavedChanges(controls)
}
