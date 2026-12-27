import { createHash } from "node:crypto"
import { readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import react from "@vitejs/plugin-react"
import { defineConfig } from "vite"

// React Router 7.18's package export map points at its development files even
// for production Vite builds. Resolve the sibling production entry points to
// avoid shipping development diagnostics and branches in the client bundle.
const reactRouterDomEntry = fileURLToPath(import.meta.resolve("react-router-dom"))
const reactRouterProductionDirectory = path.resolve(
  path.dirname(reactRouterDomEntry),
  "../../react-router/dist/production"
)

// public 下的启动脚本不会自动带上 Vite 的内容哈希。内容变化时更新 URL，
// 避免短缓存或同大小、同时间戳的 304 让新入口继续使用旧脚本。
function startupScriptUrl(name: string) {
  const source = readFileSync(path.resolve(import.meta.dirname, "public", name))
  const version = createHash("sha256").update(source).digest("hex").slice(0, 16)
  return `/${name}?v=${version}`
}

const themeScript = startupScriptUrl("theme-boot.js")

export default defineConfig({
  define: {
    __TELEGRAM_SDK_URL__: JSON.stringify(startupScriptUrl("telegram-web-app.js")),
  },
  plugins: [
    react(),
    {
      name: "miniapp-sdk-on-demand",
      // 通用 HTML 入口不再同步执行 SDK，避免在普通网页收集并保存 URL 片段。
      transformIndexHtml: {
        order: "pre",
        handler: (html) =>
          html
            .replace('<script src="/telegram-web-app.js"></script>', "")
            .replace('src="/theme-boot.js"', `src="${themeScript}"`),
      },
    },
  ],
  resolve: {
    alias: {
      "@": path.resolve(import.meta.dirname, "./src"),
      "react-router/dom": path.join(reactRouterProductionDirectory, "dom-export.mjs"),
      "react-router": path.join(reactRouterProductionDirectory, "index.mjs"),
    },
  },
  server: {
    port: 5173,
    proxy: {
      "/api": "http://localhost:8080",
      "/healthz": "http://localhost:8080",
    },
  },
})
