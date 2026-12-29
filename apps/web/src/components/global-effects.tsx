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
const syncAdminTheme = () => {}

export function GlobalEffects({ router }: PwaSupportProps) {
  useEffect(() => {
    // 未上传时接口返回 204。只有成功解码自定义图标才替换默认资源，
    // 初始化期间管理员若已上传或删除，则以带版本参数的新地址为准。
    const icon = document.querySelector<HTMLLinkElement>('link[rel="icon"]')
    if (!icon || icon.getAttribute("href") !== "/favicon.ico") return
    const custom = new Image()
    custom.onload = () => {
      if (icon.getAttribute("href") === "/favicon.ico") icon.href = custom.src
    }
    custom.src = "/api/favicon.ico?site"
    return () => {
      custom.onload = null
    }
  }, [])
  const admin = useSyncExternalStore(router.subscribe, () =>
    router.state.matches.some(({ route }) => route.path === "admin")
  )
  useEffect(() => watchAppearance(admin ? syncAdminTheme : undefined), [admin])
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
