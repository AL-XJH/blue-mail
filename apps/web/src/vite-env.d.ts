/// <reference types="vite/client" />

declare const __TELEGRAM_SDK_URL__: string

interface ImportMetaEnv {
  readonly VITE_APP_VERSION?: string
  readonly VITE_RELEASE_URL?: string
}

interface ImportMeta {
  readonly env: ImportMetaEnv
}
