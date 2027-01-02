package app

import (
	"strings"

	"golang.org/x/net/html"
)

// Byte offsets refer to text emitted by the renderer, after HTML entity decoding.
type mailTextRange struct{ start, end int }

func mailTextPreservesWhitespace(n *html.Node, inherited bool) bool {
	preserve := inherited || n.Data == "pre"
	important := false
	for _, attr := range n.Attr {
		if attr.Key != "style" {
			continue
		}
		for declaration := range strings.SplitSeq(attr.Val, ";") {
			key, value, ok := strings.Cut(declaration, ":")
			if !ok || !strings.EqualFold(strings.TrimSpace(key), "white-space") {
				continue
			}
			value, priority, marked := strings.Cut(value, "!")
			if marked && !strings.EqualFold(strings.TrimSpace(priority), "important") || important && !marked {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(value)) {
			case "pre", "pre-wrap", "break-spaces":
				preserve = true
			case "normal", "nowrap", "pre-line", "initial":
				preserve = false
			case "inherit", "unset":
				preserve = inherited
			default:
				continue
			}
			important = marked
		}
	}
	return preserve
}

func normalizeMailTextRanges(value string, preserved []mailTextRange) string {
	if len(preserved) == 0 {
		return normalizePlainBody(value)
	}
	var out strings.Builder
	out.Grow(len(value))
	offset := 0
	for _, span := range preserved {
		out.WriteString(normalizeMailTextPart(value[offset:span.start], offset > 0, true))
		out.WriteString(value[span.start:span.end])
		offset = span.end
	}
	out.WriteString(normalizeMailTextPart(value[offset:], true, false))
	return out.String()
}

func normalizeMailTextPart(value string, before, after bool) string {
	// Added edge characters retain the separators next to preserved text. Only
	// these known positions are removed; the body is never searched or replaced.
	if before && after {
		var part strings.Builder
		part.Grow(len(value) + 2)
		part.WriteByte('x')
		part.WriteString(value)
		part.WriteByte('x')
		value = part.String()
	} else if before {
		value = "x" + value
	} else if after {
		value += "x"
	}
	value = normalizePlainBody(value)
	if before {
		value = value[1:]
	}
	if after {
		value = value[:len(value)-1]
	}
	return value
}
