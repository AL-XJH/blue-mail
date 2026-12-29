import DOMPurify from "dompurify"

// 项目的精简类型声明只覆盖字符串返回值。在此核对实际返回类型，兼容字符串实现。
const textOptions = { WHOLE_DOCUMENT: false, RETURN_DOM: true } as const

// 仅供按需加载的阅读器和写信组件使用，避免普通列表格式化引入 HTML 解析依赖。
export function stripHtml(html: string) {
  // 直接读取 DOMPurify 净化后的惰性文档，避免序列化整封信再解析一次。
  // 不把节点插入当前页面或游离 div，以免图片、视频封面等触发外部请求。
  const clean: unknown = DOMPurify.sanitize(html, textOptions)
  const body =
    typeof clean === "string" ? new DOMParser().parseFromString(clean, "text/html").body : clean
  if (!(body instanceof Element)) return ""
  // DOMPurify 允许正文内的样式。翻译判断和引用的纯文本部分都不应包含 CSS。
  body.querySelectorAll("style, script, title, template").forEach((node) => node.remove())
  // textContent 会把块级边界吃掉（<p>a</p><p>b</p> → "ab"），摘要里的
  // 词边界和段落关系都会粘连；按阅读顺序补回换行。
  body.querySelectorAll("br").forEach((node) => node.replaceWith("\n"))
  body
    .querySelectorAll("p, div, blockquote, pre, li, tr, h1, h2, h3, h4, h5, h6")
    .forEach((node) => {
      node.append("\n")
    })
  return (body.textContent || "").trim()
}
