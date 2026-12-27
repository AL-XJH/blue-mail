import { InputModalitySync } from "@/components/input-modality-sync"
import { Toaster } from "@/components/ui/toaster"
import { LanguageDomSync } from "@/lib/language"
import { SiteTitleSync } from "@/components/site-title-sync"

// These effects are required across the app after startup, but none is needed
// to paint the initial HTML shell. Keeping them together avoids loading their
// query and toast dependencies in the public entry chunk.
export function GlobalEffects() {
  return (
    <>
      <SiteTitleSync />
      <Toaster />
      <LanguageDomSync />
      <InputModalitySync />
    </>
  )
}
