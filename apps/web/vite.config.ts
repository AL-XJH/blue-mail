import { createHash } from "node:crypto"
import { readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import react from "@vitejs/plugin-react"
import { defineConfig, minifySync, type Plugin } from "vite"

// React Router 7.18's package export map points at its development files even
// for production Vite builds. Resolve the sibling production entry points to
// avoid shipping development diagnostics and branches in the client bundle.
const reactRouterDomEntry = fileURLToPath(import.meta.resolve("react-router-dom"))
const reactRouterProductionDirectory = path.resolve(
  path.dirname(reactRouterDomEntry),
  "../../react-router/dist/production"
)

// public 下的普通脚本不会经过 Vite 的模块压缩。生产环境仍以同源经典脚本
// 交付，版本号取实际下发内容的哈希。开发服务器直接提供未压缩的源文件。
function startupScripts(): Plugin {
  const assets = new Map<string, string>()
  let themeScript: string

  function scriptUrl(name: string, build: boolean) {
    let source = readFileSync(path.resolve(import.meta.dirname, "public", name), "utf8")
    if (build) {
      const result = minifySync(name, source, {
        module: false,
        codegen: { legalComments: "inline" },
      })
      if (result.errors.length)
        throw new Error(name + " could not be minified", { cause: result.errors })
      source = result.code
      assets.set(name, source)
    }
    const version = createHash("sha256").update(source).digest("hex").slice(0, 16)
    return `/${name}?v=${version}`
  }

  return {
    name: "startup-scripts",
    config(_, { command }) {
      themeScript = scriptUrl("theme-boot.js", command === "build")
      const sdk = scriptUrl("telegram-web-app.js", command === "build")
      return { define: { __TELEGRAM_SDK_URL__: JSON.stringify(sdk) } }
    },
    generateBundle() {
      for (const [fileName, source] of assets) this.emitFile({ type: "asset", fileName, source })
    },
    transformIndexHtml: {
      order: "pre",
      // 只在小程序路由加载 SDK，避免普通页面收集并保存 URL 片段。
      handler: (html) =>
        html
          .replace('<script src="/telegram-web-app.js"></script>', "")
          .replace('src="/theme-boot.js"', `src="${themeScript}"`),
    },
  }
}

const startupScreen = readFileSync(path.join(import.meta.dirname, "scripts/startup.html"), "utf8")
const startupStyles = readFileSync(path.join(import.meta.dirname, "scripts/startup.css"), "utf8")

export default defineConfig({
  plugins: [
    react(),
    startupScripts(),
    {
      name: "startup-screen",
      // 首屏样式随 HTML 下发，不等待框架分块。首次渲染时 React 会替换根节点内的占位内容。
      transformIndexHtml: {
        order: "pre",
        handler: (html) => ({
          html: html.replace(
            '<div id="root"></div>',
            `${startupScreen}<div id="root" inert></div>`
          ),
          tags: [{ tag: "style", children: startupStyles, injectTo: "head" }],
        }),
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
  build: {
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            // 合并同一页面会一起请求的小模块。只收录列出的文件，防止把它们
            // 依赖的通用组件、React Query 或图标一起移入某个页面的分块。
            {
              name: "query-hooks",
              test: /[\\/]@tanstack[\\/](?:react-query|query-core)[\\/]/,
              includeDependenciesRecursively: false,
            },
            {
              name: "mail-validation",
              test: /[\\/]src[\\/]lib[\\/](?:mail-validation|mail-pagination|draft-identity)\.ts$/,
              includeDependenciesRecursively: false,
            },
            {
              name: "list-tools",
              // 刷新图标与 useMinSpin 同时使用，避免单独请求图标组件。
              test: /[\\/]src[\\/](?:lib[\\/](?:clipboard|display-mode|display-preference|mail-storage|permissions|use-min-spin|use-debounced-value|command-palette)\.tsx?|components[\\/]refresh-icon\.tsx)$/,
              includeDependenciesRecursively: false,
            },
            {
              name: "form-fields",
              test: /[\\/]src[\\/]components[\\/]ui[\\/](?:input|password-input|label|native-select)\.tsx$/,
              includeDependenciesRecursively: false,
            },
            {
              // 登录、注册和全局标题同步都会读取公开设置及默认站点名。
              name: "auth-api",
              test: /[\\/]src[\\/]lib[\\/](?:api-request|auth-api|constants|ui-errors)\.ts$/,
              includeDependenciesRecursively: false,
            },
            {
              name: "auth-challenge",
              test: /[\\/]src[\\/](?:components[\\/]turnstile-box\.tsx|hooks[\\/]use-retry-after\.ts)$/,
              includeDependenciesRecursively: false,
            },
            {
              // 审计和邮件摘要共用查询与筛选控件，正文仍在打开详情时加载。
              name: "admin-mail-activity",
              test: /[\\/]src[\\/](?:components[\\/]admin-(?:messages|send-audit|activity-controls)\.tsx|hooks[\\/]use-admin-activity-filters\.ts)$/,
              includeDependenciesRecursively: false,
            },
            {
              name: "status-badge",
              test: /[\\/]src[\\/]components[\\/](?:status-badge|ui[\\/]badge)\.tsx$/,
              includeDependenciesRecursively: false,
            },
            {
              // 列表只需地址处理，内嵌图与附件工具留到正文加载。
              name: "mail-address",
              test: /[\\/]src[\\/]lib[\\/]compose-address\.ts$/,
              includeDependenciesRecursively: false,
            },
            {
              name: "mail-message-links",
              test: /[\\/]src[\\/]lib[\\/]mail-inline-images\.ts$/,
              includeDependenciesRecursively: false,
            },
            {
              name: "mail-reader-tools",
              test: /[\\/]src[\\/]lib[\\/]mail-format\.ts$/,
              includeDependenciesRecursively: false,
            },
            {
              name: "mail-search",
              test: /[\\/]src[\\/]lib[\\/]mail-search\.ts$/,
              includeDependenciesRecursively: false,
            },
            {
              name: "mail-state",
              test: /[\\/]src[\\/]lib[\\/]mail-(?:selection|message-cache)\.ts$/,
              includeDependenciesRecursively: false,
            },
            {
              name: "dialogs",
              // 账号管理与后台表单都已加载弹窗和忙碌图标，按钮标签无需单独请求。
              test: /[\\/]src[\\/]components[\\/](?:action-label|confirm-dialog|ui[\\/]dialog)\.tsx$/,
              includeDependenciesRecursively: false,
            },
            // 入口引用所有懒加载分块的文件名。单独缓存首屏框架，页面改动时可复用。
            // 限定首屏依赖，避免把富文本编辑器、二维码等按需模块提前下载。
            { name: "framework", test: /[\\/]node_modules[\\/]/, tags: ["$initial"], priority: 2 },
            // 登录、注册共享的导航和认证图标原本各占一个数百字节的请求。
            {
              name: "auth-icons",
              test: /[\\/]lucide-react[\\/]dist[\\/]esm[\\/]icons[\\/](?:arrow-left|arrow-right|key-round|link-horizontal|lock-keyhole|mail|user-plus|eye|eye-off|loader-circle)\.mjs$/,
            },
            // 只合并原本独立下发的小图标。小程序复用收件箱图标，管理页复用操作图标，
            // 两者都无需为邮件列表下载整套图标。
            {
              name: "inbox-icons",
              test: /[\\/]lucide-react[\\/]dist[\\/]esm[\\/]icons[\\/](?:inbox|search|send|star|paperclip|pencil-line)\.mjs$/,
            },
            {
              name: "action-icons",
              test: /[\\/]lucide-react[\\/]dist[\\/]esm[\\/]icons[\\/](?:circle|copy|shield-check|mail-open|check|chevron-down|chevron-up)\.mjs$/,
            },
            // 个人资料和邮件界面的重试、提示图标共用一次请求。
            {
              name: "feedback-icons",
              test: /[\\/]lucide-react[\\/]dist[\\/]esm[\\/]icons[\\/](?:rotate-ccw|circle-exclamation-point)\.mjs$/,
            },
            {
              name: "message-icons",
              test: /[\\/]lucide-react[\\/]dist[\\/]esm[\\/]icons[\\/](?:clock-3|rotate-ccw-clock|mail-check|reply|trash|plus)\.mjs$/,
            },
          ],
        },
      },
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
