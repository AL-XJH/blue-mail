package app

import (
	"regexp"
	"strconv"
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
	return mailHTMLText(source, true)
}

// 入库的纯文本还会进入摘要、检索和翻译。链接参数只在需要展开地址的通知里补充。
func mailHTMLText(source string, includeLinks bool) string {
	if strings.TrimSpace(source) == "" {
		return ""
	}
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return strings.Join(strings.Fields(stripTags(source)), " ")
	}
	return renderMailText(doc, includeLinks, true)
}

// 只处理节点自身的 display 和 hidden，不解析外部或嵌入样式表。
// 相同优先级取最后一条 display 声明，供隐藏和块级分隔共用。
func mailTextDisplay(n *html.Node) string {
	var display string
	var important bool
	for _, attr := range n.Attr {
		switch attr.Key {
		case "hidden":
			return "none"
		case "style":
			for declaration := range strings.SplitSeq(attr.Val, ";") {
				key, value, ok := strings.Cut(declaration, ":")
				if !ok || !strings.EqualFold(strings.TrimSpace(key), "display") {
					continue
				}
				value, priority, marked := strings.Cut(value, "!")
				if marked && !strings.EqualFold(strings.TrimSpace(priority), "important") || important && !marked {
					continue
				}
				display = strings.TrimSpace(value)
				important = marked
			}
		}
	}
	return display
}

func mailTextHidden(n *html.Node) bool {
	return strings.EqualFold(mailTextDisplay(n), "none")
}

func renderMailText(doc *html.Node, includeLinks, numberLists bool) string {
	var b strings.Builder
	var preserved []mailTextRange
	preserveRange := func(start int) {
		if start == b.Len() {
			return
		}
		if n := len(preserved); n > 0 && preserved[n-1].end == start {
			preserved[n-1].end = b.Len()
		} else {
			preserved = append(preserved, mailTextRange{start, b.Len()})
		}
	}
	lineBreak := func() {
		if b.Len() > 0 && b.String()[b.Len()-1] != '\n' {
			b.WriteByte('\n')
		}
	}
	markerEnd := -1
	var walk func(*html.Node, *mailOrderedList, bool)
	walk = func(n *html.Node, parentList *mailOrderedList, preserve bool) {
		var anchorHref string
		var anchorStart int
		var childList *mailOrderedList
		orderedItem := false
		block := false
		if n.Type == html.ElementNode {
			display := mailTextDisplay(n)
			if strings.EqualFold(display, "none") {
				return
			}
			preserve = mailTextPreservesWhitespace(n, preserve)
			block = strings.EqualFold(display, "block")
			tag := strings.ToLower(n.Data)
			switch tag {
			case "script", "style", "head", "title", "noscript", "template", "svg":
				return
			case "img":
				// 用替代文字描述图片，不输出 src 或 CID，也不访问远程资源。
				for _, attr := range n.Attr {
					if attr.Key == "alt" {
						if alt := strings.TrimSpace(attr.Val); alt != "" {
							b.WriteByte(' ')
							b.WriteString(alt)
							b.WriteByte(' ')
						}
						break
					}
				}
				return
			case "br":
				start := b.Len()
				b.WriteByte('\n')
				if preserve {
					preserveRange(start)
				}
				return
			case "hr":
				lineBreak()
				return
			case "li":
				orderedItem = parentList != nil
				if orderedItem {
					lineBreak()
					if value, ok := mailListNumber(n, "value"); ok {
						parentList.next = value
					}
					b.WriteString(strconv.FormatInt(parentList.next, 10))
					b.WriteString(". ")
					parentList.next += parentList.step
					markerEnd = b.Len()
				} else {
					b.WriteByte('\n')
					b.WriteString("• ")
				}
			case "ol":
				b.WriteByte('\n')
				if numberLists {
					list := newMailOrderedList(n)
					childList = &list
				}
			case "td", "th":
				// 压缩过的表格邮件里 <td> 之间没有空白，直接拼接会把
				// 单元格糊成 "Price$10"，这里补一个分隔空格。
				b.WriteByte(' ')
			case "p", "div", "pre", "center", "tr", "blockquote", "section", "article", "table", "ul",
				"dl", "dt", "dd", "h1", "h2", "h3", "h4", "h5", "h6":
				if markerEnd != b.Len() {
					b.WriteByte('\n')
				}
			}
			if block && markerEnd != b.Len() {
				lineBreak()
			}
			if includeLinks && tag == "a" {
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
			start := b.Len()
			if markerEnd == b.Len() && !preserve {
				b.WriteString(strings.TrimLeftFunc(n.Data, unicode.IsSpace))
			} else {
				b.WriteString(n.Data)
			}
			if preserve {
				preserveRange(start)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if childList != nil && c.Type == html.TextNode && strings.TrimSpace(c.Data) == "" {
				continue
			}
			walk(c, childList, preserve)
		}
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "a" && anchorHref != "" {
				linkText := strings.TrimSpace(b.String()[anchorStart:])
				switch {
				case linkText == "":
					b.WriteString(anchorHref)
				case !mailLinkTextShowsTarget(linkText, anchorHref):
					// 锚点文字和地址不同（如「点击这里」）时补上目标地址，
					// 否则纯文本正文里链接目的地会彻底丢失。
					b.WriteString(" (")
					b.WriteString(anchorHref)
					b.WriteByte(')')
				}
			}
			switch tag {
			case "li":
				if orderedItem {
					lineBreak()
				} else {
					b.WriteByte('\n')
				}
			case "p", "div", "pre", "center", "tr", "blockquote", "section", "article", "table",
				"dl", "dt", "dd", "h1", "h2", "h3", "h4", "h5", "h6":
				b.WriteByte('\n')
			}
			if block && markerEnd != b.Len() {
				lineBreak()
			}
		}
	}
	walk(doc, nil, false)
	return normalizeMailTextRanges(b.String(), preserved)
}

// URL 可能只是另一个地址的路径前缀或参数。仅在独立显示完整地址时去重。
func mailLinkTextShowsTarget(text, target string) bool {
	if len(text) <= len(target) {
		return text == target
	}
	for word := range strings.FieldsSeq(text) {
		if word == target {
			return true
		}
	}
	return false
}

type mailOrderedList struct {
	next, step int64
}

func newMailOrderedList(n *html.Node) mailOrderedList {
	list := mailOrderedList{next: 1, step: 1}
	for _, attr := range n.Attr {
		if attr.Key == "reversed" {
			list.step = -1
			break
		}
	}
	if start, ok := mailListNumber(n, "start"); ok {
		list.next = start
	} else if list.step < 0 {
		list.next = 0
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && c.Data == "li" && !mailTextHidden(c) {
				list.next++
			}
		}
	}
	return list
}

