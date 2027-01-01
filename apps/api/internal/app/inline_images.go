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
const inlineImageMigrationBatchSize = 200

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

// Compare the same metadata used when storing a MIME part. A download and
// an inline image can share both filename and bytes.
type legacyAttachmentKey struct {
	filename  string
	mediaType string
	size      int64
}

type legacyAttachmentRow struct {
	id          string
	key         legacyAttachmentKey
	contentType string // original database value for the conditional update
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
// 文件名、媒体类型和大小都匹配时，仍需比对内容以区分不同图片。
// 路径先过附件根目录校验：数据库里的路径写脏时不能拿来做任意文件读取。
func (a *App) attachmentFileMatchesBytes(storagePath string, want []byte) (bool, error) {
	root := filepath.Join(a.config().DataDir, "attachments")
	f, _, err := openRegularMailFile(root, storagePath)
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

// Match CID-bearing MIME attachments against stored files. The caller skips
// this read when the parser found no attachment that can supply a CID.
func (a *App) repairAttachmentContentIDs(ctx context.Context, item legacyInlineImageRow, attachments []AttachmentInput) (updated, skipped int, err error) {
	attRows, err := a.db.QueryContext(ctx, `SELECT id,filename,size_bytes,content_type,storage_path,COALESCE(content_id,'') FROM attachments WHERE message_id=?`, item.id)
	if err != nil {
		return updated, skipped, err
	}
	var existing []legacyAttachmentRow
	assigned := make(map[string][]legacyAttachmentRow)
	for attRows.Next() {
		var row legacyAttachmentRow
		var contentID string
		if err := attRows.Scan(&row.id, &row.key.filename, &row.key.size, &row.contentType, &row.storagePath, &contentID); err != nil {
			attRows.Close()
			return updated, skipped, err
		}
		row.key.mediaType = safeOutboundAttachmentContentType(row.contentType)
		if contentID == "" {
			existing = append(existing, row)
		} else {
			key := strings.ToLower(strings.TrimSpace(contentID))
			assigned[key] = append(assigned[key], row)
		}
	}
	if err := attRows.Err(); err != nil {
		attRows.Close()
		return updated, skipped, err
	}
	attRows.Close()
	findMatch := func(rows []legacyAttachmentRow, key legacyAttachmentKey, decoded []byte) *legacyAttachmentRow {
		for i := range rows {
			row := &rows[i]
			if row.used || row.key != key {
				continue
			}
			same, err := a.attachmentFileMatchesBytes(row.storagePath, decoded)
			if err != nil && a.log != nil {
				a.log.Warn("inline image migration could not compare attachment bytes", "message", item.id, "attachment", row.id, "error", err)
			}
			if same {
				row.used = true
				return row
			}
		}
		return nil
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
		key := legacyAttachmentKey{
			filename:  sanitizeAttachmentFilename(attachment.Filename),
			mediaType: safeOutboundAttachmentContentType(attachment.ContentType),
			size:      int64(len(decoded)),
		}
		// Consume matches from a previous run first. Different CIDs can
		// have the same filename and bytes (for example repeated logos).
		if findMatch(assigned[strings.ToLower(contentID)], key, decoded) != nil {
			continue
		}
		match := findMatch(existing, key, decoded)
		if match == nil {
			continue
		}
		result, err := a.db.ExecContext(ctx, `UPDATE attachments SET content_id=?
			WHERE id=? AND message_id=? AND storage_path=? AND content_type=? AND COALESCE(content_id,'')=''
			AND EXISTS (SELECT 1 FROM messages WHERE id=? AND raw_path=? AND updated_at=?)`,
			contentID, match.id, item.id, match.storagePath, match.contentType, item.id, item.rawPath, item.updatedAt)
		if err != nil {
			return updated, skipped, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return updated, skipped, err
		}
		updated += int(n)
	}
	return updated, skipped, nil
}

func (a *App) inlineImageMigrationCandidates(ctx context.Context, afterID string) ([]legacyInlineImageRow, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT id,raw_path,updated_at FROM messages
		WHERE id>? AND COALESCE(raw_path,'')<>'' AND has_attachments=1
		ORDER BY id LIMIT ?`, afterID, inlineImageMigrationBatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	candidates := make([]legacyInlineImageRow, 0, inlineImageMigrationBatchSize)
	for rows.Next() {
		var item legacyInlineImageRow
		if err := rows.Scan(&item.id, &item.rawPath, &item.updatedAt); err != nil {
			return nil, err
		}
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return candidates, nil
}

// migrateInlineImageContentIDs 修复旧版本留下的两类内嵌图数据：
//
//  1. 旧的 HTML 消毒器把 <img src="cid:…"> 的 src 整条删掉，正文里的内嵌图
//     引用在入库时就已经丢失；
//  2. attachments 表没有 content_id，阅读器无法把 cid 映射到具体附件。
//
// 只处理 raw_path 非空且有附件的邮件：重新解析原始 MIME，把 body_html 换回
// 保留 cid 的版本，并给元数据和内容都匹配的附件行补全 content_id。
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

	candidates, err := a.inlineImageMigrationCandidates(ctx, "")
	if err != nil {
		return err
	}

	// pathRelUnderRoot 会解析符号链接。挂载点被普通文件占位时，每条路径
	// 都会解析失败，必须先区分整批不可读和单封原件缺失。
	rootPath := strings.TrimSpace(a.config().MaildirRoot)
	var root *os.Root
	if len(candidates) > 0 {
		if rootPath == "" {
			if a.log != nil {
				a.log.Warn("inline image migration deferred: maildir root not configured")
			}
			return nil
		}
		// 末尾的 /. 要求打开目录，避免打开 FIFO 占位文件时阻塞启动。
		root, err = os.OpenRoot(rootPath + string(filepath.Separator) + ".")
		if err != nil {
			if a.log != nil {
				a.log.Warn("inline image migration deferred: maildir root unavailable", "error", err)
			}
			return nil
		}
		defer root.Close()
	}

	updatedMessages, updatedAttachments, skipped := 0, 0, 0
	now := a.now().UTC().Format(time.RFC3339Nano)
	// ID stays unchanged while repairing a message. Close each bounded query
	// before file reads and writes, then seek past the batch even if it was skipped.
	for len(candidates) > 0 {
		for _, item := range candidates {
			rel, ok, err := pathRelUnderRoot(rootPath, item.rawPath)
			if err != nil || !ok {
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
			raw, err := readMaildirRawMessage(root, rel, maxMaildirRawMessageBytes)
			if err != nil {
				skipped++
				if a.log != nil {
					a.log.Warn("inline image migration skipped unreadable message", "message", item.id, "path", item.rawPath, "error", err)
				}
				continue
			}
			// Content-ID 头大小写由发件端决定，查找时不区分大小写。
			if !containsFoldBytes(raw, contentIDHeaderName) {
				continue
			}
			parsed, err := a.imageRepairParts(raw, mimeHTMLWithCID)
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
			if len(parsed.Attachments) > 0 {
				updated, unreadable, err := a.repairAttachmentContentIDs(ctx, item, parsed.Attachments)
				if err != nil {
					return err
				}
				updatedAttachments += updated
				skipped += unreadable
			}
			// A related root can have its own Content-ID even without a CID
			// attachment. Existing mappings may still let us restore its HTML.
			refs := cidReferencesInHTML(parsed.HTML)
			if len(refs) == 0 {
				continue
			}
			n, err := a.restoreImageBody(ctx, item, parsed.HTML, now, refs)
			if err != nil {
				return err
			}
			updatedMessages += n
		}
		if len(candidates) < inlineImageMigrationBatchSize {
			break
		}
		afterID := candidates[len(candidates)-1].id
		candidates, err = a.inlineImageMigrationCandidates(ctx, afterID)
		if err != nil {
			return err
		}
	}

	// 已打开的目录在卸载或替换后仍可能可读。只为本次读取的目录写完成标记。
	if root != nil {
		opened, openErr := root.Stat(".")
		current, statErr := os.Stat(rootPath)
		if openErr != nil || statErr != nil || !os.SameFile(opened, current) {
			if a.log != nil {
				a.log.Warn("inline image migration deferred: maildir root changed or unavailable")
			}
			return nil
		}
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
