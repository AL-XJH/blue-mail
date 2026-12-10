package app

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// htmlToPlainText 把邮件 HTML 转成可读纯文本：保留段落、列表和换行，
// 丢掉脚本、样式和头部元数据。
//
// 直接调用 util.go 的 stripTags 会把整封邮件压成一行——TG 推送要「发全文」时
// 那种一坨的文本没法读，所以这里单独按块级元素补换行。
func htmlToPlainText(source string) string {
	if strings.TrimSpace(source) == "" {
		return ""
	}
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return strings.Join(strings.Fields(stripTags(source)), " ")
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		var anchorHref string
		var anchorStart int
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			switch tag {
			case "script", "style", "head", "title", "noscript", "template", "svg":
				return
			case "br":
				b.WriteByte('\n')
				return
			case "li":
				b.WriteByte('\n')
				b.WriteString("• ")
			case "td", "th":
				// 压缩过的表格邮件里 <td> 之间没有空白，直接拼接会把
				// 单元格糊成 "Price$10"，这里补一个分隔空格。
				b.WriteByte(' ')
			case "p", "div", "tr", "blockquote", "section", "article", "table", "ul", "ol",
				"h1", "h2", "h3", "h4", "h5", "h6":
				b.WriteByte('\n')
			}
			if tag == "a" {
				for _, attr := range n.Attr {
					if strings.EqualFold(attr.Key, "href") {
						anchorHref = strings.TrimSpace(attr.Val)
						lower := strings.ToLower(anchorHref)
						if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
							anchorHref = ""
						}
						break
					}
				}
				anchorStart = b.Len()
			}
		}
		if n.Type == html.TextNode {
			// html.Parse 建树时已经解过实体；再解一次会把正文里的
			// "&lt;script&gt;" 还原成字面 <script>，改写转义示例。
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "a" && anchorHref != "" {
				linkText := strings.TrimSpace(b.String()[anchorStart:])
				switch {
				case linkText == "":
					b.WriteString(anchorHref)
				case !strings.Contains(linkText, anchorHref):
					// 锚点文字和地址不同（如「点击这里」）时补上目标地址，
					// 否则纯文本正文里链接目的地会彻底丢失。
					b.WriteString(" (")
					b.WriteString(anchorHref)
					b.WriteByte(')')
				}
			}
			switch tag {
			case "p", "div", "tr", "blockquote", "section", "article", "table", "li",
				"h1", "h2", "h3", "h4", "h5", "h6":
				b.WriteByte('\n')
			}
		}
	}
	walk(doc)
	return normalizePlainBody(b.String())
}

var styleSheetSignalPattern = regexp.MustCompile(`(?i)(@media\s|!important|font-family\s*:|text-decoration\s*:|background-color\s*:|border-collapse\s*:)`)

// looksLikeStyleSheet 判断一段 text/plain 是否其实是 HTML 里的 CSS。
// 有些发件系统会把 <style> 内容塞进 text/plain 部件；直接用这段做摘要，
// 列表和 Telegram 推送就会变成 "a:hover { ... } @media ..."。
func looksLikeStyleSheet(value string) bool {
	if !strings.ContainsAny(value, "{}") {
		return false
	}
	matches := styleSheetSignalPattern.FindAllString(value, -1)
	return len(matches) >= 2 || strings.Contains(strings.ToLower(value), "@media")
}

// normalizePlainBody 压掉多余空白：行尾空格、连续空行、行内连续空格。
func normalizePlainBody(value string) string {
	lines := strings.Split(strings.ReplaceAll(value, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	blank := 0
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		// 列表项之间不留空行：• 开头的行如果前面是空行，把空行去掉
		if strings.HasPrefix(line, "• ") && len(out) > 0 && out[len(out)-1] == "" {
			out = out[:len(out)-1]
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// plainTextLooksDerivedFromRich 判断单行 text/plain 是否只是从 HTML 剥标签得到的。
// 去掉空白和列表符号后能落在 HTML 文本里，才认为两者是同一份内容；否则宁可
// 保留发件人提供的 text/plain，避免用无关的 HTML 正文替换验证码等原始文案。
func plainTextLooksDerivedFromRich(text, rich string) bool {
	compact := func(value string) string {
		var b strings.Builder
		for _, r := range value {
			if unicode.IsSpace(r) || r == '•' {
				continue
			}
			b.WriteRune(r)
		}
		return b.String()
	}
	textCompact := compact(text)
	return textCompact != "" && strings.Contains(compact(rich), textCompact)
}

// emailPlainBody 取邮件正文的纯文本。
//
// 优先 text/plain，但有个例外：只有 HTML 的邮件入库时 body_text 是「剥标签压成一行」
// 的产物（没有换行、段落全糊在一起），这时候用 HTML 重新转一遍可读性好得多。
func emailPlainBody(bodyText, bodyHTML, snippet string) string {
	text := normalizePlainBody(bodyText)
	rich := htmlToPlainText(bodyHTML)
	if rich != "" && looksLikeStyleSheet(text) {
		// text/plain 是 CSS 垃圾时，HTML 版本才是真正正文。
		return rich
	}
	switch {
	case rich == "":
		if looksLikeStyleSheet(text) {
			// HTML 为空/不可解析时 rich 为空，此时 text 里的 CSS 没有
			// 可替换的正文，只能回落到摘要，不能把样式表当正文推送。
			return normalizePlainBody(snippet)
		}
		if text != "" {
			return text
		}
		return normalizePlainBody(snippet)
	case text == "":
		return rich
	case !strings.Contains(text, "\n") && strings.Count(rich, "\n") >= 2 && plainTextLooksDerivedFromRich(text, rich):
		// 纯文本是一整行且与 HTML 正文一致 → 说明这段文字是从 HTML 剥出来的
		return rich
	default:
		return text
	}
}

// telegramEscapeText 转义 Telegram HTML 模式里有含义的字符。
func telegramEscapeText(value string) string {
	value = strings.ReplaceAll(value, "&", "&amp;")
	value = strings.ReplaceAll(value, "<", "&lt;")
	value = strings.ReplaceAll(value, ">", "&gt;")
	return value
}

// telegramChunkHTML 把一段正文转成 Telegram HTML。
func telegramChunkHTML(chunk string) string {
	return telegramEscapeText(chunk)
}
