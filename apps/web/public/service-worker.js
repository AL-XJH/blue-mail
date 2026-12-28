// 修改静态离线壳时递增版本并更新对应的完整性摘要（pwa-shell.test.tsx 校验）。
const cachePrefix = "blue-mail-offline-"
const cacheName = cachePrefix + "v4"
const offlinePage = "/offline.html"
// 部署期间缺少文件时，SPA 可能以 200 返回入口 HTML。让 addAll 整批拒绝内容不符的响应。
const shell = new Map([
  [offlinePage, "sha256-7UaGWXA4H9QWEs7ZNSJhU/o1GeBe+7c1WbgnjL3fOqs="],
  ["/offline.js", "sha256-IIE3Iu9NiQqVA8B04FaQW/wr7GZQEc1BYsiP/XZnl9c="],
  ["/manifest.webmanifest", "sha256-5EBI9FDSxR5c3/SYrwjYs0RFc+wlGNvLKlwhe3bVSpE="],
  ["/pwa-192.png", "sha256-BczER95IGcIFcEJFGve4CXKWLRNQN5gnRiE6J0Fh5wQ="],
  ["/pwa-512.png", "sha256-VzgJsm9Deb4odIDHwZBiVtbsWLVrkW30Quk49tb3+UY="],
])
const pages = new Set([
  "/",
  "/index.html",
  "/login",
  "/register",
  "/mail",
  "/mail/starred",
  "/profile",
  "/admin",
])

self.addEventListener("install", (event) => {
  // 唯一的缓存写入点。固定 URL、无凭据、拒绝重定向，整组成功才安装。
  const requests = Array.from(
    shell,
    ([path, integrity]) =>
      new Request(new URL(path, self.location.origin), {
        cache: "no-store",
        integrity,
        credentials: "omit",
        mode: "same-origin",
        redirect: "error",
        referrerPolicy: "no-referrer",
      })
  )
  event.waitUntil(caches.open(cacheName).then((cache) => cache.addAll(requests)))
})

self.addEventListener("activate", (event) => {
  event.waitUntil(
    (async () => {
      const keys = await caches.keys()
      await Promise.all(
        keys
          .filter((key) => key.startsWith(cachePrefix) && key !== cacheName)
          .map((key) => caches.delete(key))
      )
      await self.clients.claim()
    })()
  )
})

self.addEventListener("fetch", (event) => {
  const { request } = event
  if (request.method !== "GET") return
  const url = new URL(request.url)
  if (url.origin !== self.location.origin) return

  // 只兜底应用的顶层导航。API、附件、邮件 iframe、Telegram 和未知路径均交给浏览器。
  const page =
    request.mode === "navigate" &&
    request.destination === "document" &&
    pages.has(url.pathname.replace(/\/$/, "") || "/")
  if (!page && (url.search || !shell.has(url.pathname))) return

  // 不掩盖 HTTP 错误，不将响应或带邮箱参数的 URL 写入缓存。
  event.respondWith(
    fetch(request).catch(async () => {
      const fallback = await caches.match(page ? offlinePage : url.pathname, { cacheName })
      return fallback ?? Response.error()
    })
  )
})
