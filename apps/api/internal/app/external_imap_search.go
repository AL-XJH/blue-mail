package app

import (
	"strings"

	"github.com/emersion/go-imap/v2"
)

// 没有字段的旧查询仍是完整的 TEXT 短语。只有识别到字段后，才按网页端
// 相同的引号边界将其余词逐个交给 SEARCH，避免先翻页再做本地过滤。
func externalIMAPTextSearch(query string) *imap.SearchCriteria {
	var criteria imap.SearchCriteria
	structured := false
	if strings.Contains(query, ":") {
		for token := range messageSearchTokens(query) {
			term, exclude := strings.CutPrefix(token, "-")
			field, raw, _ := strings.Cut(term, ":")
			value := strings.TrimSpace(strings.ReplaceAll(raw, `"`, ""))
			if part, ok := externalIMAPFieldSearch(strings.ToLower(field), value); ok {
				structured = true
				if exclude {
					criteria.Not = append(criteria.Not, part)
				} else {
					criteria.And(&part)
				}
			} else if text := strings.ReplaceAll(token, `"`, ""); text != "" {
				criteria.Text = append(criteria.Text, text)
			}
		}
	}
	if !structured {
		// 整段加引号允许按字面搜索类似 from: 的内容。
		if len(query) > 2 && strings.Count(query, `"`) == 2 && query[0] == '"' && query[len(query)-1] == '"' {
			query = query[1 : len(query)-1]
		}
		criteria.Text = []string{query}
	}
	return &criteria
}

func externalIMAPFieldSearch(field, value string) (imap.SearchCriteria, bool) {
	if value == "" {
		return imap.SearchCriteria{}, false
	}
	header := func(key string) imap.SearchCriteria {
		return imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: key, Value: value}}}
	}
	switch field {
	case "subject", "from", "cc", "bcc", "reply-to":
		return header(field), true
	case "header-to":
		return header("to"), true
	case "to", "participant":
		// 和本地搜索一样，to: 包括抄送和密送。排除时 NOT 需覆盖整个 OR。
		or := func(a, b imap.SearchCriteria) imap.SearchCriteria {
			return imap.SearchCriteria{Or: [][2]imap.SearchCriteria{{a, b}}}
		}
		match := or(header("to"), or(header("cc"), header("bcc")))
		if field == "participant" {
			match = or(header("from"), match)
		}
		return match, true
	case "body":
		return imap.SearchCriteria{Body: []string{value}}, true
	case "is":
		switch strings.ToLower(value) {
		case "read":
			return imap.SearchCriteria{Flag: []imap.Flag{imap.FlagSeen}}, true
		case "unread":
			return imap.SearchCriteria{NotFlag: []imap.Flag{imap.FlagSeen}}, true
		case "starred":
			return imap.SearchCriteria{Flag: []imap.Flag{imap.FlagFlagged}}, true
		case "unstarred":
			return imap.SearchCriteria{NotFlag: []imap.Flag{imap.FlagFlagged}}, true
		}
	}
	return imap.SearchCriteria{}, false
}
