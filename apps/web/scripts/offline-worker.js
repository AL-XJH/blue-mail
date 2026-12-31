const cachePrefix = "blue-mail-offline-"
// 只预缓存完整性校验通过的静态资源。
const shell = new Map([
  ["/apple-touch-icon.png", "sha256-N6d/FLTUr81Rk6+PuEMCwnWQCrppxRre6U2fZgl5+b8="],
  ["/icon-192.png", "sha256-8JkhdCnwkgioHznuUcMX+JLvBjX/OqGRUwZOtpLWTcU="],
  ["/icon-512.png", "sha256-Lu6YntZdqrnmwG9BzbeHehZdAeMqzWy6esH7r6ios5M="],
  ["/manifest.webmanifest", 'MANIFEST_INTEGRITY'],
  ["/maskable-512.png", "sha256-n0YaAUYqUqupr6B7/8FRLgyIpAjcVsucTDUiQsTnVwA="],
  ["/offline.html", 'OFFLINE_HTML_INTEGRITY'],
  ["/offline.js", 'OFFLINE_JS_INTEGRITY'],
  ["/pwa-192.png", "sha256-8JkhdCnwkgioHznuUcMX+JLvBjX/OqGRUwZOtpLWTcU="],
  ["/pwa-512.png", "sha256-Lu6YntZdqrnmwG9BzbeHehZdAeMqzWy6esH7r6ios5M="],
])
// 更换清单、离线文档或脚本时隔离缓存，避免安装中的 worker 覆盖旧版资源。
const cacheName =
  cachePrefix +
  "v8-" +
  ["/manifest.webmanifest", "/offline.html", "/offline.js"].map((path) => shell.get(path)).join("-")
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

function matchesPage(pathname) {
  try {
    // 路由逐段解码，编码的斜杠不会变成段分隔符。只在匹配时归一化。
    const path = pathname
      .split("/")
      .map((segment) => decodeURIComponent(segment).replaceAll("/", "%2F"))
      .join("/")
      .toLowerCase()
      .replace(/\/+$/, "") || "/"
    return pages.has(path)
  } catch {
    return false
  }
}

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
    matchesPage(url.pathname)
  if (!page && (url.search || !shell.has(url.pathname))) return

  // 不掩盖 HTTP 错误，不将响应或带邮箱参数的 URL 写入缓存。
  event.respondWith(
    fetch(request).catch(async () => {
      try {
        const fallback = await caches.match(page ? "/offline.html" : url.pathname, { cacheName })
        if (fallback && !page) return fallback
        if (fallback) return new Response(fallback.body, {
          status: 503,
          headers: {
            "Content-Type": "text/html; charset=utf-8",
            "Cache-Control": "no-store",
            "Referrer-Policy": "no-referrer",
            "Content-Security-Policy": "default-src 'none'; script-src 'self'; connect-src 'self'; img-src 'self'; manifest-src 'self'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
          },
        })
      } catch {
        // 缓存被清理或暂不可用时，仍提供自包含的重试页面。
      }
      return page ? offlinePage() : Response.error()
    })
  )
})

const fallbackHtml = [
  'OFFLINE_FALLBACK_HTML',
].join("\n")

function offlinePage() {
  return new Response(
    fallbackHtml,
    {
      status: 503,
      headers: {
        "Content-Type": "text/html; charset=utf-8",
        "Cache-Control": "no-store",
        "Referrer-Policy": "no-referrer",
        // 仅授权上面的固定脚本。用 reload 保留片段，地址无需拼入页面。
        "Content-Security-Policy":
          'OFFLINE_FALLBACK_CSP',
      },
    }
  )
}