func mailListNumber(n *html.Node, key string) (int64, bool) {
	for _, attr := range n.Attr {
		if attr.Key == key {
			number, err := strconv.ParseInt(strings.TrimSpace(attr.Val), 10, 32)
			return number, err == nil
		}
	}
	return 0, false
}

var styleSheetSignalPattern = regexp.MustCompile(`(?i)(@media\s|!important|font-family\s*:|text-decoration\s*:|background-color\s*:|border-collapse\s*:)`)

// looksLikeStyleSheet 判断一段 text/plain 是否其实是 HTML 里的 CSS。
// 有些发件系统会把 <style> 内容塞进 text/plain 部件；直接用这段做摘要，
// 列表和 Telegram 推送就会变成 "a:hover { ... } @media ..."。
func looksLikeStyleSheet(value string) bool {
	if !strings.ContainsAny(value, "{}") {
		return false
	}
	matches := styleSheetSignalPattern.FindAllString(value, 2)
	return len(matches) >= 2 || strings.Contains(strings.ToLower(value), "@media")
}

var plainBodySpaceMax = func() rune {
	var highest rune
	if table := unicode.White_Space; table != nil {
		if n := len(table.R16); n > 0 {
			highest = rune(table.R16[n-1].Hi)
		}
		if n := len(table.R32); n > 0 {
			highest = max(highest, rune(table.R32[n-1].Hi))
		}
	}
	if highest <= 0 || highest > unicode.MaxRune {
		return unicode.MaxRune
	}
	return highest
}()

// 入库和通知可能重复整理同一份正文。已符合空白规则时直接复用原字符串。
func isNormalizedPlainBody(value string) bool {
	prev := '\n'
	for i, r := range value {
		switch r {
		case ' ':
			if prev == ' ' || prev == '\n' {
				return false
			}
		case '\n':
			if i == 0 || prev == ' ' {
				return false
			}
			if prev == '\n' && (value[i-2] == '\n' || strings.HasPrefix(value[i+1:], "• ")) {
				return false
			}
		default:
			if r <= plainBodySpaceMax && (r <= '\r' || r >= 0x80) && unicode.IsSpace(r) {
				return false
			}
		}
		prev = r
	}
	return prev != ' ' && prev != '\n'
}

// normalizePlainBody 压掉多余空白：行尾空格、连续空行、行内连续空格。
func normalizePlainBody(value string) string {
	if value == "" || isNormalizedPlainBody(value) {
		return value
	}
	var out strings.Builder
	out.Grow(min(len(value), 64<<10))
	// 延后写入换行，空行最多保留一个。逐行逐词处理，不为所有行和词构造切片。
	blank := false
	for line := range strings.SplitSeq(value, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			blank = true
			continue
		}
		first := true
		for word := range strings.FieldsSeq(line) {
			if first {
				if out.Len() > 0 {
					out.WriteByte('\n')
					// 独立的 • 不算列表项，只有后面还有文字才去掉额外空行。
					if blank && !(word == "•" && len(line) > len(word)) {
						out.WriteByte('\n')
					}
				}
				first = false
			} else {
				out.WriteByte(' ')
			}
			out.WriteString(word)
		}
		blank = false
	}
	return out.String()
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

