package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/net/html"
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
	contentType string
	size        int64
	storagePath string
	used        bool
}

// Match the reader's image attributes. Visible text, alt text and links can
// mention cid: without referring to an image. Tokenization decodes entities
// once and preserves punctuation inside a Content-ID.
func cidReferencesInHTML(bodyHTML string) []string {
	z := html.NewTokenizer(strings.NewReader(bodyHTML))
	var refs []string
	add := func(src string) {
		src = strings.TrimSpace(src)
		if len(src) > 4 && strings.EqualFold(src[:4], "cid:") {
			refs = append(refs, strings.TrimSpace(src[4:]))
		}
	}
	for {
		switch z.Next() {
		case html.ErrorToken:
			return refs
		case html.StartTagToken, html.SelfClosingTagToken:
			tag, more := z.TagName()
			img := string(tag) == "img"
			if !img && string(tag) != "source" {
				continue
			}
			for more {
				key, value, next := z.TagAttr()
				more = next
				switch string(key) {
				case "src":
					if img {
						add(string(value))
					}
				case "srcset":
					for candidate := range strings.SplitSeq(string(value), ",") {
						if fields := strings.Fields(candidate); len(fields) > 0 {
							add(fields[0])
						}
					}
				}
			}
		}
	}
}

func addContentID(contentIDs map[string]struct{}, contentID string) {
	contentID = strings.TrimSpace(contentID)
	if contentID == "" {
		return
	}
	contentIDs[contentID] = struct{}{}
	contentIDs[strings.ToLower(contentID)] = struct{}{}
}

func unresolvedCIDReferences(refs []string, contentIDs map[string]struct{}) bool {
	for _, ref := range refs {
		if _, ok := contentIDs[strings.ToLower(ref)]; ok {
			continue
		}
		if decoded, err := url.PathUnescape(ref); err == nil {
			if _, ok := contentIDs[strings.ToLower(decoded)]; ok {
				continue
			}
		}
		return true
	}
	return false
}

