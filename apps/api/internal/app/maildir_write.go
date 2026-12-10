package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func (a *App) buildStoredMessageMIME(ctx context.Context, msg storedMessage, attachments []AttachmentInput) ([]byte, error) {
	folder, err := a.folderNameByID(ctx, msg.FolderID)
	if err != nil {
		return nil, err
	}
	m := MIMEMessage{From: msg.From, FromName: msg.FromName, To: msg.To, CC: msg.CC, BCC: msg.BCC,
		Subject: msg.Subject, Text: msg.BodyText, HTML: msg.BodyHTML, MessageID: msg.MessageID,
		InReplyTo: msg.InReplyTo, References: msg.References, ReplyTo: msg.ReplyTo,
		Date: messageDate(msg), Attachments: attachments}
	if strings.EqualFold(folder, "Drafts") || strings.EqualFold(folder, "Sent") {
		return buildPrivateMIME(m)
	}
	return BuildMIME(m)
}

func (a *App) writeStoredMessageToMaildir(ctx context.Context, messageID string, msg storedMessage, attachments []AttachmentInput, stableFilename ...string) error {
	if strings.TrimSpace(a.config().MaildirRoot) == "" || strings.TrimSpace(msg.MailboxID) == "" || strings.TrimSpace(msg.FolderID) == "" {
		return nil
	}
	raw, err := a.buildStoredMessageMIME(ctx, msg, attachments)
	if err != nil {
		return err
	}
	if len(stableFilename) > 0 {
		return a.writeRawMessageToMaildirFolder(ctx, messageID, "", raw, false, false, stableFilename[0])
	}
	return a.writeRawMessageToMaildir(ctx, messageID, raw, false)
}

func (a *App) rewriteMessageMaildir(ctx context.Context, messageID string) error {
	if strings.TrimSpace(a.config().MaildirRoot) == "" {
		return nil
	}
	msg, err := a.storedMessageByID(ctx, messageID)
	if err != nil {
		return err
	}
	// 线程头与 Reply-To 单独取，且允许失败：storedMessageByID 也会被原生备份
	// 拿冻结库（可能是 .177 之前的旧 schema）调用，把新列塞进公共 SELECT 会让
	// 旧库上的草稿重建直接判无效。缺列时只是不写这三个头，不影响其余字段。
	msg.ReplyTo, msg.InReplyTo, msg.References, err = a.messageThreadingHeaders(ctx, messageID)
	if err != nil {
		return err
	}
	attachments, err := a.attachmentInputsForMessageRaw(ctx, messageID)
	if err != nil {
		return err
	}
	raw, err := a.buildStoredMessageMIME(ctx, msg, attachments)
	if err != nil {
		return err
	}
	return a.writeRawMessageToMaildir(ctx, messageID, raw, true)
}

// messageThreadingHeaders 读线程头与 Reply-To。单独查询、允许失败：公共的
// storedMessageByID 也会在原生备份里对冻结库执行（可能缺 .177 之前的列），
// 不能把这几列塞进那里的 SELECT。只有确认旧 schema 缺列时才返回空串，MIME
// 只是少几个头；其他查询错误必须上抛，避免静默丢掉线程头。
func (a *App) messageThreadingHeaders(ctx context.Context, messageID string) (replyTo, inReplyTo, references string, err error) {
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(reply_to,''),COALESCE(in_reply_to,''),COALESCE(msg_references,'') FROM messages WHERE id=?`, messageID).Scan(&replyTo, &inReplyTo, &references); err != nil {
		var threadColumns int
		if schemaErr := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('messages') WHERE name IN ('reply_to','in_reply_to','msg_references')`).Scan(&threadColumns); schemaErr != nil || threadColumns == 3 {
			return "", "", "", err
		}
	}
	return replyTo, inReplyTo, references, nil
}

func (a *App) writeRawMessageToMaildir(ctx context.Context, messageID string, raw []byte, replace bool) error {
	// 目录必须留给锁内的 maildirMessageState 决定：锁外读到的 FolderID 可能
	// 已被并发 move 改掉，拿旧值覆盖会让文件与数据库里的 folder_id 不一致。
	return a.writeRawMessageToMaildirFolder(ctx, messageID, "", raw, replace, false)
}

