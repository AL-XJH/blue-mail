import { useSyncExternalStore } from "react"
import type { createBrowserRouter } from "react-router-dom"

import { PwaStatus } from "./pwa-status"

export type PwaSupportProps = { router: ReturnType<typeof createBrowserRouter> }

function canInstall({ state }: PwaSupportProps["router"]) {
  return (
    window.top === window &&
    state.location.pathname.split("/")[1].toLowerCase() !== "tg" &&
    !state.matches.some(({ route }) => route.path === "/tg")
  )
}

export function PwaSupport({
  router,
  production = true,
}: PwaSupportProps & { production?: boolean }) {
  const enabled = useSyncExternalStore(router.subscribe, () => canInstall(router))
  if (!enabled) return null
  return <PwaStatus production={production} />
}
