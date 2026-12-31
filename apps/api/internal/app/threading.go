package app

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"unicode"
)

// normalizeMessageID accepts a single RFC 5322 msg-id and removes harmless
// formatting differences while rejecting malformed values.
func normalizeMessageID(value string) string {
	if strings.ContainsAny(value, "\r\n") {
		return ""
	}
	v := strings.TrimSpace(value)
	// 只接受完整的一对尖括号。拼接空白两侧的片段会把畸形头变成另一封信的 ID。
	if strings.HasPrefix(v, "<") && strings.HasSuffix(v, ">") {
		v = v[1 : len(v)-1]
	}
	local, domain, ok := strings.Cut(v, "@")
	if !ok || local == "" || domain == "" || strings.Contains(domain, "@") || strings.ContainsAny(v, "<>,;") || strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return ""
	}
	return strings.ToLower(v)
}

func messageIDList(value string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(token string) {
		if token == "" {
			return
		}
		if id := normalizeMessageID(token); id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	// References 和 In-Reply-To 的注释可能含地址甚至完整的 <msg-id>。
	// 注释相当于分隔空白，可嵌套并用反斜杠转义，不参与会话查询和头部重建。
	start, depth := 0, 0
	escaped := false
	for i, r := range value {
		if depth > 0 {
			switch {
			case escaped:
				escaped = false
			case r == '\\':
				escaped = true
			case r == '(':
				depth++
			case r == ')':
				depth--
				start = i + 1
			}
			continue
		}
		switch {
		case r == '(':
			add(value[start:i])
			depth = 1
		case r == '<' && i > start && value[i-1] == '>':
			// 相邻的尖括号也可以分隔两个引用。
			add(value[start:i])
			start = i
		case r == ',' || r == ';' || unicode.IsSpace(r):
			add(value[start:i])
			start = i + len(string(r))
		}
	}
	if depth == 0 {
		add(value[start:])
	}
	return out
}

// normalizeReferencesHeader re-serialises a References value so only valid
// msg-ids survive. The outbound header is built from user-supplied data on the
// reply path; dropping CR/LF here keeps BuildMIME from ever seeing them.
func normalizeReferencesHeader(value string) string {
	ids := messageIDList(value)
	if len(ids) == 0 {
		return ""
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = "<" + id + ">"
	}
	return strings.Join(parts, " ")
}

// formatMessageIDHeader renders a single msg-id with the required angle brackets.
func formatMessageIDHeader(value string) string {
	if id := normalizeMessageID(value); id != "" {
		return "<" + id + ">"
	}
	return ""
}

// 查询和 SQLite 表达式索引必须使用相同的规范化规则。
const threadMessageIDExpr = `lower(trim(message_id,'<>'))`

func threadReferenceQuery(driver, placeholders string) string {
	expr := threadMessageIDExpr
	if driver == databaseDriverMySQL {
		expr = `lower(trim(trailing '>' from trim(leading '<' from message_id)))`
	}
	return `SELECT message_id, COALESCE(thread_id,'') FROM messages
 WHERE mailbox_id=? AND message_id<>'' AND ` + expr + ` IN (` + placeholders + `)`
}

func (a *App) resolveThreadID(ctx context.Context, mailboxID, messageID, inReplyTo, references string) (string, error) {
	return a.resolveThreadIDWithDB(ctx, a.db, mailboxID, messageID, inReplyTo, references)
}

func (a *App) resolveThreadIDWithDB(ctx context.Context, db dbExecutor, mailboxID, messageID, inReplyTo, references string) (string, error) {
	mailboxID = strings.TrimSpace(mailboxID)
	if mailboxID == "" {
		return "", nil
	}
	refs := messageIDList(references)
	parents := messageIDList(inReplyTo)
	order := threadLookupOrder(refs, parents)
	ids := capThreadReferenceIDs(order, maxThreadReferenceIDs)
	// 首条引用本身也可能是回复。若被截断，在同一次查询中最后检查它所属的会话。
	if len(order) > len(ids) && len(refs) > 0 && !slices.Contains(ids, refs[0]) {
		ids = append(ids, refs[0])
	}
	if len(ids) > 0 {
		if q, ok := db.(interface {
			QueryContext(context.Context, string, ...any) (*sql.Rows, error)
		}); ok {
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
			args := make([]any, 0, len(ids)+1)
			args = append(args, mailboxID)
			for _, ref := range ids {
				args = append(args, ref)
			}
			// 只查一次：References 由发件人控制，逐条查询会被单个发件人放大成
			// 事务内的成千上万次往返。
			rows, err := q.QueryContext(ctx, threadReferenceQuery(a.config().DBDriver, placeholders), args...)
			if err != nil {
				return "", err
			}
			found := make(map[string]string, len(ids))
			for rows.Next() {
				var ref, threadID string
				if err := rows.Scan(&ref, &threadID); err != nil {
					rows.Close()
					return "", err
				}
				// 索引表达式的 trim 会同时匹配残缺或重复的尖括号，复核原始头。
				ref = normalizeMessageID(ref)
				threadID = strings.TrimSpace(threadID)
				if ref != "" && threadID != "" {
					if previous, exists := found[ref]; !exists {
						found[ref] = threadID
					} else if previous != threadID {
						// Copies can share a Message-ID but belong to different threads.
						// Keep conflicts ambiguous even if another copy follows, so
						// the next usable reference wins regardless of SQL row order.
						found[ref] = ""
					}
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return "", err
			}
			rows.Close()
			for _, ref := range ids {
				if threadID := found[ref]; threadID != "" {
					return threadID, nil
				}
			}
		}
	}
	// 没有任何引用邮件在本地：沿用旧行为，把最老的引用当作线程根；没有
	// References 时才退到父邮件，最后才是这封自己的 message-id。
	if len(refs) > 0 {
		return refs[0], nil
	}
	if len(parents) > 0 {
		return parents[0], nil
	}
	return normalizeMessageID(messageID), nil
}

const maxThreadReferenceIDs = 32

// threadLookupOrder 决定引用查询的优先级：直接父邮件最可能已经有 thread_id，
// 其次从最新的引用往回找。长引用链优先保留父邮件和最近的引用。
func threadLookupOrder(refs, parents []string) []string {
	lookup := make([]string, 0, len(refs)+len(parents))
	seen := make(map[string]bool, len(refs)+len(parents))
	push := func(id string) {
		if !seen[id] {
			seen[id] = true
			lookup = append(lookup, id)
		}
	}
	for _, id := range parents {
		push(id)
	}
	for i := len(refs) - 1; i >= 0; i-- {
		push(refs[i])
	}
	return lookup
}

func capThreadReferenceIDs(ids []string, limit int) []string {
	if len(ids) <= limit {
		return ids
	}
	return ids[:limit]
}