// writeRawMessageToMaildirFolder 串行化同一封邮件的读改写，再交给内部实现。
func (a *App) writeRawMessageToMaildirFolder(ctx context.Context, messageID, folderID string, raw []byte, replace bool, updateFolder bool, stableFilename ...string) error {
	defer a.lockMaildirMessage(messageID)()
	return a.writeRawMessageToMaildirFolderLocked(ctx, messageID, folderID, raw, replace, updateFolder, stableFilename...)
}

func (a *App) writeRawMessageToMaildirFolderLocked(ctx context.Context, messageID, folderID string, raw []byte, replace bool, updateFolder bool, stableFilename ...string) error {
	if strings.TrimSpace(a.config().MaildirRoot) == "" {
		return nil
	}
	state, err := a.maildirMessageState(ctx, messageID)
	if err != nil {
		return err
	}
	if folderID != "" {
		oldFolderID := state.FolderID
		state.FolderID = folderID
		if updateFolder && oldFolderID != "" && oldFolderID != state.FolderID {
			if _, err := a.bumpFolderModSeq(ctx, oldFolderID); err != nil {
				return err
			}
		}
	}
	if state.MailboxID == "" || state.FolderID == "" {
		return nil
	}
	if !replace && state.RawPath != "" {
		if ok, err := a.pathIsUnderMaildirRoot(state.RawPath); err != nil {
			return err
		} else if ok {
			if _, err := os.Stat(state.RawPath); err == nil {
				return nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	mb, err := a.maildirMailboxByID(ctx, state.MailboxID)
	if err != nil {
		return err
	}
	folderName, err := a.folderNameByID(ctx, state.FolderID)
	if err != nil {
		return err
	}
	base := filepath.Join(strings.TrimSpace(a.config().MaildirRoot), mb.Domain, mb.LocalPart, "Maildir")
	folderBase := maildirFolderPath(base, folderName)
	subdir := "cur"
	if strings.EqualFold(folderName, "Inbox") && !state.IsRead {
		subdir = "new"
	}
	if err := a.ensureMaildirFolderDirs(base, folderBase); err != nil {
		return err
	}
	filename := maildirFilename(messageID, state.MessageID)
	if len(stableFilename) > 0 {
		// A durable local job reuses its own ID even after a crash between rename
		// and storing raw_path. Ordinary edits still get fresh filenames.
		filename = safeMaildirName(stableFilename[0])
	}
	tmpPath := filepath.Join(folderBase, "tmp", filename)
	finalPath := filepath.Join(folderBase, subdir, filename)
	finalPath = maildirPathWithFlags(finalPath, state.IsRead, state.IsStarred)
	if err := os.WriteFile(tmpPath, raw, 0o600); err != nil {
		return err
	}
	if err := applyMaildirOwnership(tmpPath); err != nil {
		// chown 在 NFS root-squash / userns 映射下经常失败；这里不能因此
		// 让建草稿和发信整体 500（tmp 删了、数据库行也回滚，用户什么都做不了）。
		a.log.Warn("failed to chown maildir tmp file", "path", tmpPath, "error", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if updateFolder {
		if state.IMAPUID > 0 && folderID == "" {
			modSeq, metaErr := a.bumpFolderModSeq(ctx, state.FolderID)
			if metaErr != nil {
				return metaErr
			}
			_, err = a.db.ExecContext(ctx, `UPDATE messages SET folder_id=?,raw_path=?,imap_modseq=CASE WHEN ? > 0 THEN ? ELSE imap_modseq END,updated_at=? WHERE id=?`, state.FolderID, finalPath, modSeq, modSeq, a.now().UTC().Format(time.RFC3339Nano), messageID)
		} else {
			meta, metaErr := a.nextIMAPMetadata(ctx, a.db, state.FolderID)
			if metaErr != nil {
				return metaErr
			}
			_, err = a.db.ExecContext(ctx, `UPDATE messages SET folder_id=?,raw_path=?,imap_uid=?,imap_modseq=?,updated_at=? WHERE id=?`, state.FolderID, finalPath, meta.UID, meta.ModSeq, a.now().UTC().Format(time.RFC3339Nano), messageID)
		}
	} else {
		modSeq, metaErr := a.bumpFolderModSeq(ctx, state.FolderID)
		if metaErr != nil {
			return metaErr
		}
		_, err = a.db.ExecContext(ctx, `UPDATE messages SET raw_path=?,imap_modseq=CASE WHEN ? > 0 THEN ? ELSE imap_modseq END,updated_at=? WHERE id=?`, finalPath, modSeq, modSeq, a.now().UTC().Format(time.RFC3339Nano), messageID)
	}
	if err != nil {
		// 数据库没更新成功：新文件不能留，旧文件和旧 raw_path 必须原样可用。
		if !sameMaildirPath(state.RawPath, finalPath) {
			_ = os.Remove(finalPath)
		}
		return err
	}
	// 先让库指向新文件，再删旧文件。顺序反过来的话 UPDATE 一旦失败
	// （单连接下 SQLITE_BUSY 很常见），旧文件已经没了、新文件没人引用。
	if (replace || state.RawPath != "") && !sameMaildirPath(state.RawPath, finalPath) {
		if removeErr := a.removeMaildirPath(ctx, state.RawPath); removeErr != nil {
			// 库里已经指向新文件，旧文件删不掉只留下一个孤儿；
			// 记下来便于排查磁盘增长，不能让整次写入失败。
			a.log.Warn("failed to remove replaced maildir file", "path", state.RawPath, "error", removeErr)
		}
	}
	return nil
}

func (a *App) moveMessageMaildir(ctx context.Context, messageID, targetFolderID string) error {
	defer a.lockMaildirMessage(messageID)()
	if strings.TrimSpace(a.config().MaildirRoot) == "" {
		state, stateErr := a.maildirMessageState(ctx, messageID)
		if stateErr != nil {
			return stateErr
		}
		if state.FolderID != "" && state.FolderID == targetFolderID {
			// 已经在目标文件夹：与 maildir 分支同口径直接返回，
			// 否则 UID/MODSEQ 白涨一次，CONDSTORE 客户端看到不存在的变更。
			return nil
		}
		if state.FolderID != "" {
			if _, err := a.bumpFolderModSeq(ctx, state.FolderID); err != nil {
				return err
			}
		}
		meta, metaErr := a.nextIMAPMetadata(ctx, a.db, targetFolderID)
		if metaErr != nil {
			return metaErr
		}
		_, err := a.db.ExecContext(ctx, `UPDATE messages SET folder_id=?,imap_uid=?,imap_modseq=?,updated_at=? WHERE id=?`, targetFolderID, meta.UID, meta.ModSeq, a.now().UTC().Format(time.RFC3339Nano), messageID)
		return err
	}
	state, err := a.maildirMessageState(ctx, messageID)
	if err != nil {
		return err
	}
	if state.MailboxID == "" {
		return nil
	}
	if state.FolderID == targetFolderID && state.RawPath != "" {
		// 已经在目标文件夹：不能再 nextIMAPMetadata，否则 UID/MODSEQ 白涨一次，
		// CONDSTORE 客户端会看到一次并不存在的变更。
		return nil
	}
	sourceFolderID := state.FolderID
	state.FolderID = targetFolderID
	if state.RawPath == "" {
		return a.writeMessageToNewMaildirFolder(ctx, messageID, targetFolderID)
	}
	ok, err := a.pathIsUnderMaildirRoot(state.RawPath)
	if err != nil {
		return err
	}
	if !ok {
		return a.writeMessageToNewMaildirFolder(ctx, messageID, targetFolderID)
	}
	if _, err := os.Stat(state.RawPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return a.writeMessageToNewMaildirFolder(ctx, messageID, targetFolderID)
		}
		return err
	}
	mb, err := a.maildirMailboxByID(ctx, state.MailboxID)
	if err != nil {
		return err
	}
	folderName, err := a.folderNameByID(ctx, targetFolderID)
	if err != nil {
		return err
	}
	base := filepath.Join(strings.TrimSpace(a.config().MaildirRoot), mb.Domain, mb.LocalPart, "Maildir")
	folderBase := maildirFolderPath(base, folderName)
	if err := a.ensureMaildirFolderDirs(base, folderBase); err != nil {
		return err
	}
	// 目标文件名必须按库里的已读/星标状态重新生成 flags，不能直接沿用源文件名：
	// 源文件可能叫 `...:2,S` 而库里是未读（标记未读只改了库/或上次改名失败），
	// 原样搬过去后下一轮 maildir 同步又会按 `S` 把它改回已读，标记未读等于没标。
	targetPath := maildirPathWithFlags(
		filepath.Join(folderBase, "cur", filepath.Base(state.RawPath)),
		state.IsRead,
		state.IsStarred,
	)
	moved := false
	if filepath.Clean(targetPath) != filepath.Clean(state.RawPath) {
		// 同上：rename 前先推 updated_at，避免 cleanup 在 raw_path 更新前介入。
		if _, err := a.db.ExecContext(ctx, `UPDATE messages SET updated_at=? WHERE id=?`, a.now().UTC().Format(time.RFC3339Nano), messageID); err != nil {
			return err
		}
		if err := os.Rename(state.RawPath, targetPath); err != nil {
			return err
		}
		moved = true
		// 文件已经 rename 到新文件夹；后面任何一步失败都必须搬回去，
		// 否则库里的 raw_path 仍指旧路径，cleanup 会把整封邮件连附件删掉。
		defer func() {
			if moved {
				if renameErr := os.Rename(targetPath, state.RawPath); renameErr != nil {
					a.log.Error("failed to roll back maildir move", "from", targetPath, "to", state.RawPath, "error", renameErr)
				}
			}
		}()
		if err := applyMaildirOwnership(targetPath); err != nil {
			// rename 已经完成，这里再返回错误只会让库里的 raw_path 指向旧路径。
			// chown 失败在 NFS root-squash / userns 映射下是常态，记日志继续。
			a.log.Warn("failed to chown moved maildir file", "path", targetPath, "error", err)
		}
	}
	if sourceFolderID != "" && sourceFolderID != targetFolderID {
		if _, err := a.bumpFolderModSeq(ctx, sourceFolderID); err != nil {
			return err
		}
	}
	meta, err := a.nextIMAPMetadata(ctx, a.db, targetFolderID)
	if err != nil {
		return err
	}
	_, err = a.db.ExecContext(ctx, `UPDATE messages SET folder_id=?,raw_path=?,imap_uid=?,imap_modseq=?,updated_at=? WHERE id=?`, targetFolderID, targetPath, meta.UID, meta.ModSeq, a.now().UTC().Format(time.RFC3339Nano), messageID)
	if err != nil {
		return err
	}
	moved = false
	return nil
}

func (a *App) writeMessageToNewMaildirFolder(ctx context.Context, messageID, folderID string) error {
	msg, err := a.storedMessageByID(ctx, messageID)
	if err != nil {
		return err
	}
	msg.FolderID = folderID
	// 缺 raw_path 时按库重建 MIME，线程头必须一起带上，否则搬文件夹后
	// 会话线程断掉（与 rewriteMessageMaildir 同口径）。
	msg.ReplyTo, msg.InReplyTo, msg.References, err = a.messageThreadingHeaders(ctx, messageID)
	if err != nil {
		return err
	}
	attachments, err := a.attachmentInputsForMessageRaw(ctx, messageID)
	if err != nil {
		return err
	}
	raw, err := a.buildStoredMessageMIME(ctx, msg, attachments)
	if err != nil {
		return err
	}
	return a.writeRawMessageToMaildirFolderLocked(ctx, messageID, folderID, raw, true, true)
}

func (a *App) deleteMessageMaildirFile(ctx context.Context, messageID string) error {
	// #48：与 move/flags 共用同一把消息锁，避免并发 move 时删到旧路径、新文件残留被重新导入。
	defer a.lockMaildirMessage(messageID)()
	var rawPath string
	if err := a.db.QueryRowContext(ctx, `SELECT raw_path FROM messages WHERE id=?`, messageID).Scan(&rawPath); err != nil {
		// 行已经不存在时视为「已经删干净」：调用方经常是清理脚本或外部账号
		// 删除流程，手里可能拿着一条陈旧引用，不能因此让整批清理失败。
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	return a.removeMaildirPath(ctx, rawPath)
}

func (a *App) updateMessageMaildirFlags(ctx context.Context, messageID string, read, starred *bool) error {
	defer a.lockMaildirMessage(messageID)()
	if strings.TrimSpace(a.config().MaildirRoot) == "" {
		return nil
	}
	state, err := a.maildirMessageState(ctx, messageID)
	if err != nil {
		return err
	}
	if state.RawPath == "" {
		return nil
	}
	ok, err := a.pathIsUnderMaildirRoot(state.RawPath)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if _, err := os.Stat(state.RawPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	currentRead := state.IsRead
	currentStarred := state.IsStarred
	if read != nil {
		currentRead = *read
	}
	if starred != nil {
		currentStarred = *starred
	}
	targetPath := maildirPathWithFlags(state.RawPath, currentRead, currentStarred)
	if filepath.Clean(targetPath) == filepath.Clean(state.RawPath) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return err
	}
	// 先把 updated_at 推到现在：cleanup 只处理 5 分钟前的行，rename 后到
	// UPDATE raw_path 之间即使被扫描看到，也不会把这条当「磁盘已删」清掉。
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET updated_at=? WHERE id=?`, a.now().UTC().Format(time.RFC3339Nano), messageID); err != nil {
		return err
	}
	if err := os.Rename(state.RawPath, targetPath); err != nil {
		return err
	}
	moved := true
	defer func() {
		if moved {
			if renameErr := os.Rename(targetPath, state.RawPath); renameErr != nil {
				a.log.Error("failed to roll back maildir flag rename", "from", targetPath, "to", state.RawPath, "error", renameErr)
			}
		}
	}()
	if err := applyMaildirOwnership(targetPath); err != nil {
		a.log.Warn("failed to chown maildir file after flag change", "path", targetPath, "error", err)
	}
	modSeq, err := a.bumpFolderModSeq(ctx, state.FolderID)
	if err != nil {
		return err
	}
	_, err = a.db.ExecContext(ctx, `UPDATE messages SET raw_path=?,imap_modseq=CASE WHEN ? > 0 THEN ? ELSE imap_modseq END,updated_at=? WHERE id=?`, targetPath, modSeq, modSeq, a.now().UTC().Format(time.RFC3339Nano), messageID)
	if err != nil {
		return err
	}
	moved = false
	return nil
}

func (a *App) removeMaildirPath(ctx context.Context, rawPath string) error {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return nil
	}
	ok, err := a.pathIsUnderMaildirRoot(rawPath)
	if err != nil || !ok {
		if err != nil {
			return err
		}
		return errors.New("maildir path outside root")
	}
	if err := os.Remove(rawPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (a *App) backfillSQLiteMessagesToMaildir(ctx context.Context) (int, []string, error) {
	if strings.TrimSpace(a.config().MaildirRoot) == "" {
		return 0, nil, nil
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM messages WHERE mailbox_id IS NOT NULL AND mailbox_id<>'' AND folder_id IS NOT NULL AND folder_id<>'' AND raw_path='' AND updated_at<=? ORDER BY updated_at LIMIT 100`, a.now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, nil, err
	}
	var ids []string
	for rows.Next() {
		select {
		case <-ctx.Done():
			rows.Close()
			return 0, nil, ctx.Err()
		default:
		}
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, nil, err
	}
	if err := rows.Close(); err != nil {
		return 0, nil, err
	}
	count := 0
	failures := []string{}
	for _, id := range ids {
		if err := a.rewriteMessageMaildir(ctx, id); err != nil {
			// 一条写不出去（附件丢失、磁盘满、权限）就跳过它继续处理后面的，
			// 否则这一行永远排在最前面，整条补写队列原地卡死。
			a.log.Warn("failed to backfill maildir message", "message", id, "error", err)
			failures = append(failures, fmt.Sprintf("backfill %s: %v", id, err))
			// 把失败行推到队尾并退避 10 分钟：既不会饿死后面的邮件，
			// 也不会让一条永久坏行每 5 秒重试一次刷日志/占连接。
			_, _ = a.db.ExecContext(ctx, `UPDATE messages SET updated_at=? WHERE id=?`, a.now().UTC().Add(10*time.Minute).Format(time.RFC3339Nano), id)
			continue
		}
		count++
	}
	return count, failures, nil
}

type maildirMessageState struct {
	MailboxID  string
	FolderID   string
	MessageID  string
	RawPath    string
	IsRead     bool
	IsStarred  bool
	IMAPUID    int64
	IMAPModSeq int64
}

func (a *App) maildirMessageState(ctx context.Context, id string) (maildirMessageState, error) {
	var state maildirMessageState
	var mailboxID, folderID sql.NullString
	var read, starred int
	err := a.db.QueryRowContext(ctx, `SELECT mailbox_id,folder_id,message_id,raw_path,is_read,is_starred,imap_uid,imap_modseq FROM messages WHERE id=?`, id).Scan(&mailboxID, &folderID, &state.MessageID, &state.RawPath, &read, &starred, &state.IMAPUID, &state.IMAPModSeq)
	if err != nil {
		return state, err
	}
	state.MailboxID = mailboxID.String
	state.FolderID = folderID.String
	state.IsRead = intBool(read)
	state.IsStarred = intBool(starred)
	return state, nil
}

func (a *App) storedMessageByID(ctx context.Context, id string) (storedMessage, error) {
	return storedMessageByIDWithQuery(ctx, a.db, id)
}

func storedMessageByIDWithQuery(ctx context.Context, db dbQueryer, id string) (storedMessage, error) {
	row := db.QueryRowContext(ctx, `SELECT COALESCE(mailbox_id,''),COALESCE(folder_id,''),recipient_addr,message_uid,message_id,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,sent_at,received_at,snippet,body_text,body_html,is_read,is_starred,raw_path FROM messages WHERE id=?`, id)
	var msg storedMessage
	var toJSON, ccJSON, bccJSON, sent, received string
	var read, starred int
	err := row.Scan(&msg.MailboxID, &msg.FolderID, &msg.RecipientAddr, &msg.MessageUID, &msg.MessageID, &msg.Subject, &msg.From, &msg.FromName, &toJSON, &ccJSON, &bccJSON, &sent, &received, &msg.Snippet, &msg.BodyText, &msg.BodyHTML, &read, &starred, &msg.RawPath)
	if err != nil {
		return msg, err
	}
	msg.To = jsonDecodeSlice(toJSON)
	msg.CC = jsonDecodeSlice(ccJSON)
	msg.BCC = jsonDecodeSlice(bccJSON)
	msg.SentAt = parseTime(sent)
	msg.ReceivedAt = parseTime(received)
	msg.IsRead = intBool(read)
	msg.IsStarred = intBool(starred)
	return msg, nil
}

func (a *App) attachmentInputsForMessage(ctx context.Context, messageID string) ([]AttachmentInput, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT filename,content_type,storage_path FROM attachments WHERE message_id=? ORDER BY filename`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttachmentInput
	for rows.Next() {
		var filename, contentType, storagePath string
		if err := rows.Scan(&filename, &contentType, &storagePath); err != nil {
			return nil, err
		}
		if ok, err := pathIsUnderRoot(filepath.Join(a.config().DataDir, "attachments"), storagePath); err != nil || !ok {
			return nil, fmt.Errorf("attachment %q path outside attachments root", filename)
		}
		data, err := os.ReadFile(storagePath)
		if err != nil {
			return nil, err
		}
		out = append(out, AttachmentInput{Filename: filename, ContentType: contentType, ContentBase64: base64.StdEncoding.EncodeToString(data)})
	}
	return out, rows.Err()
}

// attachmentInputsForMessageRaw 与 attachmentInputsForMessage 相同，但直接把
// 文件内容挂在结构体上，跳过 base64 编码再解码的一来一回。maildir 重写只在本
// 进程里用这些字节拼 MIME，不需要可序列化。
func (a *App) attachmentInputsForMessageRaw(ctx context.Context, messageID string) ([]AttachmentInput, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT filename,content_type,storage_path,COALESCE(content_id,'') FROM attachments WHERE message_id=? ORDER BY filename`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttachmentInput
	for rows.Next() {
		var filename, contentType, storagePath, contentID string
		if err := rows.Scan(&filename, &contentType, &storagePath, &contentID); err != nil {
			return nil, err
		}
		if ok, err := pathIsUnderRoot(filepath.Join(a.config().DataDir, "attachments"), storagePath); err != nil || !ok {
			return nil, fmt.Errorf("attachment %q path outside attachments root", filename)
		}
		data, err := os.ReadFile(storagePath)
		if err != nil {
			return nil, err
		}
		out = append(out, AttachmentInput{Filename: filename, ContentType: contentType, ContentID: contentID, decodedContent: data, contentDecoded: true})
	}
	return out, rows.Err()
}

func (a *App) maildirMailboxByID(ctx context.Context, mailboxID string) (maildirMailbox, error) {
	var mb maildirMailbox
	err := a.db.QueryRowContext(ctx, `SELECT m.id,m.address,m.local_part,d.name FROM mailboxes m JOIN domains d ON d.id=m.domain_id WHERE m.id=?`, mailboxID).Scan(&mb.ID, &mb.Address, &mb.LocalPart, &mb.Domain)
	return mb, err
}

func (a *App) folderNameByID(ctx context.Context, folderID string) (string, error) {
	var name string
	err := a.db.QueryRowContext(ctx, `SELECT name FROM folders WHERE id=?`, folderID).Scan(&name)
	return name, err
}

func (a *App) pathIsUnderMaildirRoot(path string) (bool, error) {
	root := strings.TrimSpace(a.config().MaildirRoot)
	if root == "" || strings.TrimSpace(path) == "" {
		return false, nil
	}
	return pathIsUnderRoot(root, path)
}

// pathRelUnderRoot 在判断包含关系的同时返回相对路径，调用方可以复用它，
// 避免对同一封邮件反复执行 Abs/Rel。
func pathRelUnderRoot(root, path string) (string, bool, error) {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(path) == "" {
		return "", false, nil
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", false, err
	}
	pathAbs, err := filepath.Abs(path)
	if err != nil {
		return "", false, err
	}
	rel, err := filepath.Rel(rootAbs, pathAbs)
	if err != nil {
		return "", false, err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false, nil
	}
	// 字面比较之外再按真实路径复核：root 内指向根外的符号链接不能通过（BUG-003/011/035）。
	// 路径尚不存在（例如即将创建的目录）时只能沿用字面判断。
	if realPath, evalErr := filepath.EvalSymlinks(pathAbs); evalErr == nil {
		realRoot, rootErr := filepath.EvalSymlinks(rootAbs)
		if rootErr != nil {
			realRoot = rootAbs
		}
		realRel, relErr := filepath.Rel(realRoot, realPath)
		if relErr != nil || realRel == "." || realRel == ".." || strings.HasPrefix(realRel, ".."+string(filepath.Separator)) {
			return "", false, nil
		}
	} else if !errors.Is(evalErr, os.ErrNotExist) {
		return "", false, evalErr
	}
	return rel, true, nil
}

// pathIsUnderRoot 判断 path 是否真的落在 root 里面（不允许等于 root 本身，也不允许 ..）。
// 所有「把数据库里的路径拿去打开文件」的地方都要先过这一道：
// 数据库里的值一旦被写脏，直接 os.Open 就是任意文件读取。
func pathIsUnderRoot(root, path string) (bool, error) {
	_, ok, err := pathRelUnderRoot(root, path)
	return ok, err
}

func (a *App) ensureMaildirFolderDirs(base, folderBase string) error {
	// 文件夹名来自远端 IMAP（或用户输入），一旦带上 `..` 就可能在 Maildir 根外
	// 建目录并落文件：这些邮件之后既不能从网页移动/删除，也不会被 cleanup 清理。
	cleanBase, cleanFolder := filepath.Clean(base), filepath.Clean(folderBase)
	if cleanFolder != cleanBase {
		ok, err := pathIsUnderRoot(cleanBase, cleanFolder)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("maildir folder escapes mailbox root: %q", folderBase)
		}
	}
	for _, sub := range []string{"tmp", "new", "cur"} {
		if err := os.MkdirAll(filepath.Join(folderBase, sub), 0o755); err != nil {
			return err
		}
	}
	for _, dir := range maildirOwnershipDirs(base, folderBase) {
		// 与文件级 chown 保持一致：NFS root-squash / userns 下目录 chown 会
		// 失败，但目录已经建好，继续写入比让整封邮件永久失败更有用。
		if err := applyMaildirOwnership(dir); err != nil {
			a.log.Warn("failed to change maildir directory ownership", "path", dir, "error", err)
		}
	}
	return nil
}

func maildirOwnershipDirs(base, folderBase string) []string {
	dirs := []string{
		filepath.Dir(filepath.Dir(base)),
		filepath.Dir(base),
		base,
	}
	if filepath.Clean(folderBase) != filepath.Clean(base) {
		dirs = append(dirs, folderBase)
	}
	dirs = append(dirs, filepath.Join(folderBase, "tmp"), filepath.Join(folderBase, "new"), filepath.Join(folderBase, "cur"))
	return dirs
}

// maildirFilename builds a unique-per-message Maildir name.
//
// The timestamp alone is not a uniqueness guarantee: Windows advances the wall clock in
// steps of roughly half a millisecond, so two writes for the same message in quick
// succession get the same name. That is harmless for distinct messages, whose names also
// carry their own ids, but callers rewriting one message must handle the collision — see
// the sameMaildirPath guard in writeRawMessageToMaildirFolder.
func maildirFilename(messageID, headerMessageID string) string {
	base := strings.TrimSpace(headerMessageID)
	if base == "" {
		base = messageID
	}
	return fmt.Sprintf("%d.%s.%s", time.Now().UnixNano(), safeMaildirName(messageID), safeMaildirName(base))
}

// sameMaildirPath reports whether two Maildir paths denote the same file.
//
// Comparison is case-insensitive on Windows and macOS, whose filesystems are by default
// too: a case-only difference there is the same file, and treating it as a different one
// would delete what was just written.
func sameMaildirPath(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func safeMaildirName(value string) string {
	value = strings.Trim(value, "<>")
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '.', r == '_', r == '-', r == '@':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "._-")
	if out == "" {
		out = "message"
	}
	if len(out) > 120 {
		out = out[:120]
	}
	return out
}

func messageDate(msg storedMessage) time.Time {
	if !msg.SentAt.IsZero() {
		return msg.SentAt
	}
	if !msg.ReceivedAt.IsZero() {
		return msg.ReceivedAt
	}
	return time.Now().UTC()
}

func maildirPathWithFlags(path string, read, starred bool) string {
	dir := filepath.Dir(path)
	name := filepath.Base(path)
	// 只改标志位时永远留在 cur/。以前「标为未读」会挪回 new/，而 new/ 的文件
	// 没有 `:2,` 信息段，下一轮同步按规范判成未读——在 Sent/Drafts 里又会因为
	// 「出站文件夹缺省算已读」翻回去，等于标了未读 5 秒后自己变回已读。
	if (read || starred) && filepath.Base(dir) != "cur" {
		dir = filepath.Join(filepath.Dir(dir), "cur")
	}
	base := name
	sep := maildirFlagSeparator()
	existingFlags := ""
	if idx := strings.LastIndex(base, sep); idx >= 0 {
		existingFlags = base[idx+len(sep):]
		base = base[:idx]
	}
	flags := preserveMaildirFlags(existingFlags, "SF")
	if read {
		flags = appendMaildirFlag(flags, 'S')
	}
	if starred {
		flags = appendMaildirFlag(flags, 'F')
	}
	// cur/ 里的文件必须带信息段，哪怕标志位是空的（`:2,`），否则会被当成 new/。
	if flags != "" || filepath.Base(dir) == "cur" {
		base += sep + flags
	}
	return filepath.Join(dir, base)
}

func preserveMaildirFlags(flags, managed string) string {
	var b strings.Builder
	for _, flag := range flags {
		if strings.ContainsRune(managed, flag) || strings.ContainsRune(b.String(), flag) {
			continue
		}
		b.WriteRune(flag)
	}
	return b.String()
}

func appendMaildirFlag(flags string, flag rune) string {
	if strings.ContainsRune(flags, flag) {
		return flags
	}
	return flags + string(flag)
}

func maildirFlagSeparator() string {
	if runtime.GOOS == "windows" {
		return "!2,"
	}
	return ":2,"
}

// removeMaildirFolderIfEmpty 删掉自定义文件夹在磁盘上的空目录。
// 只在 cur/new/tmp 全空时动手，避免误删还能被同步回来的邮件。
func (a *App) removeMaildirFolderIfEmpty(mailboxID, folderName string) {
	root := strings.TrimSpace(a.config().MaildirRoot)
	if root == "" || strings.TrimSpace(mailboxID) == "" || strings.TrimSpace(folderName) == "" {
		return
	}
	// R7 BUG-008：查询加超时，避免 SQLite 被锁时无限阻塞。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mb, err := a.maildirMailboxByID(ctx, mailboxID)
	if err != nil {
		return
	}
	folderBase := maildirFolderPath(filepath.Join(root, mb.Domain, mb.LocalPart, "Maildir"), folderName)
	if ok, err := a.pathIsUnderMaildirRoot(folderBase); err != nil || !ok {
		// 名字异常（含分隔符、`.`/`..`）时宁可不删，也不能 RemoveAll 到根目录之外。
		a.log.Warn("refusing to remove maildir folder outside root", "folder", folderBase, "error", err)
		return
	}
	for _, sub := range []string{"cur", "new", "tmp"} {
		entries, readErr := os.ReadDir(filepath.Join(folderBase, sub))
		if readErr != nil || len(entries) > 0 {
			return
		}
	}
	if err := os.RemoveAll(folderBase); err != nil {
		a.log.Warn("failed to remove maildir folder after delete", "folder", folderBase, "error", err)
	}
}
