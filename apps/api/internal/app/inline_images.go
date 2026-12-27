package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"html"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// inlineImageMigrationMarker 记录内嵌图修复是否已经跑过。历史邮件需要重读
// 原始 MIME 才能把丢掉的 cid: 引用补回来，这个动作只做一次。
const inlineImageMigrationMarker = "inlineImageCIDs"

type legacyInlineImageRow struct {
	id        string
	rawPath   string
	updatedAt string
}

var contentIDHeaderName = []byte("content-id:")

func foldASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		b += 'a' - 'A'
	}
	return b
}

// indexFoldBytes 只做 ASCII 大小写不敏感查找，避免为找头部名把整封
// 原始 MIME（含全部 base64 附件）复制成一份小写副本。needle 本身的大小写
// 也参与折叠，调用方不必保证传入小写常量。
func indexFoldBytes(data, needle []byte) int {
	if len(needle) == 0 {
		return 0
	}
	for i := 0; i+len(needle) <= len(data); i++ {
		if foldASCII(data[i]) != foldASCII(needle[0]) {
			continue
		}
		matched := true
		for j := 1; j < len(needle); j++ {
			if foldASCII(data[i+j]) != foldASCII(needle[j]) {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func containsFoldBytes(data, needle []byte) bool {
	return indexFoldBytes(data, needle) >= 0
}

type legacyAttachmentRow struct {
	id          string
	filename    string
	size        int64
	storagePath string
	used        bool
}

// cidReferencesInHTML 提取正文里的 cid: 目标。正文已经过 HTML 消毒，这里只做
// 保守的 URL 片段扫描：协议大小写不敏感，目标在空白、引号、括号或分隔符处结束。
func cidReferencesInHTML(bodyHTML string) []string {
	body := []byte(bodyHTML)
	scheme := []byte("cid:")
	var refs []string
	for offset := 0; offset+len(scheme) <= len(body); {
		rel := indexFoldBytes(body[offset:], scheme)
		if rel < 0 {
			break
		}
		start := offset + rel
		offset = start + len(scheme)
		if start > 0 && isCIDTokenByte(body[start-1]) {
			continue
		}
		end := offset
		for end < len(body) && !isCIDTerminator(body[end]) {
			end++
		}
		if ref := strings.TrimSpace(string(body[offset:end])); ref != "" {
			refs = append(refs, ref)
		}
	}
	return refs
}

func isCIDTokenByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '.' || b == '+' || b == '-' || b == '_'
}

func isCIDTerminator(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', '<', '>', '(', ')', ',', ';':
		return true
	}
	return false
}

func addContentID(contentIDs map[string]struct{}, contentID string) {
	contentID = strings.TrimSpace(contentID)
	if contentID == "" {
		return
	}
	contentIDs[contentID] = struct{}{}
	contentIDs[strings.ToLower(contentID)] = struct{}{}
}

// cidReferenceResolved 按阅读器的查找顺序匹配 Content-ID：原值、HTML 实体
// 解码后的值，以及百分号解码后的值，并额外接受不区分大小写的别名。
func cidReferenceResolved(ref string, contentIDs map[string]struct{}) bool {
	ref = strings.TrimSpace(ref)
	unescaped := html.UnescapeString(ref)
	candidates := []string{ref, unescaped}
	if decoded, err := url.PathUnescape(unescaped); err == nil && decoded != unescaped {
		candidates = append(candidates, decoded)
	}
	for _, candidate := range candidates {
		if _, ok := contentIDs[candidate]; ok {
			return true
		}
		if _, ok := contentIDs[strings.ToLower(candidate)]; ok {
			return true
		}
	}
	return false
}

func unresolvedCIDReferences(bodyHTML string, contentIDs map[string]struct{}) bool {
	for _, ref := range cidReferencesInHTML(bodyHTML) {
		if !cidReferenceResolved(ref, contentIDs) {
			return true
		}
	}
	return false
}

// attachmentFileMatchesBytes 比对磁盘上的附件与刚从原文解出的字节。
// 迁移的候选只能按 filename+size 缩小范围（旧库没有 content_id），
// 同名同大小的两张内嵌图必须再比内容才不会张冠李戴。
// 路径先过附件根目录校验：数据库里的路径写脏时不能拿来做任意文件读取。
func (a *App) attachmentFileMatchesBytes(storagePath string, want []byte) (bool, error) {
	root := filepath.Join(a.config().DataDir, "attachments")
	rel, ok, err := pathRelUnderRoot(root, storagePath)
	if err != nil || !ok {
		return false, errors.New("attachment path outside attachments root")
	}
	// Enforce containment again during open, since a symlink can change after
	// the initial path check.
	f, err := os.OpenInRoot(root, rel)
	if err != nil {
		return false, err
	}
	defer f.Close()
	// 数据库中的大小可能过期。分块比对，最多读到预期长度后一字节，
	// 同名图片内容不同时可以提前结束，也无需再分配一整份附件。
	buf := make([]byte, min(len(want)+1, 32<<10))
	for {
		n, err := f.Read(buf[:min(len(buf), len(want)+1)])
		if err != nil && err != io.EOF {
			return false, err
		}
		if n > len(want) || !bytes.Equal(buf[:n], want[:n]) {
			return false, nil
		}
		want = want[n:]
		if err == io.EOF {
			return len(want) == 0, nil
		}
	}
}

// migrateInlineImageContentIDs 修复旧版本留下的两类内嵌图数据：
//
//  1. 旧的 HTML 消毒器把 <img src="cid:…"> 的 src 整条删掉，正文里的内嵌图
//     引用在入库时就已经丢失；
//  2. attachments 表没有 content_id，阅读器无法把 cid 映射到具体附件。
//
// 只处理 raw_path 非空且有附件的邮件：重新解析原始 MIME，把 body_html 换回
// 保留 cid 的版本，并按 filename+size 给缺失 content_id 的附件行补值。
// marker 写入后不再执行；单封坏信只跳过该封，不阻塞启动。
func (a *App) migrateInlineImageContentIDs(ctx context.Context) error {
	var marker string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, inlineImageMigrationMarker).Scan(&marker)
	if err == nil && marker == "v1" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	rows, err := a.db.QueryContext(ctx, `SELECT id,raw_path,updated_at FROM messages
		WHERE COALESCE(raw_path,'')<>'' AND has_attachments=1`)
	if err != nil {
		return err
	}
	var candidates []legacyInlineImageRow
	for rows.Next() {
		var item legacyInlineImageRow
		if err := rows.Scan(&item.id, &item.rawPath, &item.updatedAt); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	updatedMessages, updatedAttachments := 0, 0
	deferred, skipped := 0, 0
	now := a.now().UTC().Format(time.RFC3339Nano)
	for _, item := range candidates {
		if ok, err := a.pathIsUnderMaildirRoot(item.rawPath); err != nil || !ok {
			// 这里只做字符串判断，不访问磁盘：判不进去说明 raw_path 已经永久
			// 落在当前 MaildirRoot 之外（管理员改过根目录、邮件由别的根导入或
			// 脏行），重试不会变好。和 raw 文件永久缺失一样按单封跳过，不能因此
			// 永远不写 marker；真正的挂载未就绪由下面的 os.Stat(MaildirRoot) 处理。
			skipped++
			if a.log != nil {
				if err != nil {
					a.log.Warn("inline image migration skipped message outside maildir root", "message", item.id, "path", item.rawPath, "error", err)
				} else {
					a.log.Warn("inline image migration skipped message outside maildir root", "message", item.id, "path", item.rawPath)
				}
			}
			continue
		}
		// Re-open relative to the configured root so a symlink swapped in after
		// pathIsUnderMaildirRoot cannot redirect this migration outside Maildir.
		raw, err := a.readDataURIMigrationRaw(item.rawPath)
		if err != nil {
			// 只有 Maildir 根目录本身不可用才可能是挂载还没就绪；根目录在、
			// 单个 raw 文件不见了属于永久缺失（清理、部分恢复），重试也不会
			// 变好，不能因此让这次一次性迁移永远不写 marker。
			if _, rootErr := os.Stat(a.config().MaildirRoot); rootErr != nil {
				deferred++
			} else {
				skipped++
				if a.log != nil {
					a.log.Warn("inline image migration skipped unreadable message", "message", item.id, "path", item.rawPath, "error", err)
				}
			}
			continue
		}
		// Content-ID 头大小写由发件端决定，查找时不区分大小写。
		if !containsFoldBytes(raw, contentIDHeaderName) {
			continue
		}
		parsed, attachments, err := a.parseMaildirMessage(raw, "")
		if err != nil {
			// 文件读得到、但 MIME 解析不了：重试也不会变好，因此不拦 marker，
			// 但必须留痕——以前这里静默 continue，那封信的内嵌图修不回来也
			// 查不出原因。
			skipped++
			if a.log != nil {
				a.log.Warn("inline image migration skipped unparsable message", "message", item.id, "path", item.rawPath, "error", err)
			}
			continue
		}
		attRows, err := a.db.QueryContext(ctx, `SELECT id,filename,size_bytes,storage_path,COALESCE(content_id,'') FROM attachments WHERE message_id=?`, item.id)
		if err != nil {
			return err
		}
		var existing []legacyAttachmentRow
		contentIDs := make(map[string]struct{})
		for attRows.Next() {
			var row legacyAttachmentRow
			var contentID string
			if err := attRows.Scan(&row.id, &row.filename, &row.size, &row.storagePath, &contentID); err != nil {
				attRows.Close()
				return err
			}
			addContentID(contentIDs, contentID)
			if contentID == "" {
				existing = append(existing, row)
			}
		}
		if err := attRows.Err(); err != nil {
			attRows.Close()
			return err
		}
		attRows.Close()
		matched := 0
		for _, attachment := range attachments {
			contentID := strings.TrimSpace(attachment.ContentID)
			if contentID == "" {
				continue
			}
			decoded, err := attachment.contentBytes()
			if err != nil {
				skipped++
				if a.log != nil {
					a.log.Warn("inline image migration skipped undecodable attachment", "message", item.id, "attachment", attachment.Filename, "error", err)
				}
				continue
			}
			name := sanitizeAttachmentFilename(attachment.Filename)
			for i := range existing {
				if existing[i].used || existing[i].filename != name || existing[i].size != int64(len(decoded)) {
					continue
				}
				// 同名同大小的两张内嵌图（两个 logo.png、表格 spacer）只有
				// 比对字节才能分清；按顺序分配会把 Content-ID 张冠李戴，
				// 正文里的图串位。
				same, err := a.attachmentFileMatchesBytes(existing[i].storagePath, decoded)
				if err != nil {
					if a.log != nil {
						a.log.Warn("inline image migration could not compare attachment bytes", "message", item.id, "attachment", existing[i].id, "error", err)
					}
					continue
				}
				if !same {
					continue
				}
				result, err := a.db.ExecContext(ctx, `UPDATE attachments SET content_id=?
					WHERE id=? AND message_id=? AND storage_path=? AND COALESCE(content_id,'')=''
					AND EXISTS (SELECT 1 FROM messages WHERE id=? AND raw_path=? AND updated_at=?)`,
					contentID, existing[i].id, item.id, existing[i].storagePath, item.id, item.rawPath, item.updatedAt)
				if err != nil {
					return err
				}
				n, err := result.RowsAffected()
				if err != nil {
					return err
				}
				existing[i].used = true
				if n == 0 {
					continue
				}
				addContentID(contentIDs, contentID)
				updatedAttachments++
				matched++
				break
			}
		}
		if unresolvedCIDReferences(parsed.BodyHTML, contentIDs) {
			// 只要正文里还有一个 cid: 找不到附件行，就不能改写 body_html：
			// 新正文会留下永久悬空的引用，而且 marker 写入后不会再重试。
			skipped++
			if a.log != nil {
				a.log.Warn("inline image migration skipped unmatched message", "message", item.id)
			}
			continue
		}
		if matched == 0 && len(contentIDs) == 0 {
			// 正文没有 cid: 引用，也没有任何附件行可映射：保持旧正文。
			continue
		}
		if parsed.BodyHTML == "" {
			continue
		}
		// Restore only the version that supplied the MIME and keep its stored
		// size in sync with the change in UTF-8 body bytes.
		result, err := a.db.ExecContext(ctx, `UPDATE messages SET body_html=?,updated_at=?,
			size_bytes=MAX(0,size_bytes-length(CAST(COALESCE(body_html,'') AS BLOB)))+?
			WHERE id=? AND raw_path=? AND updated_at=? AND COALESCE(body_html,'')<>?`,
			parsed.BodyHTML, now, len(parsed.BodyHTML), item.id, item.rawPath, item.updatedAt, parsed.BodyHTML)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		updatedMessages += int(n)
	}

	if deferred > 0 {
		if a.log != nil {
			a.log.Warn("inline image migration deferred", "messages", deferred)
		}
		return nil
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, inlineImageMigrationMarker, "v1", now); err != nil {
		return err
	}
	if a.log != nil && (updatedMessages+updatedAttachments > 0 || skipped > 0) {
		a.log.Info("inline image content ids migrated", "messages", updatedMessages, "attachments", updatedAttachments, "skipped", skipped)
	}
	return nil
}
