// 仅在静态离线页重试，保留原始深链，避免刷新正在写信的窗口。
const delays = [3000, 10000, 30000]
let timer
let probe
let reconnecting = false
// 首次导航从第一档延时开始；用户勾选联网重试时另有一次立即检查。
let nextAttempt = 1
// 只有首次导航默认允许探测。重载或历史恢复后必须重新取得同意。
let manual = performance.getEntriesByType("navigation")[0]?.type !== "navigate"

function stopChecks() {
  window.clearTimeout(timer)
  probe?.abort()
  probe = undefined
}

function reconnect() {
  if (reconnecting) return
  stopChecks()
  manual = true
  retry.checked = false
  reconnecting = true
  // 导航可能被用户中止。只防止连点，不永久禁用手动重试。
  window.setTimeout(() => (reconnecting = false), 1500)
  if (location.pathname === "/offline.html") location.replace("/")
  else location.reload()
}

const reload = document.querySelector("a")
reload.addEventListener("click", (event) => {
  event.preventDefault()
  reconnect()
})

function schedule() {
  const index = nextAttempt - 1
  if (index >= delays.length) {
    manual = true
    return
  }
  if (navigator.onLine && !document.hidden) {
    timer = window.setTimeout(() => checkConnection(), delays[index])
  }
}

// online 只表示网络接口可用。先确认站点恢复，且不向探测请求附加深链或凭据。
async function checkConnection() {
  if (manual || reconnecting || probe || !navigator.onLine || document.hidden) return
  if (nextAttempt > delays.length) {
    manual = true
    return
  }
  nextAttempt += 1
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
  else schedule()
}

const retry = document.querySelector("input")
const option = document.querySelector("label")
const message = document.querySelector("p")
function stopAutomaticRetry() {
  manual = true
  retry.checked = false
  stopChecks()
}
function updateConnection() {
  if (!navigator.onLine) {
    stopChecks()
    message.textContent = "设备已离线，请检查网络连接。"
    option.hidden = false
    manual = true
  } else if (!option.hidden) {
    if (document.activeElement === retry) reload.focus()
    option.hidden = true
    message.textContent = "设备已联网，可以重新加载邮箱。"
    if (retry.checked) {
      retry.checked = false
      nextAttempt = 0
      manual = false
    }
    if (!manual) void checkConnection()
  }
}
window.addEventListener("offline", updateConnection)
window.addEventListener("online", updateConnection)
window.addEventListener("pageshow", (event) => {
  if (event.persisted) stopAutomaticRetry()
  updateConnection()
})
if (!navigator.onLine) updateConnection()
window.addEventListener("pagehide", stopAutomaticRetry)
document.addEventListener("visibilitychange", () => {
  if (document.hidden) stopChecks()
  else if (!manual) void checkConnection()
})

// 首次导航才自动探测，避免 HEAD 成功但页面 GET 仍失败时循环刷新。
if (!manual) schedule()
