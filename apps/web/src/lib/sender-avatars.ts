import * as React from "react"

const STORAGE_KEY = "blue-mail.show-sender-avatars"
const CHANGE_EVENT = "blue-mail:sender-avatars-change"

function getShowSenderAvatars(): boolean {
  try {
    return window.localStorage.getItem(STORAGE_KEY) !== "false"
  } catch {
    return true
  }
}

export function setShowSenderAvatars(value: boolean): void {
  try {
    window.localStorage.setItem(STORAGE_KEY, value ? "true" : "false")
  } catch {
    // Private mode / blocked storage: the current tab still works through the event.
  }
  window.dispatchEvent(new CustomEvent(CHANGE_EVENT, { detail: value }))
}

export function useShowSenderAvatars(): [boolean, (value: boolean) => void] {
  const [enabled, setEnabled] = React.useState(getShowSenderAvatars)

  React.useEffect(() => {
    const onChange = (event: Event) => {
      const detail = (event as CustomEvent<boolean>).detail
      setEnabled(typeof detail === "boolean" ? detail : getShowSenderAvatars())
    }
    const onStorage = (event: StorageEvent) => {
      if (event.key === STORAGE_KEY || event.key === null) setEnabled(getShowSenderAvatars())
    }
    window.addEventListener(CHANGE_EVENT, onChange)
    window.addEventListener("storage", onStorage)
    return () => {
      window.removeEventListener(CHANGE_EVENT, onChange)
      window.removeEventListener("storage", onStorage)
    }
  }, [])

  return [enabled, setShowSenderAvatars]
}
