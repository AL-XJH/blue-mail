// 修改静态离线壳时递增版本并更新对应的完整性摘要（pwa-shell.test.tsx 校验）。
const cachePrefix = "blue-mail-offline-"
// 只预缓存完整性校验通过的静态资源。
const shell = new Map([
  ["/apple-touch-icon.png", "sha256-N6d/FLTUr81Rk6+PuEMCwnWQCrppxRre6U2fZgl5+b8="],
  ["/icon-192.png", "sha256-8JkhdCnwkgioHznuUcMX+JLvBjX/OqGRUwZOtpLWTcU="],
  ["/icon-512.png", "sha256-Lu6YntZdqrnmwG9BzbeHehZdAeMqzWy6esH7r6ios5M="],
  ["/manifest.webmanifest", "sha256-TsV4sTXHuqNJq2Ek73pozTqosO850qM1rdgwOI/J16I="],
  ["/maskable-512.png", "sha256-n0YaAUYqUqupr6B7/8FRLgyIpAjcVsucTDUiQsTnVwA="],
  ["/offline.html", "sha256-Quqm8wR0vG3BXLjPBFmIrt0T6XqI7I77ftGT625AS6A="],
  ["/offline.js", "sha256-IwA10WVELa8vVQUbF+xJjZIC1v7S30HBN28lBYQjMzk="],
  ["/pwa-192.png", "sha256-8JkhdCnwkgioHznuUcMX+JLvBjX/OqGRUwZOtpLWTcU="],
  ["/pwa-512.png", "sha256-Lu6YntZdqrnmwG9BzbeHehZdAeMqzWy6esH7r6ios5M="],
])
// 离线脚本变更时隔离新旧缓存，避免安装中的 worker 覆盖仍在使用的脚本。
const cacheName = cachePrefix + "v8-" + shell.get("/offline.js")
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

function offlinePage() {
  return new Response(
    `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>暂时无法连接 · LapisMail</title>
  <style>
    :root {
      color-scheme: light dark;
      font: 1rem/1.5 system-ui, sans-serif;
      --background: #f6f8fc;
      --surface: #fff;
      --text: #182235;
      --muted: #4e5c72;
      --border: #d7deea;
      --accent: #1d56d3;
      --accent-hover: #1746ad;
      --on-accent: #fff;
      --accent-soft: #ecf2ff;
      --shadow: 0 12px 32px -20px #18284f59;
    }
    @media (prefers-color-scheme: dark) {
      :root {
        --background: #11141d;
        --surface: #191e2a;
        --text: #f3f5fa;
        --muted: #b0bace;
        --border: #3a455b;
        --accent: #5593f7;
        --accent-hover: #b4ccff;
        --on-accent: #111d38;
        --accent-soft: #242f49;
        --shadow: 0 16px 32px -18px #000b;
      }
    }
    * { box-sizing: border-box }
    body {
      margin: 0;
      min-height: 100vh;
      min-height: 100svh;
      display: grid;
      place-items: center;
      padding: 1rem;
      background: var(--background);
      color: var(--text);
    }
    main {
      display: grid;
      justify-items: center;
      width: min(100%, 24rem);
      padding: clamp(1rem, 5vw, 2rem);
      border: 1px solid var(--border);
      border-radius: .875rem;
      background: var(--surface);
      box-shadow: var(--shadow);
      text-align: center;
    }
    .icon {
      display: grid;
      place-items: center;
      width: 3rem;
      height: 3rem;
      margin-bottom: .875rem;
      border: 1px solid var(--border);
      border-radius: .625rem;
      background: var(--accent-soft);
      color: var(--accent);
    }
    h1 { font-size: clamp(1.125rem, 5vw, 1.375rem); line-height: 1.4; margin: 0; text-wrap: balance }
    p { margin: .5rem 0 1.25rem; color: var(--muted); text-wrap: balance }
    a {
      display: block;
      width: 100%;
      padding: .625rem 1rem;
      border: 1px solid transparent;
      border-radius: .5rem;
      color: var(--on-accent);
      background: var(--accent);
      font-weight: 600;
      text-decoration: none;
    }
    @media (hover: hover) { a:hover { background: var(--accent-hover) } }
    label:not([hidden]) {
      display: flex;
      align-items: center;
      justify-content: center;
      gap: .5rem;
      width: 100%;
      margin-top: .625rem;
      padding: .75rem .5rem;
      border: 1px solid var(--border);
      border-radius: .5rem;
      color: var(--muted);
      font-size: .875rem;
      cursor: pointer;
    }
    input { flex: none; margin: 0; width: 1rem; height: 1rem; accent-color: var(--accent) }
    :focus-visible { outline: 2px solid var(--accent); outline-offset: 3px }
    @media (forced-colors: active) {
      a { color: LinkText; border-color: LinkText; text-decoration: underline }
      :focus-visible { outline-color: Highlight }
    }
  </style>
</head>
<body>
  <main>
    <span class="icon" aria-hidden="true">
      <svg width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">
        <path d="m3 3 18 18M2 8.82a15 15 0 0 1 2.7-1.8m4.05-1.45A15 15 0 0 1 22 8.82M5 12.86a10 10 0 0 1 3.17-1.74m6.03-.25a10 10 0 0 1 4.8 1.99M8.5 16.43a5 5 0 0 1 7 0M12 20h.01" />
      </svg>
    </span>
    <h1>暂时无法连接邮箱</h1>
    <p role="status">请检查网络连接，稍后重试。</p>
    <a href="">重新加载</a>
    <label hidden><input type="checkbox" autocomplete="off">联网后自动重试一次</label>
  </main>
  <script>
    const message = document.querySelector("p")
    const reloadLink = document.querySelector("a")
    const retry = document.querySelector("input")
    const option = document.querySelector("label")
    function reload() {
      retry.checked = false
      location.reload()
    }
    function update() {
      if (navigator.onLine === false) {
        message.textContent = "设备已离线，请检查网络连接。"
        option.hidden = false
      } else if (!option.hidden) {
        if (document.activeElement === retry) reloadLink.focus()
        option.hidden = true
        message.textContent = "设备已联网，可以重新加载邮箱。"
        if (retry.checked) reload()
      }
    }
    reloadLink.addEventListener("click", event => {
      event.preventDefault()
      reload()
    })
    window.addEventListener("online", update)
    window.addEventListener("offline", update)
    window.addEventListener("pageshow", update)
    update()
  </script>
</body>
</html>`,
    {
      status: 503,
      headers: {
        "Content-Type": "text/html; charset=utf-8",
        "Cache-Control": "no-store",
        "Referrer-Policy": "no-referrer",
        // 仅授权上面的固定脚本。用 reload 保留片段，地址无需拼入页面。
        "Content-Security-Policy":
          "default-src 'none'; script-src 'sha256-BtX9P6pGzWklJX7pvaExpKhKpULl8blLGXHOaeik8vU='; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
      },
    }
  )
}
