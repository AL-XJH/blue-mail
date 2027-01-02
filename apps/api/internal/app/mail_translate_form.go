package app

import (
	"net/url"
	"strings"
)

// encodeGoogleDictForm preserves the q value order used by the batch response.
// Large batches write directly to one pre-sized form buffer.
func encodeGoogleDictForm(texts []string) string {
	size := 0
	for _, text := range texts {
		size += len(text)
	}
	if size < 1024 {
		return url.Values{"q": texts}.Encode()
	}
	escapes := 0
	for _, text := range texts {
		for i := range len(text) {
			escapes += int(dictFormByteKinds[text[i]] >> 1)
		}
	}
	var form strings.Builder
	form.Grow(size + 2*escapes + 3*len(texts) - 1)
	const hex = "0123456789ABCDEF"
	for index, text := range texts {
		if index > 0 {
			form.WriteByte('&')
		}
		form.WriteString("q=")
		start := 0
		for i := range len(text) {
			c := text[i]
			kind := dictFormByteKinds[c]
			if kind == 0 {
				continue
			}
			form.WriteString(text[start:i])
			if kind == 1 {
				form.WriteByte('+')
			} else {
				form.WriteByte('%')
				form.WriteByte(hex[c>>4])
				form.WriteByte(hex[c&15])
			}
			start = i + 1
		}
		form.WriteString(text[start:])
	}
	return form.String()
}

// 0 copies the byte, 1 emits '+', and 2 emits a percent triplet.
var dictFormByteKinds = func() (kinds [256]byte) {
	for i := range kinds {
		c := byte(i)
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
		case c == ' ':
			kinds[i] = 1
		default:
			kinds[i] = 2
		}
	}
	return kinds
}()
