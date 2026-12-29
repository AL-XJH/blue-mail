package app

import (
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
)

// 没有字段的旧查询仍是完整的 TEXT 短语。只有识别到字段后，才按网页端
// 相同的引号边界将其余词逐个交给 SEARCH，避免先翻页再做本地过滤。
func externalIMAPTextSearch(query string) *imap.SearchCriteria {
	var criteria imap.SearchCriteria
	structured := false
	if strings.Contains(query, ":") {
		now := time.Now().UTC()
		for token := range messageSearchTokens(query) {
			term, exclude := strings.CutPrefix(token, "-")
			field, raw, _ := strings.Cut(term, ":")
			value := strings.TrimSpace(strings.ReplaceAll(raw, `"`, ""))
			if part, ok := externalIMAPFieldSearch(strings.ToLower(field), value, now); ok {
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

func externalIMAPFieldSearch(field, value string, now time.Time) (imap.SearchCriteria, bool) {
	if value == "" {
		return imap.SearchCriteria{}, false
	}
	header := func(key string) imap.SearchCriteria {
		return imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: key, Value: value}}}
	}
	switch field {
	case "after", "before", "on":
		return externalIMAPDateSearch(field, value, now)
	case "larger", "smaller":
		size, ok := parseRuleSizeValue(value)
		if !ok {
			break
		}
		// go-imap 把 0 当成未设置。用 NOT SMALLER 1 和 NOT ALL
		// 保留零字节边界，外层仍可以对整个条件取反。
		if field == "larger" {
			if size == 0 {
				return imap.SearchCriteria{Not: []imap.SearchCriteria{{Smaller: 1}}}, true
			}
			return imap.SearchCriteria{Larger: size}, true
		}
		if size == 0 {
			return imap.SearchCriteria{Not: []imap.SearchCriteria{{}}}, true
		}
		return imap.SearchCriteria{Smaller: size}, true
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

// IMAP 按 INTERNALDATE 的日历日期比较，忽略时区及信头中的发信日期。
// 相对日期沿用 Webmail 的 UTC 日历，整次查询共享同一时刻。
func externalIMAPDateSearch(field, value string, now time.Time) (imap.SearchCriteria, bool) {
	layout, years, months, days := time.DateOnly, 0, 0, 1
	if field == "on" {
		switch strings.ToLower(value) {
		case "today":
			value = now.UTC().Format(time.DateOnly)
		case "yesterday":
			value = now.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
		}
		switch len(value) {
		case 4:
			layout, years, days = "2006", 1, 0
		case 7:
			layout, months, days = "2006-01", 1, 0
		}
	}
	start, err := time.Parse(layout, value)
	if err != nil || start.Year() < 1 {
		return imap.SearchCriteria{}, false
	}
	if field == "before" {
		if start.IsZero() {
			return imap.SearchCriteria{Not: []imap.SearchCriteria{{}}}, true
		}
		return imap.SearchCriteria{Before: start}, true
	}
	part := imap.SearchCriteria{Since: start}
	if field == "on" {
		// IMAP 年份只能有四位，9999 年末不再需要上界。
		if end := start.AddDate(years, months, days); end.Year() <= 9999 {
			part.Before = end
		}
	}
	return part, true
}