// Both migrations restore the whole sanitized HTML. Verify its CID targets
// in the same transaction as the version check and the size adjustment.
func (a *App) restoreImageBody(ctx context.Context, item legacyInlineImageRow, body, now string, refs []string) (int, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if len(refs) > 0 {
		rows, err := tx.QueryContext(ctx, `SELECT content_id,content_type FROM attachments WHERE message_id=? AND content_id<>''`, item.id)
		if err != nil {
			return 0, err
		}
		ids := make(map[string]struct{})
		for rows.Next() {
			var cid, kind string
			if err := rows.Scan(&cid, &kind); err != nil {
				rows.Close()
				return 0, err
			}
			if _, ok := inlineImageContentType(kind); ok {
				addContentID(ids, cid)
			}
		}
		if err := rows.Close(); err != nil {
			return 0, err
		}
		if err := rows.Err(); err != nil {
			return 0, err
		}
		if unresolvedCIDReferences(refs, ids) {
			if a.log != nil {
				a.log.Warn("inline image migration skipped unmatched message", "message", item.id)
			}
			return 0, nil
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE messages SET body_html=?,updated_at=?,
 size_bytes=MAX(0,size_bytes-length(CAST(COALESCE(body_html,'') AS BLOB)))+?
 WHERE id=? AND raw_path=? AND updated_at=? AND COALESCE(body_html,'')<>?`,
		body, now, len(body), item.id, item.rawPath, item.updatedAt, body)
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), tx.Commit()
}

// attachmentFileMatchesBytes 比对磁盘上的附件与刚从原文解出的字节。
// 迁移的候选只能按 filename+type+size 缩小范围（旧库没有 content_id），
// 同名同大小的两张内嵌图必须再比内容才不会张冠李戴。
// 路径先过附件根目录校验：数据库里的路径写脏时不能拿来做任意文件读取。
func (a *App) attachmentFileMatchesBytes(storagePath string, want []byte) (bool, error) {
	root := filepath.Join(a.config().DataDir, "attachments")
	f, err := openAttachmentUnderRoot(root, storagePath)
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
// 保留 cid 的版本，并按 filename+type+size 给缺失 content_id 的附件行补值。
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

	// A non-directory mount placeholder can fail even the symlink check
	// below. Do not classify every message as permanently outside the root.
	if rootPath := strings.TrimSpace(a.config().MaildirRoot); len(candidates) > 0 && rootPath != "" {
		root, err := os.OpenRoot(rootPath)
		if err != nil {
			if a.log != nil {
				a.log.Warn("inline image migration deferred: maildir root unavailable", "error", err)
			}
			return nil
		}
		root.Close()
	}

	updatedMessages, updatedAttachments := 0, 0
	deferred, skipped := 0, 0
	now := a.now().UTC().Format(time.RFC3339Nano)
	for _, item := range candidates {
		if ok, err := a.pathIsUnderMaildirRoot(item.rawPath); err != nil || !ok {
			// 当前根目录以外的历史路径跳过，不因单封邮件阻塞迁移。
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
			if info, rootErr := os.Stat(a.config().MaildirRoot); rootErr != nil || !info.IsDir() {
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
		body, attachments, err := a.parseImageMigration(raw, mailHTMLAndCID)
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
		// 原文中的 Content-ID 也可能只标识 related 根正文。没有要比对的
		// CID 附件且正文不引用图片时，无需为每封邮件查询附件表。
		refs := cidReferencesInHTML(body)
		if len(attachments) == 0 && len(refs) == 0 {
			continue
		}
		attRows, err := a.db.QueryContext(ctx, `SELECT id,filename,content_type,size_bytes,storage_path,COALESCE(content_id,'') FROM attachments WHERE message_id=?`, item.id)
		if err != nil {
			return err
		}
		var existing []legacyAttachmentRow
		assigned := make(map[string][]legacyAttachmentRow)
		for attRows.Next() {
			var row legacyAttachmentRow
			var contentID string
			if err := attRows.Scan(&row.id, &row.filename, &row.contentType, &row.size, &row.storagePath, &contentID); err != nil {
				attRows.Close()
				return err
			}
			if contentID == "" {
				existing = append(existing, row)
			} else {
				key := strings.ToLower(strings.TrimSpace(contentID))
				assigned[key] = append(assigned[key], row)
			}
		}
		if err := attRows.Err(); err != nil {
			attRows.Close()
			return err
		}
		attRows.Close()
		// A download may have exactly the same name and bytes as a logo.
		// Its MIME type still determines whether the reader can display it.
		findMatch := func(rows []legacyAttachmentRow, name, kind string, decoded []byte) int {
			for i := range rows {
				row := &rows[i]
				if row.used || row.filename != name || row.size != int64(len(decoded)) || safeOutboundAttachmentContentType(row.contentType) != kind {
					continue
				}
				same, err := a.attachmentFileMatchesBytes(row.storagePath, decoded)
				if err != nil && a.log != nil {
					a.log.Warn("inline image migration could not compare attachment bytes", "message", item.id, "attachment", row.id, "error", err)
				}
				if same {
					row.used = true
					return i
				}
			}
			return -1
		}
		for _, attachment := range attachments {
			if len(existing) == 0 {
				break
			}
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
			kind := safeOutboundAttachmentContentType(attachment.ContentType)
			// Consume matches from a previous run first. Different CIDs can
			// have the same filename and bytes (for example repeated logos).
			if findMatch(assigned[strings.ToLower(contentID)], name, kind, decoded) >= 0 {
				continue
			}
			i := findMatch(existing, name, kind, decoded)
			if i < 0 {
				continue
			}
			result, err := a.db.ExecContext(ctx, `UPDATE attachments SET content_id=?
				WHERE id=? AND message_id=? AND storage_path=? AND content_type=? AND COALESCE(content_id,'')=''
				AND EXISTS (SELECT 1 FROM messages WHERE id=? AND raw_path=? AND updated_at=?)`,
				contentID, existing[i].id, item.id, existing[i].storagePath, existing[i].contentType, item.id, item.rawPath, item.updatedAt)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			updatedAttachments += int(n)
		}
		if len(refs) == 0 {
			continue
		}
		n, err := a.restoreImageBody(ctx, item, body, now, refs)
		if err != nil {
			return err
		}
		updatedMessages += n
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
