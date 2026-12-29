package app

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"mime"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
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
	if _, err := a.db.ExecContext(ctx, mailboxUsageIndex); err != nil {
		return fmt.Errorf("create mailbox usage index: %w", err)
	}
	// Only index recognized calendar, contact and forwarded-message parts.
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_attachments_special_kind
 ON attachments((`+specialAttachmentKindSQL+`),message_id) WHERE (`+specialAttachmentKindSQL+`) IS NOT NULL`); err != nil {
		return fmt.Errorf("create special attachment index: %w", err)
	}
	// 退信、回执和附带邮件通常只占很小一部分。只索引 message/*，普通附件不占索引空间。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_attachments_message_mime
 ON attachments(lower(content_type),message_id) WHERE lower(content_type) GLOB 'message/*'`); err != nil {
		return fmt.Errorf("create message MIME filter index: %w", err)
	}
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_attachments_inline_image
 ON attachments(message_id) WHERE `+sqliteInlineImageSQL); err != nil {
		return fmt.Errorf("create inline image filter index: %w", err)
	}
	// 全邮箱星标索引按时间混排所有文件夹。文件夹内的星标筛选和总数
	// 只需读取该文件夹的星标，保留原索引供跨文件夹的星标视图使用。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_messages_starred_folder_received_id
 ON messages(mailbox_id,folder_id,received_at DESC,id DESC) WHERE is_starred=1`); err != nil {
		return fmt.Errorf("create starred folder filter index: %w", err)
	}
	// 未读视图也要按时间和 ID 稳定翻页。只保留未读行，避免从最近的已读邮件逐封回表。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_messages_unread_folder_received_id
 ON messages(mailbox_id,folder_id,received_at DESC,id DESC) WHERE is_read=0`); err != nil {
		return fmt.Errorf("create unread filter index: %w", err)
	}
	// filter=attachments 和 has:attachment 共用同一个标记。只索引带附件的行，
	// 文件夹分页按收件时间直接定位，统计总数时也不必扫描其余邮件。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_messages_with_attachments
 ON messages(mailbox_id,folder_id,received_at DESC,id DESC) WHERE has_attachments=1`); err != nil {
		return fmt.Errorf("create attachment filter index: %w", err)
	}
	// 将少量带 Reply-To 的邮件按文件夹分页顺序放在部分索引中。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_messages_with_reply_to
 ON messages(mailbox_id,folder_id,received_at DESC,id DESC) WHERE reply_to<>''`); err != nil {
		return fmt.Errorf("create Reply-To filter index: %w", err)
	}
	// cc: 和 bcc: 的非空条件各自匹配 OR 的一支，共用一个按文件夹排序的
	// 部分索引。地址仍由原查询匹配，不在索引中复制收件人列表。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_messages_with_copy_recipients
 ON messages(mailbox_id,folder_id,received_at DESC,id DESC)
 WHERE cc_addrs NOT IN ('[]','null') OR bcc_addrs NOT IN ('[]','null')`); err != nil {
		return fmt.Errorf("create Cc/Bcc filter index: %w", err)
	}
	// 精确发件人查询在数据库中对两端做同样的大小写折叠。按邮箱和地址
	// 先缩小候选范围，不在索引里重复存储文件夹、时间及邮件 ID。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_messages_mailbox_sender
 ON messages(mailbox_id,lower(from_addr)) WHERE mailbox_id IS NOT NULL`); err != nil {
		return fmt.Errorf("create sender address index: %w", err)
	}
	// Message-ID 引用查找需忽略大小写与尖括号，普通 message_id 索引无法匹配。
	// 在 SQLite 搜索索引初始化时单独建立，FTS5 不可用回滚时也能保留。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_messages_thread_reference
  ON messages(mailbox_id,`+threadMessageIDExpr+`) WHERE message_id<>''`); err != nil {
		return fmt.Errorf("create thread reference index: %w", err)
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// 列名相同也可能使用了默认分词器、UNINDEXED 或不同的内容表。
	// 与下方触发器一样核对 SQLite 保存的完整定义，沿用原建表语句避免正常启动时重建。
	const createFTS = `CREATE VIRTUAL TABLE messages_fts USING fts5(
			` + messageFTSTableColumns + `,
			content='messages', content_rowid='rowid', tokenize='trigram'
		)`
	var matches bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master
 WHERE type='table' AND name='messages_fts' AND sql=?)`, createFTS).Scan(&matches); err != nil {
		return err
	}
	created := !matches
	if created {
		if _, err := tx.ExecContext(ctx, "DROP TABLE IF EXISTS messages_fts"); err != nil {
			return fmt.Errorf("drop legacy message search index: %w", err)
		}
		_, err := tx.ExecContext(ctx, createFTS)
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
	triggers := []string{
		`CREATE TRIGGER messages_fts_ai AFTER INSERT ON messages BEGIN
			INSERT INTO messages_fts(rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
			VALUES(new.rowid,new.subject,new.from_addr,new.from_name,new.to_addrs,new.cc_addrs,new.bcc_addrs,new.recipient_addr,new.snippet,new.body_text);
		END`,
		`CREATE TRIGGER messages_fts_ad AFTER DELETE ON messages BEGIN
			INSERT INTO messages_fts(messages_fts,rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
			VALUES('delete',old.rowid,old.subject,old.from_addr,old.from_name,old.to_addrs,old.cc_addrs,old.bcc_addrs,old.recipient_addr,old.snippet,old.body_text);
		END`,
		`CREATE TRIGGER messages_fts_au AFTER UPDATE OF subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text ON messages BEGIN
			INSERT INTO messages_fts(messages_fts,rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
			VALUES('delete',old.rowid,old.subject,old.from_addr,old.from_name,old.to_addrs,old.cc_addrs,old.bcc_addrs,old.recipient_addr,old.snippet,old.body_text);
			INSERT INTO messages_fts(rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
			VALUES(new.rowid,new.subject,new.from_addr,new.from_name,new.to_addrs,new.cc_addrs,new.bcc_addrs,new.recipient_addr,new.snippet,new.body_text);
		END`,
	}
	// 只核对名称会漏掉旧触发器未监听的列。即使换回新定义，历史命中仍是旧的。
	// 使用 SQLite 实际保存的 CREATE TRIGGER 形式，定义一致时不改表也不重建索引。
	var triggerCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master
 WHERE type='trigger' AND tbl_name='messages' AND sql IN (?,?,?)`, triggers[0], triggers[1], triggers[2]).Scan(&triggerCount); err != nil {
		return err
	}
	if created || triggerCount != len(triggers) {
		for _, name := range []string{"messages_fts_ai", "messages_fts_ad", "messages_fts_au"} {
			if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS `+name); err != nil {
				return fmt.Errorf("drop message search trigger %s: %w", name, err)
			}
		}
		for _, stmt := range triggers {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("create message search trigger: %w", err)
			}
		}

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

var errSearchPatternTooLong = errors.New("search query is too long")

// q 里的 NUL 会原样进入 FTS5 MATCH 的引号短语，SQLite 直接报语法错误
// （HTTP 500）。UI 不会产生这种输入，但 URL 里可以；在进 SQL 前拒绝。
func validateMessageSearchQuery(query string) error {
	if !utf8.ValidString(query) || strings.ContainsRune(query, 0) {
		return fmt.Errorf("search query contains invalid control characters")
	}
	// SQLite 默认允许 50000 字节的 LIKE 模式。两端各有一个通配符，
	// 字面量中的 %、_ 和反斜杠还需要额外的转义字节。
	const maxPatternBytes = 50000
	if len(query) > (maxPatternBytes-2)/2 && (len(query) > maxPatternBytes-2 || len(escapeLike(query)) > maxPatternBytes-2) {
		return errSearchPatternTooLong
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

// 地址列表以 JSON 写入，& 等字符在地址列和普通文本列里的表示不同。
func recipientSearchLiteral(term string) string {
	encoded := jsonEncode(term)
	return encoded[1 : len(encoded)-1]
}

// 地址以 JSON 数组存储。分隔符和转义串的一部分也会被 LIKE 和 trigram
// 命中，例如 r&d 会写成 r\u0026d，不能因此匹配 26d 或 cc:0。
func recipientJSONMayMatch(term string) bool {
	if strings.ContainsAny(term, `[],"\`) {
		return true
	}
	// 编码器对 HTML 特殊字符和行分隔符的转义。匹配可能从转义的中间
	// 开始并延伸到地址后缀，或完全落在转义内部。
	prefix := strings.ToLower(term[:min(len(term), 5)])
	for _, esc := range []string{"u0026", "u003c", "u003e", "u2028", "u2029"} {
		if len(term) <= len(esc) && strings.Contains(esc, prefix) {
			return true
		}
		for i := range len(esc) {
			if strings.HasPrefix(prefix, esc[i:]) {
				return true
			}
		}
	}
	return false
}

// 只接受实际地址的子串。旧库中损坏的地址列按空列表处理。
func decodedRecipientExists(column, condition string) string {
	return `EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(` + column + `) THEN ` + column + ` ELSE '[]' END) addr
 WHERE typeof(addr.key)='integer' AND addr.type='text' AND ` + condition + `)`
}

func decodedRecipientLike(column string) string {
	return decodedRecipientExists(column, `LOWER(addr.value) LIKE LOWER(?) ESCAPE '\'`)
}

// 与 cc:/bcc: 使用相同的非空条件，让 SQLite 可复用部分索引。
func (a *App) hasRecipient(column string) string {
	present := column + " NOT IN ('[]','null') AND "
	if a.config().DBDriver == databaseDriverSQLite {
		return present + decodedRecipientExists(column, "TRIM(addr.value)<>''")
	}
	return present + column + " LIKE '%@%'"
}

func (a *App) recipientLikePattern(term string) (string, bool, error) {
	literal := recipientSearchLiteral(term)
	// JSON 转义后可能超过 LIKE 模式长度上限，保留原有校验。
	if err := validateMessageSearchQuery(literal); err != nil {
		return "", false, err
	}
	decode := a.config().DBDriver == databaseDriverSQLite && recipientJSONMayMatch(term)
	if decode {
		literal = term
	}
	return "%" + escapeLike(literal) + "%", decode, nil
}

func recipientLike(column string, decode bool) string {
	predicate := `LOWER(` + column + `) LIKE LOWER(?) ESCAPE '\'`
	if decode {
		predicate = decodedRecipientLike(column)
	}
	return column + " NOT IN ('[]','null') AND " + predicate
}

// 只在地址列补搜转义形式，避免命中正文中的字面转义串。括号保留多词 AND 语义。
func includeFTSRecipientLiteral(phrase, term string) string {
	if encoded := recipientSearchLiteral(term); encoded != term {
		return "(" + phrase + " OR {to_addrs cc_addrs bcc_addrs} : " + messageFTSQuotedLiteral(encoded) + ")"
	}
	return phrase
}

func messageFTSPhrase(text, columns string) string {
	phrase := "{" + columns + "} : " + messageFTSQuotedLiteral(text)
	if columns == messageSearchColumnList {
		return includeFTSRecipientLiteral(phrase, text)
	}
	return phrase
}

func messageFTSQuotedLiteral(text string) string {
	// 双引号一并去掉：词本身不需要它，而 FTS5 字符串里的转义双引号在
	// trigram 分词器下会变成被索引的字符序列，让整条查询 0 命中。
	// 引号内的连续空格和制表符属于短语。折叠它们会让正文与附件名、LIKE 的命中不一致。
	literal := strings.TrimSpace(strings.ReplaceAll(text, "\"", " "))
	return `"` + literal + `"`
}

// 保留原始引号，Webmail 才能区分 from:"Jane Doe" 与字面短语 "from:Jane Doe"。
func messageSearchTokens(query string) iter.Seq[string] {
	return func(yield func(string) bool) {
		start := -1
		quoted := false
		for i, r := range query {
			if !quoted && unicode.IsSpace(r) {
				if start >= 0 && !yield(query[start:i]) {
					return
				}
				start = -1
				continue
			}
			if start < 0 {
				start = i
			}
			if r == '"' {
				quoted = !quoted
			}
		}
		if start >= 0 {
			yield(query[start:])
		}
	}
}

func messageFTSTerms(query string) []string {
	terms := make([]string, 0, 4)
	for token := range messageSearchTokens(query) {
		if term := strings.ReplaceAll(token, "\"", ""); term != "" {
			terms = append(terms, term)
		}
	}
	return terms
}

// “未打标签”也只能检查可见标签，避免从结果数量推断共享邮件上的私人标签。
func messageLabelSearchFilter(access *mailboxReadAccess, name string, unlabeled bool) (string, []any, error) {
	filter, args := sharedLabelFilter(access, nil)
	if name != "" {
		filter += " AND LOWER(l.name)=LOWER(?)"
		args = append(args, strings.Join(strings.Fields(name), " "))
	}
	// 单邮箱的 label: 和 has:label 从 (label_id,message_id) 索引取候选集合，避免逐封查标签。
	// 跨邮箱聚合仍需按邮件所在邮箱匹配；无标签过滤也保留逐行短路。
	if !unlabeled && access != nil && access.Mailbox != nil && access.Mailbox.ID != "" {
		return `m.id IN (SELECT ml.message_id FROM mail_labels l JOIN message_labels ml ON ml.label_id=l.id
  WHERE l.mailbox_id=?` + filter + ")", append([]any{access.Mailbox.ID}, args...), nil
	}
	clause := `EXISTS (SELECT 1 FROM message_labels ml JOIN mail_labels l ON l.id=ml.label_id
 WHERE ml.message_id=m.id AND l.mailbox_id=m.mailbox_id` + filter + ")"
	if unlabeled {
		clause = "NOT " + clause
	}
	return clause, args, nil
}

func canSearchAttachmentMetadata(access *mailboxReadAccess) bool {
	return access == nil || access.Owner || access.AllowAttachments
}

// 使用 GLOB 保持 SQLite 部分索引与查询条件一致，不依赖连接的 LIKE 设置。
const sqliteInlineImageSQL = `lower(content_type) GLOB 'image/*' AND trim(coalesce(content_id,''))<>''`

// 只排除带 Content-ID 的图片。普通照片和带 Content-ID 的文档仍是文件，
// 混合邮件可同时命中两种条件，原 has:attachment 仍覆盖所有附件。
func attachmentPartFilter(value string) string {
	const inlineImage = `LOWER(COALESCE(sa.content_type,'')) LIKE 'image/%' AND TRIM(COALESCE(sa.content_id,''))<>''`
	switch strings.ToLower(value) {
	case "inline-image":
		return inlineImage
	case "file":
		return "NOT (" + inlineImage + ")"
	}
	return ""
}

// 附件只提供候选 ID。邮件可见性仍由外层查询决定，IN 也会合并同一封邮件的多个部件。
func (a *App) messageMIMEFilter(predicate string) string {
	if a.config().DBDriver == databaseDriverSQLite {
		return `m.rowid IN (SELECT am.rowid FROM attachments sa CROSS JOIN messages am ON am.id=sa.message_id
 WHERE lower(sa.content_type) GLOB 'message/*' AND ` + predicate + ")"
	}
	return "EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND " + predicate + ")"
}

func reportPartFilter(value string) string {
	// 报告按机器可读部件的 MIME 类型识别。没有可靠的扩展名，
	// 不能把同名的普通文本文件误判为回执或退信。
	const delivery = "LOWER(sa.content_type) IN ('message/delivery-status','message/global-delivery-status')"
	const disposition = "LOWER(sa.content_type) IN ('message/disposition-notification','message/global-disposition-notification')"
	const feedback = "LOWER(sa.content_type)='message/feedback-report'"
	switch strings.ToLower(value) {
	case "report":
		return "(" + delivery + " OR " + disposition + " OR " + feedback + ")"
	case "delivery-report":
		return delivery
	case "disposition-notification":
		return disposition
	case "feedback-report":
		return feedback
	}
	return ""
}

// 与 Maildir 解析器保留的日历、联系人和邮件部件对应。仅在类型缺失或
// 为通用二进制时回退到文件扩展名，避免将改名的 PDF 等误报为日历。
const specialAttachmentKindSQL = `CASE
 WHEN lower(content_type) IN ('text/calendar','application/ics','application/icalendar') THEN 'calendar'
 WHEN lower(content_type) IN ('text/vcard','text/x-vcard') THEN 'contact'
 WHEN lower(content_type) IN ('message/rfc822','message/global') THEN 'eml'
 WHEN lower(content_type) IN ('','application/octet-stream') THEN CASE
  WHEN lower(filename) LIKE '%.ics' THEN 'calendar'
  WHEN lower(filename) LIKE '%.vcf' THEN 'contact'
  WHEN lower(filename) LIKE '%.eml' THEN 'eml'
 END END`

func isSpecialAttachmentKind(value string) bool {
	switch strings.ToLower(value) {
	case "calendar", "contact", "eml":
		return true
	}
	return false
}

func (a *App) specialAttachmentFilter() string {
	// Use the same expression as the partial index. The outer message query
	// retains mailbox and share checks, and IN collapses duplicate parts.
	if a.config().DBDriver == databaseDriverSQLite {
		return `m.rowid IN (SELECT am.rowid FROM
 (SELECT message_id FROM attachments WHERE (` + specialAttachmentKindSQL + `)=?) sa
 CROSS JOIN messages am ON am.id=sa.message_id)`
	}
	return `EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND (` + specialAttachmentKindSQL + `)=?)`
}

// Relative searches share a UTC reference instant across the search box and
// structured fields. Months and years end on the last valid day when needed.
func messageAgeCutoff(now time.Time, value string) (time.Time, error) {
	invalid := errors.New("invalid message age (use a positive number followed by h, d, w, m or y)")
	if len(value) < 2 {
		return time.Time{}, invalid
	}
	amount, err := strconv.ParseUint(value[:len(value)-1], 10, 32)
	if err != nil || amount == 0 {
		return time.Time{}, invalid
	}
	now = now.UTC()
	n := int64(amount)
	unit := strings.ToLower(value[len(value)-1:])
	switch unit {
	case "y", "m":
		if unit == "y" {
			n *= 12
		}
		if n > int64((now.Year()-1)*12+int(now.Month())-1) {
			return time.Time{}, invalid
		}
		first := now.AddDate(0, -int(n), 1-now.Day())
		last := first.AddDate(0, 1, -1)
		return first.AddDate(0, 0, min(now.Day(), last.Day())-1), nil
	case "w":
		n *= 7 * 24
	case "d":
		n *= 24
	case "h":
	default:
		return time.Time{}, invalid
	}
	// Unix seconds avoid time.Duration overflow for large day/week counts.
	cutoff := time.Unix(now.Unix()-n*3600, int64(now.Nanosecond())).UTC()
	if cutoff.Year() < 1 {
		return time.Time{}, invalid
	}
	return cutoff, nil
}

// 保存的搜索每次执行时重新定位整个自然周期。与 on:today 一致按 UTC
// 日历计算，周一为一周的起点。先回到月初，避免 31 日减一个月时跨回当月。
func messageCalendarPeriod(now time.Time, value string) (time.Time, time.Time, error) {
	today := now.UTC().Truncate(24 * time.Hour)
	start := today
	years, months, days := 0, 0, 1
	period := strings.ToLower(value)
	switch period {
	case "today":
	case "yesterday":
		start = today.AddDate(0, 0, -1)
	case "this-week", "last-week":
		start = today.AddDate(0, 0, -(int(today.Weekday())+6)%7)
		days = 7
	case "this-month", "last-month":
		start = today.AddDate(0, 0, 1-today.Day())
		months, days = 1, 0
	case "this-year", "last-year":
		start = time.Date(today.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
		years, days = 1, 0
	default:
		layout := time.DateOnly
		switch len(value) {
		case len("2006"):
			layout, years, days = "2006", 1, 0
		case len("2006-01"):
			layout, months, days = "2006-01", 1, 0
		}
		var err error
		start, err = time.Parse(layout, value)
		if err != nil || start.Year() < 1 {
			return time.Time{}, time.Time{}, errors.New("invalid on date (use YYYY, YYYY-MM, YYYY-MM-DD, today, yesterday, this-week, last-week, this-month, last-month, this-year or last-year)")
		}
	}
	if strings.HasPrefix(period, "last-") {
		start = start.AddDate(-years, -months, -days)
	}
	return start, start.AddDate(years, months, days).Add(-time.Nanosecond), nil
}

func receivedSearchLocation(values url.Values) (*time.Location, error) {
	zones, ok := values["receivedTimeZone"]
	if !ok {
		return time.UTC, nil
	}
	if len(zones) != 1 || zones[0] == "" || zones[0] == "Local" || len(zones[0]) > 128 {
		return nil, errors.New("invalid receivedTimeZone")
	}
	loc, err := time.LoadLocation(zones[0])
	if err != nil {
		return nil, errors.New("invalid receivedTimeZone")
	}
	return loc, nil
}

// A local calendar boundary can fall beyond the four-digit UTC years
// representable by the sortable column.
func receivedCalendarBoundary(at time.Time) string {
	at = at.UTC()
	switch {
	case at.Year() < 0:
		return "0000-01-01T00:00:00.000000000Z"
	case at.Year() > 9999:
		return "9999-12-31T23:59:59.999999999Z"
	default:
		return at.Format(messageTimestampLayout)
	}
}

// 结构化参数与搜索框共用字段匹配规则。未知字段返回空条件，留给普通全文搜索。
func (a *App) replyToSearchPredicate(predicate string) string {
	if a.config().DBDriver == databaseDriverSQLite {
		// Match the partial index while keeping the original text comparison.
		return "(m.reply_to<>'' AND " + predicate + ")"
	}
	return predicate
}

// URL parameters and q operators share the same predicate and query plan.
func canonicalMessageSearchField(field string) string {
	field = strings.ToLower(field)
	switch field {
	case "infolder":
		return "in"
	case "attachmentlarger":
		return "attachment-larger"
	case "attachmentsmaller":
		return "attachment-smaller"
	case "newerthan":
		return "newer_than"
	case "olderthan":
		return "older_than"
	case "replyto":
		return "reply-to"
	case "fromaddress", "toaddress", "ccaddress", "bccaddress", "participantaddress":
		return strings.TrimSuffix(field, "address") + "-address"
	case "headertoaddress":
		return "header-to-address"
	case "fromdomain":
		return "from-domain"
	case "todomain":
		return "to-domain"
	case "participantdomain":
		return "participant-domain"
	case "headermessageid":
		return "message-id"
	default:
		return field
	}
}

// 仅匹配地址末尾的完整域名，不查显示名。*.example.test 只匹配其子域。
// validDomainName 排除用户提供的 LIKE 通配符，所有值仍作为参数绑定。
func (a *App) addressDomainPredicate(field, value string) (string, []any, error) {
	domain, subdomains := strings.CutPrefix(normalizeDomain(value), "*.")
	if !validDomainName(domain) {
		return "", nil, errors.New("invalid address domain")
	}
	pattern := "%_@" + domain
	if subdomains {
		pattern = "%_@_%." + domain
	}
	var clauses []string
	var args []any
	if field != "to-domain" {
		clauses = append(clauses, "LOWER(m.from_addr) LIKE ?")
		args = append(args, pattern)
	}
	if field != "from-domain" {
		decode := a.config().DBDriver == databaseDriverSQLite
		if !decode {
			// 地址以 JSON 字符串入库，匹配到右引号才是地址结尾。
			pattern += "\"%"
		}
		for _, column := range []string{"m.to_addrs", "m.cc_addrs", "m.bcc_addrs"} {
			clauses = append(clauses, recipientLike(column, decode))
			args = append(args, pattern)
		}
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args, nil
}

// 与模糊匹配共用收件人范围。to 指任一收件人，header-to 限定 To 头。
func messageRecipientColumns(field string) []string {
	switch field {
	case "header-to":
		return []string{"m.to_addrs"}
	case "cc":
		return []string{"m.cc_addrs"}
	case "bcc":
		return []string{"m.bcc_addrs"}
	}
	return []string{"m.to_addrs", "m.cc_addrs", "m.bcc_addrs"}
}

// 精确地址不查显示名，不改写本地部分，也不把 % 和 _ 当成通配符。
func (a *App) exactAddressPredicate(field, address string) (string, []any, error) {
	// Fold both operands in the database. SQLite LOWER only changes ASCII,
	// so lowercasing just the parameter in Go loses exact matches such as É.
	if !validRecipientAddress(strings.ToLower(address)) {
		return "", nil, errors.New("invalid email address")
	}
	var clauses []string
	var args []any
	if field == "from" || field == "participant" {
		const sender = "LOWER(m.from_addr)=LOWER(?)"
		if field == "from" {
			return sender, []any{address}, nil
		}
		clauses = append(clauses, sender)
		args = append(args, address)
	}
	sqlite := a.config().DBDriver == databaseDriverSQLite
	for _, col := range messageRecipientColumns(field) {
		present := col + " NOT IN ('[]','null') AND "
		if sqlite {
			clauses = append(clauses, present+decodedRecipientExists(col, "LOWER(addr.value)=LOWER(?)"))
			args = append(args, address)
		} else {
			// 地址以 JSON 字符串存储，两端引号限定整个地址。
			clauses = append(clauses, present+"POSITION(LOWER(?) IN LOWER("+col+"))>0")
			args = append(args, jsonEncode(address))
		}
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args, nil
}

func (a *App) messageFieldPredicate(field, value string, access *mailboxReadAccess, now time.Time, loc *time.Location) (string, []any, error) {
	switch field {
	case "in":
		// 在已有的可见范围内按目录名精确匹配。单邮箱可一次查出目录 ID，
		// 聚合视图和批量已读则按邮件所属邮箱核对，不创建目录。
		name := strings.Join(strings.Fields(value), " ")
		if access != nil && access.Mailbox != nil && access.Mailbox.ID != "" {
			return "m.folder_id IN (SELECT id FROM folders WHERE mailbox_id=? AND lower(name)=lower(?))", []any{access.Mailbox.ID, name}, nil
		}
		return "EXISTS (SELECT 1 FROM folders sf WHERE sf.id=m.folder_id AND sf.mailbox_id=m.mailbox_id AND lower(sf.name)=lower(?))", []any{name}, nil
	case "label":
		return messageLabelSearchFilter(access, value, false)
	case "attachment-larger", "attachment-smaller":
		// 每个条件匹配至少一个附件，按解码后的原始字节比较，不累计正文或其他附件。
		size, ok := parseRuleSizeValue(value)
		if !ok {
			return "", nil, errors.New("invalid attachment size (use bytes, KB, MB or GB)")
		}
		if !canSearchAttachmentMetadata(access) {
			return "0", nil, nil
		}
		op := "<"
		if field == "attachment-larger" {
			op = ">"
		}
		return "EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND sa.size_bytes" + op + "?)", []any{size}, nil
	case "larger", "smaller":
		// 与邮箱配额和列表的 sizeBytes 一致，按正文及附件的存储字节数比较。
		// 沿用邮件规则的整数单位和溢出检查，两个边界都不含等号。
		size, ok := parseRuleSizeValue(value)
		if !ok {
			return "", nil, fmt.Errorf("invalid %s size (use bytes, KB, MB or GB)", field)
		}
		if field == "larger" {
			return "m.size_bytes>?", []any{size}, nil
		}
		return "m.size_bytes<?", []any{size}, nil
	case "newer_than", "older_than":
		cutoff, err := messageAgeCutoff(now, value)
		if err != nil {
			return "", nil, err
		}
		if field == "newer_than" {
			return "m.received_at>=?", []any{messageTimestamp(cutoff)}, nil
		}
		return "m.received_at<?", []any{messageTimestamp(cutoff)}, nil
	case "on":
		// Resolve both local midnights separately to account for DST and
		// skipped dates while keeping an index range on received_at.
		year, month, day := now.In(loc).Date()
		date := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
		start, end, err := messageCalendarPeriod(date, value)
		if err != nil {
			return "", nil, err
		}
		start = snoozeDayStart(start, loc)
		end = snoozeDayStart(end.Add(time.Nanosecond), loc).Add(-time.Nanosecond)
		if end.Before(start) || start.Year() > 9999 || end.Year() < 0 {
			return "1=0", nil, nil
		}
		return "m.received_at BETWEEN ? AND ?", []any{receivedCalendarBoundary(start), receivedCalendarBoundary(end)}, nil
	case "after", "before":
		layout := time.DateOnly
		if mailTimestampPattern.MatchString(value) {
			layout = time.RFC3339Nano
		}
		at, err := time.Parse(layout, value)
		if err != nil || (layout == time.RFC3339Nano && (at.UTC().Year() < 1 || !mailTimeInRange(at))) {
			return "", nil, fmt.Errorf("invalid %s date or timestamp", field)
		}
		if layout == time.DateOnly {
			at = snoozeDayStart(at, loc)
		}
		boundary := receivedCalendarBoundary(at)
		if field == "after" {
			return "m.received_at>=?", []any{boundary}, nil
		}
		return "m.received_at<?", []any{boundary}, nil
	case "is":
		switch strings.ToLower(value) {
		case "read":
			return "m.is_read=1", nil, nil
		case "unread":
			return "m.is_read=0", nil, nil
		case "starred":
			return "m.is_starred=1", nil, nil
		case "unstarred":
			return "m.is_starred=0", nil, nil
		case "unlabeled":
			return messageLabelSearchFilter(access, "", true)
		}
	case "has":
		switch strings.ToLower(value) {
		case "to":
			return a.hasRecipient("m.to_addrs"), nil, nil
		case "cc":
			return a.hasRecipient("m.cc_addrs"), nil, nil
		case "bcc":
			return a.hasRecipient("m.bcc_addrs"), nil, nil
		}
		if strings.EqualFold(value, "reply-to") {
			return a.replyToSearchPredicate("TRIM(COALESCE(m.reply_to,''))<>''"), nil, nil
		}
		if strings.EqualFold(value, "label") {
			return messageLabelSearchFilter(access, "", false)
		}
		if strings.EqualFold(value, "attachment") {
			return "m.has_attachments=1", nil, nil
		}
		if part := reportPartFilter(value); part != "" {
			if !canSearchAttachmentMetadata(access) {
				return "0", nil, nil
			}
			return a.messageMIMEFilter(part), nil, nil
		}
		if part := attachmentPartFilter(value); part != "" {
			if !canSearchAttachmentMetadata(access) {
				return "0", nil, nil
			}
			if strings.EqualFold(value, "inline-image") && a.config().DBDriver == databaseDriverSQLite {
				return `m.rowid IN (SELECT am.rowid FROM
 (SELECT message_id FROM attachments WHERE ` + sqliteInlineImageSQL + `) sa
 CROSS JOIN messages am ON am.id=sa.message_id)`, nil, nil
			}
			return "EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND " + part + ")", nil, nil
		}
		if isSpecialAttachmentKind(value) {
			if !canSearchAttachmentMetadata(access) {
				return "0", nil, nil
			}
			return a.specialAttachmentFilter(), []any{strings.ToLower(value)}, nil
		}
	case "spf", "dkim", "dmarc":
		// 仅筛选入库时记录的认证结果。正文和原始头中的文字不参与匹配。
		status := normalizeAuthStatus(value)
		if status == "unknown" && !strings.EqualFold(value, "unknown") {
			return "", nil, fmt.Errorf("invalid %s result", field)
		}
		return "COALESCE(NULLIF(LOWER(m.auth_" + field + "),''),'unknown')=?", []any{status}, nil
	case "reply-to":
		// Reply-To 是独立保存的原始头，可包含多个地址。不要回退到 From 或正文。
		return a.replyToSearchPredicate(`LOWER(COALESCE(m.reply_to,'')) LIKE LOWER(?) ESCAPE '\'`), []any{"%" + escapeLike(value) + "%"}, nil
	case "from-address", "to-address", "header-to-address", "cc-address", "bcc-address", "participant-address":
		return a.exactAddressPredicate(strings.TrimSuffix(field, "-address"), value)
	case "from-domain", "to-domain", "participant-domain":
		return a.addressDomainPredicate(field, value)
	case "from", "to", "header-to", "cc", "bcc", "participant":
		// participant 合并两个方向。发件人是普通文本，收件人列要另做 JSON 转义。
		var clauses []string
		var args []any
		if field == "from" || field == "participant" {
			const sender = `(LOWER(m.from_addr) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.from_name) LIKE LOWER(?) ESCAPE '\')`
			like := "%" + escapeLike(value) + "%"
			args = append(args, like, like)
			if field == "from" {
				return sender, args, nil
			}
			clauses = append(clauses, sender)
		}
		// 三列都是 JSON 地址列表。按入库时的转义匹配 a&b 等地址，排除空列表和 nil 切片。
		columns := messageRecipientColumns(field)
		like, decode, err := a.recipientLikePattern(value)
		if err != nil {
			return "", nil, err
		}
		for _, column := range columns {
			clauses = append(clauses, recipientLike(column, decode))
			args = append(args, like)
		}
		return "(" + strings.Join(clauses, " OR ") + ")", args, nil
	case "body":
		// 仅查入库纯文本，不包含 HTML 标记、附件名或摘要。结构化参数里的
		// 双引号是字面量，不能交给会移除引号的全文短语构造器。
		if a.messageSearchFTS && utf8.RuneCountInString(value) >= 3 && !strings.Contains(value, "\"") {
			return `m.rowid IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?)`, []any{messageFTSPhrase(value, "body_text")}, nil
		}
		return `LOWER(m.body_text) LIKE LOWER(?) ESCAPE '\'`, []any{"%" + escapeLike(value) + "%"}, nil
	case "message-id":
		// Match an original Message-ID header, using the same expression as
		// the existing thread reference index. The caller still scopes visibility.
		id := normalizeMessageID(value)
		if id == "" {
			return "", nil, fmt.Errorf("invalid Message-ID")
		}
		// 先用表达式索引定位，再排除 trim 会误收的残缺和多重尖括号。
		return "m.message_id<>'' AND lower(trim(m.message_id,'<>'))=lower(?) AND lower(m.message_id) IN (lower(?),lower(?))", []any{id, id, "<" + id + ">"}, nil
	case "subject":
		return `LOWER(m.subject) LIKE LOWER(?) ESCAPE '\'`, []any{"%" + escapeLike(value) + "%"}, nil
	case "mime":
		// 附件入库时已去掉参数。只接受完整类型或整类通配符（如 image/*），
		// 不能把参数、半个子类型或文件扩展名当成 MIME 类型。
		mediaType, _, err := mime.ParseMediaType(value)
		major, subtype, ok := strings.Cut(mediaType, "/")
		if err != nil || !ok || strings.Contains(value, ";") || strings.Contains(major, "*") || (subtype != "*" && strings.Contains(subtype, "*")) {
			return "", nil, errors.New("invalid attachment MIME type (use type/subtype or type/*)")
		}
		if !canSearchAttachmentMetadata(access) {
			return "0", nil, nil
		}
		if major == "message" {
			if subtype == "*" {
				return a.messageMIMEFilter("LOWER(sa.content_type) LIKE 'message/%'"), nil, nil
			}
			return a.messageMIMEFilter("LOWER(sa.content_type)=?"), []any{mediaType}, nil
		}
		if subtype == "*" {
			return `EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND LOWER(sa.content_type) LIKE ? ESCAPE '\')`, []any{escapeLike(major) + "/%"}, nil
		}
		return `EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND LOWER(sa.content_type)=?)`, []any{mediaType}, nil
	case "attachment", "filename", "filetype":
		pattern := "%" + escapeLike(value) + "%"
		if field == "filetype" {
			// Only match a complete suffix. A compound extension such as tar.gz
			// is valid, and report.pdf.bak must not match filetype:pdf.
			ext := strings.TrimPrefix(value, ".")
			if len(ext) >= maxAttachmentFilenameBytes {
				return "", nil, errors.New("file extension is too long")
			}
			for part := range strings.SplitSeq(ext, ".") {
				if part == "" || strings.ContainsFunc(part, func(r rune) bool {
					return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_+-", r)
				}) {
					return "", nil, errors.New("invalid file extension")
				}
			}
			pattern = "%." + escapeLike(ext)
		}
		if !canSearchAttachmentMetadata(access) {
			return "0", nil, nil
		}
		return `EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND LOWER(sa.filename) LIKE LOWER(?) ESCAPE '\')`, []any{pattern}, nil
	}
	return "", nil, nil
}

// 仅使用服务端固定列名，所有搜索词都作为参数绑定。
func (a *App) messageSearchLike(term string, searchAttachments bool) (string, []any, error) {
	addressLike, decode, err := a.recipientLikePattern(term)
	if err != nil {
		return "", nil, err
	}
	like := "%" + escapeLike(term) + "%"
	var clauses []string
	var args []any
	for _, column := range strings.Fields(webmailSearchColumns) {
		clause := `LOWER(m.` + column + `) LIKE LOWER(?) ESCAPE '\'`
		switch column {
		case "to_addrs", "cc_addrs", "bcc_addrs":
			clause = recipientLike("m."+column, decode)
			args = append(args, addressLike)
		default:
			args = append(args, like)
		}
		clauses = append(clauses, clause)
	}
	if searchAttachments {
		clauses = append(clauses, `EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND LOWER(sa.filename) LIKE LOWER(?) ESCAPE '\')`)
		args = append(args, like)
	}
	return " AND (" + strings.Join(clauses, " OR ") + ")", args, nil
}

// Search predicates that scan bodies or attachment names are expensive
// to evaluate twice for a page and its total. Cheap structured filters can
// instead let each query choose its own index and let the page stop at LIMIT.
func shouldReuseSearchMatches(field, value string, access *mailboxReadAccess) bool {
	switch field {
	case "body", "to-domain", "participant-domain", "to-address", "header-to-address", "cc-address", "bcc-address", "participant-address":
		return true
	case "has":
		return (isSpecialAttachmentKind(value) || reportPartFilter(value) != "" || attachmentPartFilter(value) != "") && canSearchAttachmentMetadata(access)
	case "attachment", "filename", "filetype", "mime", "attachment-larger", "attachment-smaller":
		return canSearchAttachmentMetadata(access)
	default:
		return false
	}
}

const maxWebmailSearchTerms = 64

// 未识别的前缀、空值、无效日期或大小仍按普通文本搜索。只对有效字段应用排除。
func (a *App) webmailFieldToken(token string, access *mailboxReadAccess, now time.Time, loc *time.Location) (string, []any, bool, error) {
	raw, exclude := strings.CutPrefix(token, "-")
	field, raw, ok := strings.Cut(raw, ":")
	if !ok {
		return "", nil, false, nil
	}
	value := strings.TrimSpace(strings.ReplaceAll(raw, `"`, ""))
	if value == "" {
		return "", nil, false, nil
	}
	field = canonicalMessageSearchField(field)
	clause, args, err := a.messageFieldPredicate(field, value, access, now, loc)
	if errors.Is(err, errSearchPatternTooLong) {
		return "", nil, false, err
	}
	if err != nil || clause == "" {
		return "", nil, false, nil
	}
	if exclude {
		clause = "NOT (" + clause + ")"
	}
	return clause, args, shouldReuseSearchMatches(field, value, access), nil
}

type webmailFieldGroup struct {
	clause   string
	args     []any
	reuse    bool
	terms    int
	consumed int
}

// {from:alice cc:bob} 命中任一条件，-{...} 排除整组。仅识别至少两个
// 有效字段组成的非嵌套分组，其他输入继续按原来的逐词规则处理。
func (a *App) webmailAlternatives(tokens []string, access *mailboxReadAccess, now time.Time, loc *time.Location) (webmailFieldGroup, error) {
	first, exclude := strings.CutPrefix(tokens[0], "-")
	first, ok := strings.CutPrefix(first, "{")
	if !ok {
		return webmailFieldGroup{}, nil
	}
	var group webmailFieldGroup
	var clauses []string
	for i, raw := range tokens {
		if i == 0 {
			raw = first
		}
		raw, last := strings.CutSuffix(raw, "}")
		if strings.ContainsAny(raw, "{}") || strings.Count(raw, `"`)%2 != 0 {
			break
		}
		if raw != "" {
			clause, args, reuse, err := a.webmailFieldToken(raw, access, now, loc)
			if err != nil || clause == "" {
				return webmailFieldGroup{}, err
			}
			clauses = append(clauses, "("+clause+")")
			group.args = append(group.args, args...)
			group.reuse = group.reuse || reuse
			if len(clauses) > maxWebmailSearchTerms {
				return webmailFieldGroup{}, fmt.Errorf("too many search terms (maximum %d)", maxWebmailSearchTerms)
			}
		}
		if last {
			if len(clauses) < 2 {
				break
			}
			group.clause = "(" + strings.Join(clauses, " OR ") + ")"
			if exclude {
				group.clause = "NOT " + group.clause
			}
			group.terms = len(clauses)
			group.consumed = i + 1
			return group, nil
		}
	}
	return webmailFieldGroup{}, nil
}

func (a *App) webmailSearchFilter(q string, access *mailboxReadAccess, now time.Time) (string, []any, bool, error) {
	return a.webmailSearchFilterInLocation(q, access, now, time.UTC)
}

// 每个词都要命中，但可以分布在不同字段和可见附件名中。短词不能交给 trigram，
// 也不能因其它词走了全文索引就忽略它。引号短语在两条路径中都按一个词处理。
func (a *App) webmailSearchFilterInLocation(q string, access *mailboxReadAccess, now time.Time, loc *time.Location) (string, []any, bool, error) {
	searchAttachments := canSearchAttachmentMetadata(access)
	var where strings.Builder
	var likeTerms, ftsPhrases []string
	var args []any
	reuseMatches := false
	seen := map[string]bool{}
	terms := 0
	tokens := slices.Collect(messageSearchTokens(q))
	for len(tokens) > 0 {
		group, err := a.webmailAlternatives(tokens, access, now, loc)
		if err != nil {
			return "", nil, false, err
		}
		token := tokens[0]
		if group.consumed > 0 {
			token = strings.Join(tokens[:group.consumed], " ")
			tokens = tokens[group.consumed:]
		} else {
			tokens = tokens[1:]
		}
		term := strings.TrimSpace(strings.ReplaceAll(token, `"`, ""))
		if term == "" || seen[token] {
			continue
		}
		seen[token] = true
		// 分组中的每个分支同样消耗 SQL 表达式和参数预算。
		terms += max(1, group.terms)
		if terms > maxWebmailSearchTerms {
			return "", nil, false, fmt.Errorf("too many search terms (maximum %d)", maxWebmailSearchTerms)
		}
		if group.consumed == 0 {
			group.clause, group.args, group.reuse, err = a.webmailFieldToken(token, access, now, loc)
			if err != nil {
				return "", nil, false, err
			}
		}
		if group.clause != "" {
			reuseMatches = reuseMatches || group.reuse
			where.WriteString(" AND " + group.clause)
			args = append(args, group.args...)
			continue
		}
		// FTS 也索引了空地址列表的 JSON null。其子串需逐列排除空列表。
		if !a.messageSearchFTS || utf8.RuneCountInString(term) < 3 || (len(term) <= 4 && strings.Contains("null", strings.ToLower(term))) {
			likeTerms = append(likeTerms, term)
			continue
		}
		// 启动时已核对 FTS 全部列均为 Webmail 搜索列，省去逐条匹配的列过滤。
		reuseMatches = true
		phrase := includeFTSRecipientLiteral(messageFTSQuotedLiteral(term), term)
		decode := recipientJSONMayMatch(term)
		if !searchAttachments && !decode {
			ftsPhrases = append(ftsPhrases, phrase)
			continue
		}
		// FTS 先取候选行。只有可能误中 JSON 语法的词才单独复核地址列，
		// 主题、正文和附件名中的同一字面量始终有效。
		like := "%" + escapeLike(term) + "%"
		where.WriteString(` AND m.rowid IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?`)
		if decode {
			const recipients = "to_addrs cc_addrs bcc_addrs"
			args = append(args, "- {"+recipients+"} : "+messageFTSQuotedLiteral(term), messageFTSPhrase(recipientSearchLiteral(term), recipients))
			where.WriteString(` UNION ALL SELECT addresses.rowid FROM messages_fts CROSS JOIN messages addresses ON addresses.rowid=messages_fts.rowid
 WHERE messages_fts MATCH ? AND (`)
			for i, col := range strings.Fields(recipients) {
				if i != 0 {
					where.WriteString(" OR ")
				}
				where.WriteString(decodedRecipientLike("addresses." + col))
				args = append(args, like)
			}
			where.WriteString(")")
		} else {
			args = append(args, phrase)
		}
		if searchAttachments {
			// CROSS JOIN 固定从附件出发，避免逐封邮件探测附件。IN 自带去重语义。
			where.WriteString(` UNION ALL SELECT am.rowid FROM attachments sa CROSS JOIN messages am ON am.id=sa.message_id
 WHERE LOWER(sa.filename) LIKE LOWER(?) ESCAPE '\'`)
			args = append(args, like)
		}
		where.WriteString(")")
	}
	if len(seen) == 0 {
		return "", nil, false, fmt.Errorf("search query is empty")
	}
	// 不可搜索附件时，把所有长词交给同一次 MATCH 求交集。
	if len(ftsPhrases) > 0 {
		where.WriteString(` AND m.rowid IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?)`)
		args = append(args, strings.Join(ftsPhrases, " AND "))
	}
	for _, term := range likeTerms {
		clause, values, err := a.messageSearchLike(term, searchAttachments)
		if err != nil {
			return "", nil, false, err
		}
		where.WriteString(clause)
		args = append(args, values...)
	}
	return where.String(), args, reuseMatches, nil
}
