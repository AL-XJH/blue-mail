import { watchSiteIcon } from "@/lib/site-icon"
import { memo, useEffect } from "react"
import { watchAppearance } from "@/lib/theme"
import { InputModalitySync } from "@/components/input-modality-sync"
import { PwaSupport } from "@/components/pwa-support"
import { Toaster } from "@/components/ui/toaster"
import { LanguageDomSync } from "@/lib/language"
import { SiteTitleSync } from "@/components/site-title-sync"

// These effects are required across the app after startup, but none is needed
// to paint the initial HTML shell. Keeping them together avoids loading their
// query and toast dependencies in the public entry chunk.
const syncSidebarTheme = () => {}

export const GlobalEffects = memo(function GlobalEffects({ path }: { path?: string }) {
  const hasAppearancePicker = path === "/" || path === "profile" || path === "admin"
  useEffect(watchSiteIcon, [])
  useEffect(
    () => watchAppearance(hasAppearancePicker ? syncSidebarTheme : undefined),
    [hasAppearancePicker]
  )
  return (
    <>
      <SiteTitleSync path={path} />
      <PwaSupport production={import.meta.env.PROD} />
      <Toaster />
      <LanguageDomSync />
      <InputModalitySync />
    </>
  )
})
