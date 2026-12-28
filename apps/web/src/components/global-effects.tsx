import { useEffect } from "react"
import { watchAppearance } from "@/lib/theme"
import { InputModalitySync } from "@/components/input-modality-sync"
import { PwaSupport, type PwaSupportProps } from "@/components/pwa-support"
import { Toaster } from "@/components/ui/toaster"
import { LanguageDomSync } from "@/lib/language"
import { SiteTitleSync } from "@/components/site-title-sync"

// These effects are required across the app after startup, but none is needed
// to paint the initial HTML shell. Keeping them together avoids loading their
// query and toast dependencies in the public entry chunk.
export function GlobalEffects({ router }: PwaSupportProps) {
  useEffect(() => watchAppearance(), [])
  return (
    <>
      <SiteTitleSync router={router} />
      {import.meta.env.PROD && <PwaSupport router={router} />}
      <Toaster />
      <LanguageDomSync />
      <InputModalitySync />
    </>
  )
}
