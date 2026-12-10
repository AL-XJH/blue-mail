package app

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Search columns are shared by the FTS query and the LIKE fallback. They used to
// diverge: the fallback matched cc/bcc while FTS did not, so a normal-length
// query never found a Cc recipient (only 1–2 character queries fell back and
// could). Keep every consumer on one list.
const (
	messageSearchColumnList = "subject from_addr from_name to_addrs cc_addrs bcc_addrs recipient_addr snippet body_text"
	webmailSearchColumns    = messageSearchColumnList
	openAPISearchColumns    = messageSearchColumnList
	adminSearchColumns      = messageSearchColumnList
)

const messageFTSTableColumns = "subject, from_addr, from_name, to_addrs, cc_addrs, bcc_addrs, recipient_addr, snippet, body_text"

func (a *App) ensureMessageSearchFTS(ctx context.Context) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='messages_fts'`).Scan(&exists); err != nil {
		return err
	}
	created := exists == 0
	if !created {
		// 旧索引只有 to_addrs 之前那几个列：不换表的话按 Cc/Bcc 搜索永远命中不了。
		// FTS5 的列集不能 ALTER，只能丢表重建再 rebuild。
		var schemaSQL string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='table' AND name='messages_fts'`).Scan(&schemaSQL); err != nil {
			return err
		}
		if !strings.Contains(schemaSQL, "cc_addrs") || !strings.Contains(schemaSQL, "bcc_addrs") {
			if _, err := tx.ExecContext(ctx, `DROP TABLE messages_fts`); err != nil {
				return fmt.Errorf("drop legacy message search index: %w", err)
			}
			created = true
		}
	}
	var triggerCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name IN ('messages_fts_ai','messages_fts_ad','messages_fts_au')`).Scan(&triggerCount); err != nil {
		return err
	}
	// messages 表被重建过（迁移 DROP TABLE）时 FTS 表和旧 rowid 还在，
	// 触发器却随表一起没了。只数 ai 触发器会漏掉 ad/au 缺失的情况：缺失期间
	// 发生的更新/删除会永久留在索引里，搜索出来的是已经不存在的旧词。
	needsRebuild := created || triggerCount < 3
	if created {
		_, err := tx.ExecContext(ctx, `CREATE VIRTUAL TABLE messages_fts USING fts5(
			`+messageFTSTableColumns+`,
			content='messages', content_rowid='rowid', tokenize='trigram'
		)`)
		if err != nil {
			if isFTSUnavailableError(err) {
				a.log.Warn("SQLite FTS5 unavailable; falling back to LIKE message search", "error", err)
				return nil
			}
			return fmt.Errorf("create message search index: %w", err)
		}
	}

	// 触发器引用的列集必须跟新表一致，IF NOT EXISTS 不会替换旧定义。
	// 改动这里必须同步 internal/backup/install/materialize.go 的 knownTriggers：
	// 恢复校验逐条比对触发器 SQL，漏改会让所有备份恢复报 restore_verification_failed。
	for _, name := range []string{"messages_fts_ai", "messages_fts_ad", "messages_fts_au"} {
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS `+name); err != nil {
			return fmt.Errorf("drop message search trigger %s: %w", name, err)
		}
	}
	triggers := []string{
		`CREATE TRIGGER IF NOT EXISTS messages_fts_ai AFTER INSERT ON messages BEGIN
			INSERT INTO messages_fts(rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
			VALUES(new.rowid,new.subject,new.from_addr,new.from_name,new.to_addrs,new.cc_addrs,new.bcc_addrs,new.recipient_addr,new.snippet,new.body_text);
		END`,
		`CREATE TRIGGER IF NOT EXISTS messages_fts_ad AFTER DELETE ON messages BEGIN
			INSERT INTO messages_fts(messages_fts,rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
			VALUES('delete',old.rowid,old.subject,old.from_addr,old.from_name,old.to_addrs,old.cc_addrs,old.bcc_addrs,old.recipient_addr,old.snippet,old.body_text);
		END`,
		`CREATE TRIGGER IF NOT EXISTS messages_fts_au AFTER UPDATE OF subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text ON messages BEGIN
			INSERT INTO messages_fts(messages_fts,rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
			VALUES('delete',old.rowid,old.subject,old.from_addr,old.from_name,old.to_addrs,old.cc_addrs,old.bcc_addrs,old.recipient_addr,old.snippet,old.body_text);
			INSERT INTO messages_fts(rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
			VALUES(new.rowid,new.subject,new.from_addr,new.from_name,new.to_addrs,new.cc_addrs,new.bcc_addrs,new.recipient_addr,new.snippet,new.body_text);
		END`,
	}
	for _, stmt := range triggers {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create message search trigger: %w", err)
		}
	}
	if needsRebuild {
		if _, err := tx.ExecContext(ctx, `INSERT INTO messages_fts(messages_fts) VALUES('rebuild')`); err != nil {
			return fmt.Errorf("backfill message search index: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS idx_messages_search`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	a.messageSearchFTS = true
	return nil
}

func isFTSUnavailableError(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "no such module: fts5") ||
		strings.Contains(message, "no such tokenizer: trigram") ||
		strings.Contains(message, "error in tokenizer constructor")
}

func (a *App) canUseMessageFTS(query string) bool {
	if !a.messageSearchFTS {
		return false
	}
	// 只有全部词都短于 3 rune 时才必须走 LIKE；混合查询里的长词仍然能用
	// trigram FTS，不能因为夹了一个「Q3」就把整条查询退回连续短语。
	for _, term := range messageFTSTerms(query) {
		if utf8.RuneCountInString(term) >= 3 {
			return true
		}
	}
	return false
}

// q 里的 NUL 会原样进入 FTS5 MATCH 的引号短语，SQLite 直接报语法错误
// （HTTP 500）。UI 不会产生这种输入，但 URL 里可以；在进 SQL 前拒绝。
func validateMessageSearchQuery(query string) error {
	if strings.ContainsRune(query, 0) {
		return fmt.Errorf("search query contains invalid control characters")
	}
	return nil
}

func messageFTSLiteralQuery(query, columns string) string {
	terms := messageFTSTerms(query)
	// 退回整串短语时必须用「去掉引号后的词串」：原始 query 里的引号会在
	// messageFTSPhrase 里被写成 `"""foo bar"""`，trigram 分词器下永远 0 命中
	// （实测：`{a} : "foo bar"` 命中，`{a} : """foo bar"""` 不命中）。
	if len(terms) < 2 {
		return messageFTSPhrase(strings.Join(terms, " "), columns)
	}
	phrases := make([]string, 0, len(terms))
	for _, term := range terms {
		// trigram 分词器对 <3 rune 的短语必然 0 命中。丢掉短词，保留其余
		// 长词的 AND 语义；把所有词拼成连续短语会让「Q3 report」要求二者
		// 相邻，重新引入多关键词搜索查不到的问题。
		if utf8.RuneCountInString(term) < 3 {
			continue
		}
		phrases = append(phrases, messageFTSPhrase(term, columns))
	}
	// canUseMessageFTS 已保证混合查询至少有一个长词；这里兼容直接调用。
	if len(phrases) == 0 {
		return messageFTSPhrase(strings.Join(terms, " "), columns)
	}
	return strings.Join(phrases, " AND ")
}

func messageFTSPhrase(text, columns string) string {
	// 双引号一并去掉：词本身不需要它，而 FTS5 字符串里的转义双引号在
	// trigram 分词器下会变成被索引的字符序列，让整条查询 0 命中。
	literal := strings.Join(strings.Fields(strings.ReplaceAll(text, `"`, " ")), " ")
	return "{" + columns + `} : "` + literal + `"`
}

// messageFTSTerms 按空白切词；双引号包裹的内容算一个短语（引号本身不进查询）。
// 以前整串当成一个连续短语，多关键词搜索等于要求原文里连续出现全部词，
// 绝大多数正常查询都查不到东西。
func messageFTSTerms(query string) []string {
	terms := make([]string, 0, 4)
	var current strings.Builder
	inQuote := false
	flush := func() {
		if current.Len() > 0 {
			terms = append(terms, current.String())
			current.Reset()
		}
	}
	for _, r := range query {
		switch {
		case r == '"':
			inQuote = !inQuote
		case !inQuote && unicode.IsSpace(r):
			flush()
		default:
			current.WriteRune(r)
		}
	}
	flush()
	return terms
}
