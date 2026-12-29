// 仅在打开普通网页时提供断网提示。不存储页面、请求地址、邮件或 API 响应。
const pages = new Set(["/", "/mail", "/mail/starred", "/login", "/register", "/profile", "/admin"])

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

self.addEventListener("fetch", (event) => {
  const { request } = event
  if (request.method !== "GET" || request.mode !== "navigate" || request.destination !== "document")
    return
  const url = new URL(request.url)
  if (url.origin !== self.location.origin || !matchesPage(url.pathname)) return
  // 保留服务器原始响应，包括重定向、认证错误与维护页面。只有网络失败才兜底。
  event.respondWith(fetch(request).catch(offlinePage))
})

function offlinePage() {
  return new Response(
    `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="theme-color" media="(prefers-color-scheme: light) and (forced-colors: none)" content="#f6f8fc">
  <meta name="theme-color" media="(prefers-color-scheme: dark) and (forced-colors: none)" content="#11141d">
  <title>暂时无法连接 · BlueMail</title>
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
        --accent: #93b4ff;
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
      background: radial-gradient(ellipse at top, var(--accent-soft), transparent 65%), var(--background);
      color: var(--text);
    }
    main {
      display: grid;
      justify-items: center;
      width: min(100%, 24rem);
      padding: clamp(1.5rem, 5vw, 2rem) clamp(1rem, 5vw, 2rem);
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
      margin-bottom: 1.25rem;
      border: 1px solid var(--border);
      border-radius: .625rem;
      background: var(--accent-soft);
      color: var(--accent);
    }
    h1 { font-size: clamp(1.125rem, 5vw, 1.25rem); line-height: 1.5; font-weight: 600; margin: 0; text-wrap: balance }
    p { margin: .375rem 0 1.5rem; font-size: .875rem; color: var(--muted); text-wrap: balance }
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
      margin-top: .75rem;
      padding: .75rem .5rem;
      border: 1px solid var(--border);
      border-radius: .5rem;
      color: var(--muted);
      font-size: .875rem;
      cursor: pointer;
    }
    @media (prefers-reduced-motion: no-preference) {
      a, label { transition: background-color .15s ease, border-color .15s ease, color .15s ease }
    }
    @media (hover: hover) {
      label:hover { background: var(--accent-soft); color: var(--text) }
    }
    label:has(:checked) {
      background: var(--accent-soft);
      border-color: var(--accent);
      color: var(--text);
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
    const manual = document.querySelector("a")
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
        if (document.activeElement === retry) manual.focus()
        option.hidden = true
        message.textContent = "设备已联网，可以重新加载邮箱。"
        if (retry.checked) reload()
      }
    }
    manual.addEventListener("click", event => {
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
          "default-src 'none'; script-src 'sha256-zzcpbIKYyjZ2291I8aCt1j2++JlkkI60TzfoBf/X8OU='; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
      },
    }
  )
}