// 只用于决定是否需要解析 HTML。标签大小写和属性前的 HTML 空白
// 不应决定纯文本通知能否补全链接，实际地址仍由 renderMailText 筛选。
var mailAnchorPattern = regexp.MustCompile(`<[aA][ \t\r\n\f]`)

// emailPlainBody 优先保留原始纯文本。旧版剥标签产生的单行正文仍从 HTML 恢复段落。
func emailPlainBody(bodyText, bodyHTML, snippet string) string {
	return emailPlainBodyWithLayout(bodyText, bodyHTML, snippet, false)
}

// Full notification pages retain the selected text part's indentation and
// spacing. Compact cards apply their own whitespace folding when rendered.
func emailPlainBodyWithLayout(bodyText, bodyHTML, snippet string, preserveLayout bool) string {
	text := normalizePlainBody(bodyText)
	plain := text
	if preserveLayout {
		plain = strings.ReplaceAll(strings.Trim(bodyText, "\r\n"), "\r\n", "\n")
	}
	css := looksLikeStyleSheet(text)
	multiline := !css && strings.Contains(text, "\n")
	if !css && text != "" && preserveLayout && plain != text {
		return plain
	}
	hasLinks := mailAnchorPattern.MatchString(bodyHTML)
	if multiline && !hasLinks {
		return plain
	}
	var rich string
	if !css && text != "" && hasLinks {
		// 复用节点树。只在可见文字相同时给新生成的正文补回链接，避免覆盖独立的多行纯文本。
		doc, err := html.Parse(strings.NewReader(bodyHTML))
		if err != nil {
			return plain
		}
		if renderMailText(doc, false, true) == text {
			return renderMailText(doc, true, true)
		}
		// 旧版将有序列表写成圆点。兼容已入库的纯文本，继续补全通知链接。
		if strings.ContainsRune(text, '•') && renderMailText(doc, false, false) == text {
			return renderMailText(doc, true, false)
		}
		if multiline {
			return plain
		}
		rich = renderMailText(doc, true, true)
	} else {
		rich = htmlToPlainText(bodyHTML)
	}
	switch {
	case css || text == "":
		if rich != "" {
			return rich
		}
		return normalizePlainBody(snippet)
	case strings.Count(rich, "\n") >= 2 && plainTextLooksDerivedFromRich(text, rich):
		return rich
	default:
		return plain
	}
}

var telegramTextEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// telegramEscapeText 转义 Telegram HTML 模式里有含义的字符。
func telegramEscapeText(value string) string {
	amp := strings.IndexByte(value, '&')
	lt := strings.IndexByte(value, '<')
	gt := strings.IndexByte(value, '>')
	// ReplaceAll needs only one allocation when a single kind is present.
	// Keep that path, and avoid intermediate strings for mixed content.
	switch {
	case amp < 0 && lt < 0 && gt < 0:
		return value
	case lt < 0 && gt < 0:
		return strings.ReplaceAll(value, "&", "&amp;")
	case amp < 0 && gt < 0:
		return strings.ReplaceAll(value, "<", "&lt;")
	case amp < 0 && lt < 0:
		return strings.ReplaceAll(value, ">", "&gt;")
	}
	return telegramTextEscaper.Replace(value)
}

// telegramChunkHTML 把一段正文转成 Telegram HTML。
func telegramChunkHTML(chunk string) string {
	return telegramEscapeText(chunk)
}

// decodeFlowedText 按 RFC 3676 在传输编码和字符集解码后合并软换行。
// 延迟写入行尾，直到确认下一行仍在同一引用层级和段落内。
func decodeFlowedText(text string, delSp bool) string {
	// BOM 是正文起始标记，不能参与首行引用深度和填充空格的识别。
	text = strings.TrimPrefix(text, "\ufeff")
	var out strings.Builder
	out.Grow(len(text))
	var pending string
	previousDepth := 0
	for text != "" {
		line, rest, more := strings.Cut(text, "\n")
		text = rest
		newline := ""
		if more {
			newline = "\n"
			if strings.HasSuffix(line, "\r") {
				line = line[:len(line)-1]
				newline = "\r\n"
			}
		}
		// 先识别引用，再移除发送方为行首空格、From 或 > 添加的一个空格。
		depth := len(line) - len(strings.TrimLeft(line, ">"))
		content := strings.TrimPrefix(line[depth:], " ")
		signature := content == "-- "
		if pending != "" && depth == previousDepth && !signature && content != "" {
			if !delSp {
				out.WriteByte(' ')
			}
		} else {
			out.WriteString(pending)
			out.WriteString(line[:depth])
			// 保留段首引用标记后的视觉间距，避免把引文中原样的 > 显示成更深一层引用。
			if depth > 0 && len(line)-depth > len(content) {
				out.WriteByte(' ')
			}
		}
		pending = ""
		if newline != "" && !signature && strings.HasSuffix(content, " ") {
			out.WriteString(content[:len(content)-1])
			pending = " " + newline
			previousDepth = depth
		} else {
			out.WriteString(content)
			out.WriteString(newline)
		}
	}
	out.WriteString(pending)
	return out.String()
}
