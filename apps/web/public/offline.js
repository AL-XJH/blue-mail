// 仅在静态离线页重试，保留原始深链，避免刷新正在写信的窗口。
const delays = [3000, 10000, 30000]
let timer
let probe
let reconnecting = false

function stopChecks() {
  window.clearTimeout(timer)
  probe?.abort()
  probe = undefined
}

function reconnect() {
  if (reconnecting) return
  stopChecks()
  reconnecting = true
  // 导航可能被用户中止。只防止连点，不永久禁用手动重试。
  window.setTimeout(() => (reconnecting = false), 1500)
  if (location.pathname === "/offline.html") location.replace("/")
  else location.reload()
}

document.querySelector("a").addEventListener("click", (event) => {
  event.preventDefault()
  reconnect()
})

function schedule(index) {
  if (index < delays.length && navigator.onLine && !document.hidden) {
    timer = window.setTimeout(() => checkConnection(index + 1), delays[index])
  }
}

// online 只表示网络接口可用。先确认站点恢复，且不向探测请求附加深链或凭据。
async function checkConnection(next = 0) {
  if (reconnecting || probe || !navigator.onLine || document.hidden) return
  window.clearTimeout(timer)
  const controller = new AbortController()
  probe = controller
  timer = window.setTimeout(() => controller.abort(), 5000)
  let ready = false
  try {
    const response = await fetch("/index.html", {
      method: "HEAD",
      signal: controller.signal,
      cache: "no-store",
      credentials: "omit",
      referrerPolicy: "no-referrer",
      redirect: "error",
    })
    ready = response.status === 200 && !controller.signal.aborted
  } catch {
    // 超时和断网都计入有限重试次数。
  }
  if (probe !== controller) return
  window.clearTimeout(timer)
  probe = undefined
  if (ready && navigator.onLine && !document.hidden) reconnect()
  else schedule(next)
}

window.addEventListener("offline", stopChecks)
window.addEventListener("online", () => checkConnection())
window.addEventListener("pagehide", stopChecks)
document.addEventListener("visibilitychange", () => {
  if (document.hidden) stopChecks()
  else void checkConnection()
})

// 首次导航才自动探测，避免 HEAD 成功但页面 GET 仍失败时循环刷新。
if (performance.getEntriesByType("navigation")[0]?.type === "navigate") schedule(0)
