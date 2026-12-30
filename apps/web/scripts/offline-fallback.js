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
reloadLink.addEventListener("click", (event) => {
  event.preventDefault()
  reload()
})
window.addEventListener("online", update)
window.addEventListener("offline", update)
window.addEventListener("pageshow", update)
update()
