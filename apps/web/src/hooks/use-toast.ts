import type { UiMessage } from "@/lib/language"
import * as React from "react"
import { setAccountNoticeCleaner } from "@/lib/auth-session"

import type { ToastActionElement, ToastProps } from "@/components/ui/toast"

const TOAST_LIMIT = 1
// 关闭动画结束后再移除，避免退场中的提示被立即卸载
const DEFAULT_TOAST_REMOVE_DELAY = 1000

type ToasterToast = Omit<ToastProps, "title"> & {
  id: string
  title?: React.ReactNode | UiMessage
  description?: React.ReactNode | UiMessage
  action?: ToastActionElement
}

let count = 0

function genId() {
  count = (count + 1) % Number.MAX_SAFE_INTEGER
  return count.toString()
}

type ActionType = {
  ADD_TOAST: "ADD_TOAST"
  UPDATE_TOAST: "UPDATE_TOAST"
  DISMISS_TOAST: "DISMISS_TOAST"
  REMOVE_TOAST: "REMOVE_TOAST"
}

type Action =
  | {
      type: ActionType["ADD_TOAST"]
      toast: ToasterToast
    }
  | {
      type: ActionType["UPDATE_TOAST"]
      toast: Partial<ToasterToast>
    }
  | {
      type: ActionType["DISMISS_TOAST"]
      toastId?: ToasterToast["id"]
      removeDelay?: number
    }
  | {
      type: ActionType["REMOVE_TOAST"]
      toastId?: ToasterToast["id"]
    }

interface State {
  toasts: ToasterToast[]
}

const toastTimeouts = new Map<string, ReturnType<typeof setTimeout>>()

const addToRemoveQueue = (toastId: string, removeDelay = DEFAULT_TOAST_REMOVE_DELAY) => {
  if (toastTimeouts.has(toastId)) {
    return
  }

  const timeout = setTimeout(() => {
    toastTimeouts.delete(toastId)
    dispatch({
      type: "REMOVE_TOAST",
      toastId: toastId,
    })
  }, removeDelay)

  toastTimeouts.set(toastId, timeout)
}

const reducer = (state: State, action: Action): State => {
  switch (action.type) {
    case "ADD_TOAST":
      return {
        ...state,
        toasts: [action.toast, ...state.toasts].slice(0, TOAST_LIMIT),
      }

    case "UPDATE_TOAST":
      return {
        ...state,
        toasts: state.toasts.map((t) => (t.id === action.toast.id ? { ...t, ...action.toast } : t)),
      }

    case "DISMISS_TOAST": {
      const { toastId, removeDelay } = action

      // ! Side effects ! - This could be extracted into a dismissToast() action,
      // but I'll keep it here for simplicity
      if (toastId) {
        addToRemoveQueue(toastId, removeDelay)
      } else {
        state.toasts.forEach((toast) => {
          addToRemoveQueue(toast.id, removeDelay)
        })
      }

      return {
        ...state,
        toasts: state.toasts.map((t) =>
          t.id === toastId || toastId === undefined
            ? {
                ...t,
                open: false,
              }
            : t
        ),
      }
    }
    case "REMOVE_TOAST":
      if (action.toastId === undefined) {
        return {
          ...state,
          toasts: [],
        }
      }
      return {
        ...state,
        toasts: state.toasts.filter((t) => t.id !== action.toastId),
      }
  }
}

const listeners = new Set<() => void>()

let memoryState: State = { toasts: [] }

function subscribe(listener: () => void) {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

function getSnapshot() {
  return memoryState
}

function dispatch(action: Action) {
  memoryState = reducer(memoryState, action)
  listeners.forEach((listener) => listener())
}

// 全局通知可能含邮件摘要和标记已读的回调。换号时跳过退场动画，连同计时器一起清空。
setAccountNoticeCleaner(() => {
  toastTimeouts.forEach((timer) => clearTimeout(timer))
  toastTimeouts.clear()
  if (memoryState.toasts.length) dispatch({ type: "REMOVE_TOAST" })
})

type Toast = Omit<ToasterToast, "id"> & {
  removeDelay?: number
}

function toast({ removeDelay = DEFAULT_TOAST_REMOVE_DELAY, ...props }: Toast) {
  const id = genId()

  const update = (props: Partial<ToasterToast>) =>
    dispatch({
      type: "UPDATE_TOAST",
      toast: { ...props, id },
    })
  const dismiss = () => dispatch({ type: "DISMISS_TOAST", toastId: id, removeDelay })

  dispatch({
    type: "ADD_TOAST",
    toast: {
      ...props,
      id,
      open: true,
      onOpenChange: (open) => {
        if (!open) dismiss()
      },
    },
  })

  return {
    id: id,
    dismiss,
    update,
  }
}

// 发送提示的调用方（包括每一行邮件）不需要订阅显示、更新和退场动画。
const toastActions = {
  toast,
  dismiss: (toastId?: string) => dispatch({ type: "DISMISS_TOAST", toastId }),
}

function useToast() {
  return toastActions
}

function useToasts() {
  // 首次渲染与订阅之间也可能发出提示，挂载时需要重新核对快照。
  return React.useSyncExternalStore(subscribe, getSnapshot, getSnapshot).toasts
}

export { useToast, useToasts, toast }
