import { watchSiteIcon } from "@/lib/site-icon"
import { useEffect, useSyncExternalStore } from "react"
import { watchAppearance } from "@/lib/theme"
import { InputModalitySync } from "@/components/input-modality-sync"
import { PwaSupport, type PwaSupportProps } from "@/components/pwa-support"
import { Toaster } from "@/components/ui/toaster"
import { LanguageDomSync } from "@/lib/language"
import { SiteTitleSync } from "@/components/site-title-sync"

// These effects are required across the app after startup, but none is needed
// to paint the initial HTML shell. Keeping them together avoids loading their
// query and toast dependencies in the public entry chunk.
const syncSidebarTheme = () => {}

export function GlobalEffects({ router }: PwaSupportProps) {
  const hasAppearancePicker = useSyncExternalStore(router.subscribe, () =>
    router.state.matches.some(
      ({ route }) => route.index || route.path === "profile" || route.path === "admin"
    )
  )
  useEffect(watchSiteIcon, [])
  useEffect(
    () => watchAppearance(hasAppearancePicker ? syncSidebarTheme : undefined),
    [hasAppearancePicker]
  )
  return (
    <>
      <SiteTitleSync router={router} />
      <PwaSupport router={router} production={import.meta.env.PROD} />
      <Toaster />
      <LanguageDomSync />
      <InputModalitySync />
    </>
  )
}
