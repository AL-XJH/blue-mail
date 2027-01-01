package app

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	netmail "net/mail"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// A directory rename also relocates staged files and pending rollback paths.
// Keep paths stable from lookup through commit or rollback. Message writers
// share the lock and take it after their message locks, before any transaction.
// Directory changes take it after maildirSyncMu and never wait on a message.
// A scanner may itself write mail, so writers cannot take maildirSyncMu.
var maildirPathsMu sync.RWMutex

func (a *App) holdMaildirPaths() func() {
	if strings.TrimSpace(a.config().MaildirRoot) == "" {
		return func() {}
	}
	maildirPathsMu.RLock()
	return maildirPathsMu.RUnlock
}

func (a *App) buildStoredMessageMIME(ctx context.Context, msg storedMessage, attachments []AttachmentInput) ([]byte, error) {
	// 仅有密送地址时才需判断是否为私有副本。写入目标仍由锁内的 maildirWriteState 校验。
	var folder string
	if len(msg.BCC) > 0 {
		var err error
		folder, err = a.folderNameByID(ctx, msg.FolderID)
		if err != nil {
			return nil, err
		}
	}
	return buildStoredMIMEForFolder(msg, attachments, folder)
}

func buildStoredMIMEForFolder(msg storedMessage, attachments []AttachmentInput, folder string) ([]byte, error) {
	m := MIMEMessage{From: msg.From, FromName: msg.FromName, To: msg.To, CC: msg.CC, BCC: msg.BCC,
		Subject: msg.Subject, Text: msg.BodyText, HTML: msg.BodyHTML, MessageID: msg.MessageID,
		InReplyTo: msg.InReplyTo, References: msg.References, ReplyTo: msg.ReplyTo,
		Date: messageDate(msg), Attachments: attachments}
	if msg.VacationReply {
		return buildVacationMIME(m)
	}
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
	defer a.lockMaildirMessage(messageID)()
	return a.rewriteMessageMaildirLocked(ctx, messageID)
}

func (a *App) rewriteMessageMaildirLocked(ctx context.Context, messageID string) error {
	if strings.TrimSpace(a.config().MaildirRoot) == "" {
		return nil
	}
	msg, err := a.maildirMIMEMessage(ctx, messageID)
	if err != nil {
		return err
	}
	return a.rebuildMaildirMIMELocked(ctx, messageID, msg, "")
}

// 候选列表不持有消息锁。等锁时投递、同步或另一轮补写可能已经写入了原文，
// 此时再重建会删掉原件和数据库没有保存的头字段。
func (a *App) backfillMaildirMessage(ctx context.Context, id string) (bool, error) {
	defer a.lockMaildirMessage(id)()
	msg, err := a.maildirMIMEMessage(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if msg.RawPath != "" || msg.MailboxID == "" || msg.FolderID == "" || strings.TrimSpace(a.config().MaildirRoot) == "" {
		return false, nil
	}
	if err := a.rebuildMaildirMIMELocked(ctx, id, msg, ""); err != nil {
		return false, err
	}
	return true, nil
}

type maildirMIMEInput struct {
	storedMessage
	hasParts    int
	uid, modSeq int64
}

// 正文和版本号由同一条查询读取。进程内消息锁不能阻止其他写者在
// 读取附件、编码 MIME 期间提交新版本。最终提交仍由 commitMaildirPath 复核。
func (m maildirMIMEInput) matches(state maildirMessageState) bool {
	return m.MailboxID == state.MailboxID && m.FolderID == state.FolderID && m.RawPath == state.RawPath &&
		m.uid == state.IMAPUID && m.modSeq == state.IMAPModSeq && m.MessageID == state.MessageID && m.IsRead == state.IsRead && m.IsStarred == state.IsStarred
}

// 旧备份仍使用 storedMessageByIDWithQuery。在线重建一次取回正文、线程头和附件存在性。
// 直接核对 attachments，历史内嵌图可能未置 has_attachments。
func (a *App) maildirMIMEMessage(ctx context.Context, id string) (maildirMIMEInput, error) {
	var msg maildirMIMEInput
	row := a.db.QueryRowContext(ctx, `SELECT `+storedMessageColumns+`,imap_uid,imap_modseq,COALESCE(reply_to,''),COALESCE(in_reply_to,''),COALESCE(msg_references,''),
 CASE WHEN EXISTS(SELECT 1 FROM attachments WHERE message_id=m.id) THEN 1 ELSE 0 END
 FROM messages m WHERE m.id=?`, id)
	err := scanStoredMessage(row, &msg.storedMessage, &msg.uid, &msg.modSeq, &msg.ReplyTo, &msg.InReplyTo, &msg.References, &msg.hasParts)
	if err != nil && !errors.Is(err, sql.ErrNoRows) && a.missingThreadingColumns(ctx) {
		// 仅旧库缺列时退回基础查询，仍需读取附件。
		msg = maildirMIMEInput{hasParts: 1}
		row = a.db.QueryRowContext(ctx, "SELECT "+storedMessageColumns+",imap_uid,imap_modseq FROM messages WHERE id=?", id)
		err = scanStoredMessage(row, &msg.storedMessage, &msg.uid, &msg.modSeq)
	}
	return msg, err
}

func (a *App) rebuildMaildirMIMELocked(ctx context.Context, messageID string, msg maildirMIMEInput, targetFolderID string) error {
	defer a.holdMaildirPaths()()
	state, base, folderName, err := a.maildirWriteState(ctx, messageID, targetFolderID)
	if err != nil {
		return err
	}
	return a.publishMaildirMIMELocked(ctx, messageID, msg, targetFolderID, state, base, folderName)
}

func (a *App) publishMaildirMIMELocked(ctx context.Context, messageID string, msg maildirMIMEInput, targetFolderID string, state maildirMessageState, base, folderName string) error {
	if !msg.matches(state) {
		return errMessageSourceChanged
	}
	// 复用锁内校验过归属的目标目录。移动重建时，密送头的可见性与原文落盘位置必须一致。
	raw, err := a.maildirMIMEBytes(ctx, messageID, msg, folderName)
	if err != nil {
		return err
	}
	return a.publishMaildirFileLocked(ctx, messageID, targetFolderID, state, base, folderName, raw, true, targetFolderID != "")
}

func (a *App) maildirMIMEBytes(ctx context.Context, messageID string, msg maildirMIMEInput, folderName string) ([]byte, error) {
	var attachments []AttachmentInput
	if msg.hasParts != 0 {
		var err error
		attachments, err = a.attachmentInputsForMessageRaw(ctx, messageID)
		if err != nil {
			return nil, err
		}
	}
	return buildStoredMIMEForFolder(msg.storedMessage, attachments, folderName)
}

func (a *App) missingThreadingColumns(ctx context.Context) bool {
	var columns int
	return a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('messages') WHERE name IN ('reply_to','in_reply_to','msg_references')`).Scan(&columns) == nil && columns < 3
}

// messageThreadingHeaders 读线程头与 Reply-To。单独查询、允许失败：公共的
// storedMessageByID 也会在原生备份里对冻结库执行（可能缺 .177 之前的列），
// 不能把这几列塞进那里的 SELECT。只有确认旧 schema 缺列时才返回空串，MIME
// 只是少几个头；其他查询错误必须上抛，避免静默丢掉线程头。
func (a *App) messageThreadingHeaders(ctx context.Context, messageID string) (replyTo, inReplyTo, references string, err error) {
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(reply_to,''),COALESCE(in_reply_to,''),COALESCE(msg_references,'') FROM messages WHERE id=?`, messageID).Scan(&replyTo, &inReplyTo, &references); err != nil {
		if !a.missingThreadingColumns(ctx) {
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
	defer a.holdMaildirPaths()()
	state, base, folderName, err := a.maildirWriteState(ctx, messageID, folderID)
	if err != nil {
		return err
	}
	return a.publishMaildirFileLocked(ctx, messageID, folderID, state, base, folderName, raw, replace, updateFolder, stableFilename...)
}

func (a *App) publishMaildirFileLocked(ctx context.Context, messageID, folderID string, state maildirMessageState, base, folderName string, raw []byte, replace, updateFolder bool, stableFilename ...string) error {
	if folderID == "" {
		folderID = state.FolderID
	}
	if state.MailboxID == "" || folderID == "" || base == "" {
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
	folderBase := maildirFolderPath(base, folderName)
	subdir := "cur"
	if strings.EqualFold(folderName, "Inbox") && !state.IsRead {
		subdir = "new"
	}
	var flags, extra string
	if folderID == state.FolderID && state.RawPath != "" {
		// Client flags and filename extensions belong to this folder's copy.
		_, _, flags, extra = splitMaildirName(filepath.Base(state.RawPath))
		if filepath.Base(filepath.Dir(state.RawPath)) == "cur" {
			subdir = "cur"
		}
	}
	if strings.EqualFold(folderName, "Drafts") {
		flags += "D"
	}
	if flags != "" || extra != "" {
		subdir = "cur"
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
	tmp, err := os.CreateTemp(filepath.Join(folderBase, "tmp"), "delivery-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	_, writeErr := tmp.Write(raw)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := applyMaildirOwnership(tmpPath); err != nil {
		// chown 在 NFS root-squash / userns 映射下经常失败；这里不能因此
		// 让建草稿和发信整体 500（tmp 删了、数据库行也回滚，用户什么都做不了）。
		a.log.Warn("failed to chown maildir tmp file", "path", tmpPath, "error", err)
	}
	// 不能覆盖已发布的文件，否则事务失败时会连原件一起清掉。
	destination := func(name string) string {
		if flags != "" || extra != "" {
			name += maildirFlagSeparator() + flags + extra
		}
		return maildirPathWithFlags(filepath.Join(folderBase, subdir, name), state.IsRead, state.IsStarred)
	}
	finalPath := destination(filename)
	err = renameMaildirNoReplace(tmpPath, finalPath)
	if errors.Is(err, os.ErrExist) && len(stableFilename) == 0 {
		// 低精度时钟下，两次连续保存草稿可能得到同一个文件名。
		finalPath = destination(filename + "." + filepath.Base(tmpPath))
		err = renameMaildirNoReplace(tmpPath, finalPath)
	}
	if err != nil {
		_ = os.Remove(tmpPath)
		if errors.Is(err, os.ErrExist) && filename == "local-"+messageID && !replace && !updateFolder {
			// 上次投递已发布，重建 MIME 的随机边界可能不同。复用旧文件，提交失败仍保留它。
			if err := a.checkPublishedDelivery(finalPath, state.MessageID); err != nil {
				return err
			}
			return a.commitMaildirPath(ctx, messageID, state, folderID, finalPath, false)
		}
		return err
	}
	// 从 rename 起覆盖所有失败出口，包括发放 UID / MODSEQ 失败。
	committed := false
	defer func() {
		if !committed && !sameMaildirPath(state.RawPath, finalPath) {
			if err := os.Remove(finalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				a.log.Warn("failed to remove uncommitted maildir file", "path", finalPath, "error", err)
			}
		}
	}()
	if err := a.commitMaildirPath(ctx, messageID, state, folderID, finalPath, updateFolder); err != nil {
		return err
	}
	committed = true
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

func (a *App) checkPublishedDelivery(path, headerID string) error {
	root := strings.TrimSpace(a.config().MaildirRoot)
	rel, ok, err := pathRelUnderRoot(root, path)
	if err != nil {
		return err
	}
	if !ok || headerID == "" {
		return os.ErrExist
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return os.ErrExist
	}
	f, err := os.OpenInRoot(root, rel)
	if err != nil {
		return err
	}
	defer f.Close()
	msg, err := netmail.ReadMessage(f)
	if err != nil {
		return err
	}
	if strings.TrimSpace(msg.Header.Get("Message-ID")) != headerID {
		return errors.New("published delivery has a different Message-ID")
	}
	return nil
}

// 用户发起的本地移动和删除可能长时间等待消息锁。在实际写入时复核邮箱归属
// 及启用状态。后台投递、排期清理和已完成远端操作的镜像回写各有自己的约束。
func execMaildirMutation(ctx context.Context, db dbExecutor, localAction bool, query string, args ...any) (sql.Result, error) {
	if user, _ := ctx.Value(userContextKey).(*User); localAction && user != nil {
		query += ` AND EXISTS(SELECT 1 FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id
 WHERE mb.id=messages.mailbox_id AND mb.user_id=? AND mb.status='active' AND d.status='active')`
		args = append(args, user.ID)
	}
	return db.ExecContext(ctx, query, args...)
}

// 改路径与发放 UID、推进源和目标文件夹 MODSEQ 同时提交。若原行已移动或消失，
// 返回错误让调用方恢复原文件名，避免数据库仍指向旧路径。
func (a *App) commitMaildirPath(ctx context.Context, id string, state maildirMessageState, folderID, path string, updateFolder bool) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 无文件邮件的标记变化不会改变 raw_path。文件名基于旧标记生成，
	// 若仍允许提交，下一轮同步会按文件名覆盖刚更新的已读或星标状态。
	expectedState := ` WHERE id=? AND mailbox_id=? AND COALESCE(folder_id,'')=? AND raw_path=?
 AND imap_uid=? AND imap_modseq=? AND is_read=? AND is_starred=?`
	// 同步器添加映射时不持有邮件锁。只有实际写回时仍未关联远端，才允许本地移动。
	if state.moveScope.localMessage {
		expectedState += " AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=messages.id)"
	}
	var result sql.Result
	now := a.now().UTC().Format(time.RFC3339Nano)
	uid := state.IMAPUID
	// 同一文件夹的无文件消息也会经由移动流程补写原文。已分配的 UID
	// 必须保留，只推进 MODSEQ，避免 IMAP 客户端把补写当作新邮件。
	if updateFolder && (state.FolderID != folderID || state.IMAPUID == 0) {
		if state.FolderID != "" && state.FolderID != folderID {
			if _, err := a.bumpFolderModSeqWithDB(ctx, tx, state.FolderID); err != nil {
				return err
			}
		}
		meta, errMeta := a.nextIMAPMetadata(ctx, tx, state.MailboxID, folderID)
		if errMeta != nil {
			return errMeta
		}
		uid = meta.UID
		if claim := state.moveScope.snooze; claim != nil {
			if err := claim.finish(ctx, tx, id, state, folderID, meta.UID, a.now()); err != nil {
				return err
			}
		}
		// 目标解析后也可能被绑定为镜像。与邮件映射一起在 UPDATE 时复核，
		// 防止普通本地邮件进入本地列表会隐藏的目录。
		target := " AND EXISTS(SELECT 1 FROM folders f WHERE f.id=? AND f.mailbox_id=?"
		if state.moveScope.localTarget {
			target += " AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states fs WHERE fs.local_folder_id=f.id)"
		}
		result, err = execMaildirMutation(ctx, tx, state.moveScope.localMessage, `UPDATE messages SET folder_id=?,raw_path=?,imap_uid=?,imap_modseq=?,updated_at=?`+expectedState+target+")",
			folderID, path, meta.UID, meta.ModSeq, now, id, state.MailboxID, state.FolderID, state.RawPath,
			state.IMAPUID, state.IMAPModSeq, boolInt(state.IsRead), boolInt(state.IsStarred), folderID, state.MailboxID)
	} else {
		modSeq, metaErr := a.bumpFolderModSeqWithDB(ctx, tx, state.FolderID)
		if metaErr != nil {
			return metaErr
		}
		result, err = execMaildirMutation(ctx, tx, state.moveScope.localMessage, `UPDATE messages SET raw_path=?,imap_modseq=?,updated_at=?`+expectedState,
			path, modSeq, now, id, state.MailboxID, state.FolderID, state.RawPath,
			state.IMAPUID, state.IMAPModSeq, boolInt(state.IsRead), boolInt(state.IsStarred))
	}
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		if state.moveScope.localMessage {
			return errMessageSourceChanged
		}
		return sql.ErrNoRows
	}
	if updateFolder && state.FolderID != folderID {
		if err := a.cancelSchedulesAfterMove(ctx, tx, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// 同一规则可以连续移动。只采用本次提交的 UID，避免解锁后重读到其他移动。
	if location := state.moveScope.location; location != nil {
		location.FolderID, location.IMAPUID = folderID, uid
	}
	return nil
}

// 移出草稿箱即取消待发送的整批快照。若只等到发送时检查，恢复草稿
// 会重新激活旧排期。仅对有关联的邮件检查目标文件夹，沿用发送时的判定。
func (a *App) cancelSchedulesAfterMove(ctx context.Context, tx *sql.Tx, id string) error {
	var cancel bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM scheduled_sends s JOIN messages m ON m.id=s.draft_id JOIN folders f ON f.id=m.folder_id
 WHERE s.draft_id=? AND lower(COALESCE(f.role,''))<>'drafts' AND lower(f.name)<>'drafts')`, id).Scan(&cancel); err != nil {
		return err
	}
	if !cancel {
		return nil
	}
	return a.cancelDraftSchedules(ctx, tx, id, "草稿已删除或移出草稿箱，定时发送已取消")
}

// 无原子禁止覆盖改名支持时，用 Maildir 同文件系统内的硬链接占用目标名。
func linkAndRemoveMaildirFile(from, to string) error {
	if err := os.Link(from, to); err != nil {
		return err
	}
	if err := os.Remove(from); err != nil {
		return errors.Join(err, os.Remove(to))
	}
	return nil
}

var errMessageSourceChanged = errors.New("邮件所在文件夹已变化，请刷新后重试")

func (a *App) moveMessageMaildir(ctx context.Context, messageID, targetFolderID string) error {
	return a.moveMessageMaildirFrom(ctx, messageID, targetFolderID, nil)
}

// 复核选中时的来源，避免覆盖并发移动。后台直接按 ID 移动时没有选中快照。
func (a *App) moveMessageMaildirFrom(ctx context.Context, messageID, targetFolderID string, selected *MailMessage) error {
	return a.moveMessageMaildirChecked(ctx, messageID, targetFolderID, selected, maildirMoveScope{})
}

func (a *App) moveMessageMaildirChecked(ctx context.Context, messageID, targetFolderID string, selected *MailMessage, scope maildirMoveScope) error {
	defer a.lockMaildirMessage(messageID)()
	return a.moveMessageMaildirLocked(ctx, messageID, targetFolderID, selected, scope)
}

func (a *App) moveMessageMaildirLocked(ctx context.Context, messageID, targetFolderID string, selected *MailMessage, scope maildirMoveScope) error {
	defer a.holdMaildirPaths()()
	state, base, folderName, err := a.maildirWriteState(ctx, messageID, targetFolderID)
	if err != nil {
		return err
	}
	if selected != nil && (state.MailboxID != selected.MailboxID || state.FolderID != selected.FolderID) {
		return errMessageSourceChanged
	}
	if scope.location != nil && !scope.location.matches(state) {
		return errMessageSourceChanged
	}
	// commitMaildirPath also compares the locked snapshot's is_read at write time.
	if scope.requireRead && !state.IsRead {
		return errMessageSourceChanged
	}
	// 移出后再移回会重新分配 UID。普通标记变化只推进 MODSEQ，仍可沿用
	// 锁内的最新标记移动。无版本的内部调用由各自的写入条件复核。
	if scope.localMessage && selected != nil && (selected.IMAPUID != 0 || selected.IMAPModSeq != 0) && state.IMAPUID != selected.IMAPUID {
		return errMessageSourceChanged
	}
	// 从列表删除草稿也会走移动流程。等待消息锁期间的保存会改变版本，
	// 移出草稿箱会让新版本的定时发送失效，必须与直接删除草稿一样复核。
	if selected != nil && strings.EqualFold(selected.Folder, "Drafts") &&
		(state.IMAPUID != selected.IMAPUID || state.IMAPModSeq != selected.IMAPModSeq) {
		return errMessageSourceChanged
	}
	if state.MailboxID == "" || targetFolderID == "" {
		return sql.ErrNoRows
	}
	state.moveScope = scope
	databaseOnly := base == ""
	if state.FolderID == targetFolderID && (databaseOnly || state.RawPath != "") {
		return nil
	}
	if databaseOnly {
		return a.commitMaildirPath(ctx, messageID, state, targetFolderID, state.RawPath, true)
	}
	// 重建时沿用锁内读到的来源和映射约束，不重新取一份状态覆盖它们。
	rebuild := func() error {
		msg, err := a.maildirMIMEMessage(ctx, messageID)
		if err != nil {
			return err
		}
		return a.publishMaildirMIMELocked(ctx, messageID, msg, targetFolderID, state, base, folderName)
	}
	if state.RawPath == "" {
		return rebuild()
	}
	ok, err := a.pathIsUnderMaildirRoot(state.RawPath)
	if err != nil {
		return err
	}
	if !ok {
		return rebuild()
	}
	if _, err := os.Stat(state.RawPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rebuild()
		}
		return err
	}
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
	targetPath, err = a.maildirPathWithMovedKeywords(ctx, state.RawPath, targetPath)
	if err != nil {
		return err
	}
	moved := false
	if filepath.Clean(targetPath) != filepath.Clean(state.RawPath) {
		// 同上：rename 前先推 updated_at，避免 cleanup 在 raw_path 更新前介入。
		result, err := execMaildirMutation(ctx, a.db, scope.localMessage, `UPDATE messages SET updated_at=? WHERE id=?`, a.now().UTC().Format(time.RFC3339Nano), messageID)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return errMessageSourceChanged
		}
		if err := renameMaildirNoReplace(state.RawPath, targetPath); err != nil {
			return err
		}
		moved = true
		// 文件已经 rename 到新文件夹；后面任何一步失败都必须搬回去，
		// 否则库里的 raw_path 仍指旧路径，cleanup 会把整封邮件连附件删掉。
		defer func() {
			if moved {
				if renameErr := renameMaildirNoReplace(targetPath, state.RawPath); renameErr != nil {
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
	if err := a.commitMaildirPath(ctx, messageID, state, targetFolderID, targetPath, true); err != nil {
		return err
	}
	moved = false
	return nil
}

func (a *App) writeMessageToNewMaildirFolder(ctx context.Context, messageID, folderID string) error {
	defer a.lockMaildirMessage(messageID)()
	msg, err := a.maildirMIMEMessage(ctx, messageID)
	if err != nil {
		return err
	}
	return a.rebuildMaildirMIMELocked(ctx, messageID, msg, folderID)
}

// 永久删除和移动、改标记共用消息锁。远端操作可能耗时，锁内必须核对
// 选中时的文件夹，避免把此时已恢复到收件箱的邮件彻底删除。
func (a *App) permanentlyDeleteMessage(ctx context.Context, msg *MailMessage) error {
	return a.deleteMessageVersion(ctx, msg, nil, nil)
}

// A sync can replace or add UIDs in the same account while EXPUNGE is in
// flight. Only tombstone the exact set selected before contacting the server.
// Read and starred flags are independent of the remote identity.
func verifyDeleteMappings(ctx context.Context, tx *sql.Tx, id string, expected []externalIMAPRemoteMapping) error {
	type key struct {
		account, folder string
		validity, uid   uint32
	}
	selected := make(map[key]bool, len(expected))
	for _, m := range expected {
		if m.AccountID == "" || m.AccountID != expected[0].AccountID {
			return errExternalMessageAmbiguousAccount
		}
		selected[key{m.AccountID, m.RemoteFolder, m.UIDValidity, m.UID}] = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT account_id,remote_folder,uid_validity,uid FROM external_imap_messages WHERE local_message_id=?`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	var account string
	changed := false
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.account, &k.folder, &k.validity, &k.uid); err != nil {
			return err
		}
		if account != "" && account != k.account {
			return errExternalMessageAmbiguousAccount
		}
		account = k.account
		if !selected[k] {
			changed = true
		}
		delete(selected, k)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if changed || len(selected) != 0 {
		return errMessageSourceChanged
	}
	return nil
}

// 发送完成后只允许删除任务领取时的版本，且不能取消同批其他收件人的排期。
func (a *App) deleteMessageVersion(ctx context.Context, msg *MailMessage, sent *scheduledSendClaim, expected []externalIMAPRemoteMapping) error {
	sentDraft := sent != nil
	defer a.lockMaildirMessage(msg.ID)()
	defer a.holdMaildirPaths()()
	state, err := a.maildirMessageState(ctx, msg.ID)
	if sentDraft && errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if sentDraft && (state.MailboxID != msg.MailboxID || state.FolderID != msg.FolderID || state.IMAPModSeq != msg.IMAPModSeq) {
		return nil
	}
	if state.MailboxID != msg.MailboxID || state.FolderID != msg.FolderID || state.FolderID == "" {
		return errMessageSourceChanged
	}
	// 本地永久删除必须沿用选中时的版本。批次回滚后逐封重试也不能
	// 改用锁内的新版本，否则会误删等待期间已更新或移出又移回的邮件。
	checkVersion := strings.EqualFold(msg.Folder, "Drafts") || (len(expected) == 0 && msg.IMAPModSeq > 0)
	if !sentDraft && checkVersion && (state.IMAPUID != msg.IMAPUID || state.IMAPModSeq != msg.IMAPModSeq) {
		return errMessageSourceChanged
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !sentDraft {
		if err := a.cancelDraftSchedules(ctx, tx, msg.ID, "草稿已删除，定时发送已取消"); err != nil {
			return err
		}
	}
	if err := verifyDeleteMappings(ctx, tx, msg.ID, expected); err != nil {
		return err
	}
	if err := a.tombstoneMessageMappings(ctx, tx, msg.ID); err != nil {
		return err
	}
	deleteSQL := `DELETE FROM messages WHERE id=? AND mailbox_id=? AND folder_id=? AND raw_path=? AND imap_uid=? AND imap_modseq=?`
	args := []any{msg.ID, msg.MailboxID, msg.FolderID, state.RawPath, state.IMAPUID, state.IMAPModSeq}
	if sentDraft {
		// 其他批次即使首行已结束，也可能仍有收件人通过首行关联草稿。
		// 只放行本批未直接绑定草稿的收件人，避免外键置空后其他批次无法编辑或取消。
		deleteSQL += ` AND NOT EXISTS (
			SELECT 1 FROM scheduled_sends head WHERE head.draft_id=messages.id AND (
				head.status IN ('pending','sending') OR (
					head.batch_id<>'' AND (head.user_id,head.mailbox_id,head.batch_id)<>(?,?,?) AND EXISTS (
						SELECT 1 FROM scheduled_sends sibling WHERE sibling.user_id=head.user_id
						AND sibling.mailbox_id=head.mailbox_id AND sibling.batch_id=head.batch_id
						AND sibling.draft_id IS NULL AND sibling.status IN ('pending','sending')
					)
				)
			))`
		args = append(args, sent.userID, msg.MailboxID, sent.batchID)
	}
	res, err := execMaildirMutation(ctx, tx, !sentDraft && len(expected) == 0, deleteSQL, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 && sentDraft {
		// 未删除时回滚，保留现有草稿及附件。
		return nil
	} else if n != 1 {
		return sql.ErrNoRows
	}
	if _, err := a.bumpFolderModSeqWithDB(ctx, tx, msg.FolderID); err != nil {
		return err
	}

	// 先把原文改成扫描器跳过的隐藏文件。改名失败可回滚数据库，提交失败
	// 则恢复原文件名。附件目录只在事务成功后清理。
	staged, err := a.stageMaildirDeletion(state.RawPath)
	if err != nil {
		return fmt.Errorf("failed to stage maildir deletion: %w", err)
	}
	if err := tx.Commit(); err != nil {
		if staged != "" {
			if restoreErr := renameMaildirNoReplace(staged, state.RawPath); restoreErr != nil {
				return errors.Join(err, fmt.Errorf("restore maildir file: %w", restoreErr))
			}
		}
		return err
	}
	if staged != "" {
		if err := os.Remove(staged); err != nil && !errors.Is(err, os.ErrNotExist) {
			a.log.Warn("failed to remove staged maildir file", "path", staged, "error", err)
		}
	}
	a.deleteMessageFiles(context.WithoutCancel(ctx), msg.ID)
	return nil
}

func (a *App) stageMaildirDeletion(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	if ok, err := a.pathIsUnderMaildirRoot(path); err != nil {
		return "", err
	} else if !ok {
		return "", errors.New("maildir path outside root")
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("expected regular maildir file")
	}
	staged := filepath.Join(filepath.Dir(path), "."+newID("deleted"))
	if err := renameMaildirNoReplace(path, staged); err != nil {
		return "", err
	}
	return staged, nil
}

func (a *App) insertMessageMappingTombstones(ctx context.Context, tx *sql.Tx, id string) error {
	query := `INSERT INTO external_imap_deleted_messages(account_id,remote_folder,uid_validity,uid,created_at)
  SELECT account_id,remote_folder,uid_validity,uid,? FROM external_imap_messages WHERE local_message_id=?`
	if a.config().DBDriver == databaseDriverMySQL {
		// Preserve the original timestamp without suppressing other write errors.
		query += " ON DUPLICATE KEY UPDATE created_at=external_imap_deleted_messages.created_at"
	} else {
		query += " ON CONFLICT(account_id,remote_folder,uid_validity,uid) DO NOTHING"
	}
	_, err := tx.ExecContext(ctx, query, a.now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func (a *App) tombstoneMessageMappings(ctx context.Context, tx *sql.Tx, id string) error {
	if err := a.insertMessageMappingTombstones(ctx, tx, id); err != nil {
		return err
	}
	// 同一 UID 重试时墓碑可能已经存在，不能只核对 INSERT 影响行数。
	// 仅摘掉已留下墓碑的映射，任一步被跳过都要回滚整笔删除。
	if _, err := tx.ExecContext(ctx, `DELETE FROM external_imap_messages WHERE local_message_id=?
 AND EXISTS (SELECT 1 FROM external_imap_deleted_messages d
  WHERE d.account_id=external_imap_messages.account_id AND d.remote_folder=external_imap_messages.remote_folder
   AND d.uid_validity=external_imap_messages.uid_validity AND d.uid=external_imap_messages.uid)`, id); err != nil {
		return err
	}
	var remaining bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM external_imap_messages WHERE local_message_id=?)`, id).Scan(&remaining); err != nil {
		return err
	}
	if remaining {
		return errors.New("external message mappings remain after tombstoning")
	}
	return nil
}

// 单封操作与批量操作一样，在等待消息锁后和写回时复核邮箱归属。
// 显式标记支持导入件，本地详情自动已读只适用于仍未映射的邮件。
func (a *App) setUserMessageFlag(ctx context.Context, userID string, msg *MailMessage, action string, value *bool) (bool, error) {
	scope := flagWriteScope{where: "m.mailbox_id=? AND " + activeFlagOwner, args: []any{msg.MailboxID, userID}}
	if action == "open" || msg.ExternalAccountID == "" {
		scope.where += " AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)"
	} else {
		scope.where += " AND " + flagAccountSQL + "=?"
		scope.args = append(scope.args, msg.ExternalAccountID)
	}
	defer a.lockMaildirMessage(msg.ID)()
	defer a.holdMaildirPaths()()
	query, args := scope.guard(`SELECT `+maildirStateColumns+` FROM messages m WHERE m.id=?`, []any{msg.ID})
	state, err := scanMaildirState(a.db.QueryRowContext(ctx, query, args...))
	if err != nil {
		return false, err
	}
	switch action {
	case "open", "read":
		read := value == nil || *value
		return read, a.persistScopedFlagsLocked(ctx, msg.ID, state, read, state.IsStarred, &scope)
	case "starred":
		// 未指定值时对锁内最新状态取反，避免两次并发切换只生效一次。
		starred := !state.IsStarred
		if value != nil {
			starred = *value
		}
		return starred, a.persistScopedFlagsLocked(ctx, msg.ID, state, state.IsRead, starred, &scope)
	default:
		return false, errors.New("unknown message flag")
	}
}

func (a *App) updateMessageMaildirFlags(ctx context.Context, messageID string, read, starred *bool) error {
	return a.updateMessageMaildirFlagsFrom(ctx, messageID, read, starred, nil)
}

func (a *App) updateMessageMaildirFlagsFrom(ctx context.Context, messageID string, read, starred *bool, location *maildirLocation) error {
	defer a.lockMaildirMessage(messageID)()
	defer a.holdMaildirPaths()()
	state, err := a.maildirMessageState(ctx, messageID)
	if err != nil {
		return err
	}
	if location != nil && !location.matches(state) {
		return errMessageSourceChanged
	}
	newRead, newStarred := state.IsRead, state.IsStarred
	if read != nil {
		newRead = *read
	}
	if starred != nil {
		newStarred = *starred
	}
	return a.persistMaildirFlagsLocked(ctx, messageID, state, newRead, newStarred)
}

var errMaildirFlagFile = errors.New("cannot update maildir flag file")

// 在同一把消息锁内根据最新状态改名，并一次提交路径、标记和 MODSEQ。
func (a *App) persistMaildirFlagsLocked(ctx context.Context, id string, state maildirMessageState, read, starred bool) error {
	return a.persistScopedFlagsLocked(ctx, id, state, read, starred, nil)
}

var errReadAllScopeChanged = errors.New("message no longer matches read-all filters")

func (a *App) persistScopedFlagsLocked(ctx context.Context, id string, state maildirMessageState, read, starred bool, scope *flagWriteScope) error {
	target := state.RawPath
	if state.RawPath != "" && strings.TrimSpace(a.config().MaildirRoot) != "" {
		target = maildirPathWithFlags(state.RawPath, read, starred)
		for _, path := range []string{state.RawPath, target} {
			if ok, err := a.pathIsUnderMaildirRoot(path); err != nil {
				return fmt.Errorf("%w: %w", errMaildirFlagFile, err)
			} else if !ok {
				return fmt.Errorf("%w: path outside root", errMaildirFlagFile)
			}
		}
		if target != state.RawPath {
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return fmt.Errorf("%w: %w", errMaildirFlagFile, err)
			}
			if err := renameMaildirNoReplace(state.RawPath, target); err != nil {
				return fmt.Errorf("%w: %w", errMaildirFlagFile, err)
			}
		}
	}
	moved := target != state.RawPath
	// 在消息锁内复核路径和标记。重复请求不写库、不推进 MODSEQ，调用方仍会同步远端。
	if !moved && read == state.IsRead && starred == state.IsStarred {
		return nil
	}
	if moved {
		defer func() {
			if moved {
				if err := renameMaildirNoReplace(target, state.RawPath); err != nil {
					a.log.Error("failed to roll back maildir flag rename", "from", target, "to", state.RawPath, "error", err)
				}
			}
		}()
		if err := applyMaildirOwnership(target); err != nil {
			a.log.Warn("failed to chown maildir file after flag change", "path", target, "error", err)
		}
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	modSeq, err := a.bumpFolderModSeqWithDB(ctx, tx, state.FolderID)
	if err != nil {
		return err
	}
	query, args := scope.guard(`UPDATE messages AS m SET raw_path=?,is_read=?,is_starred=?,imap_modseq=CASE WHEN ?>0 THEN ? ELSE imap_modseq END,updated_at=?
  WHERE id=? AND COALESCE(mailbox_id,'')=? AND COALESCE(folder_id,'')=? AND raw_path=? AND is_read=? AND is_starred=?
  AND imap_uid=? AND imap_modseq=?`,
		[]any{target, boolInt(read), boolInt(starred), modSeq, modSeq, a.now().UTC().Format(time.RFC3339Nano), id, state.MailboxID, state.FolderID, state.RawPath, boolInt(state.IsRead), boolInt(state.IsStarred), state.IMAPUID, state.IMAPModSeq})
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		// 条件已失效时跳过并回滚改名和 MODSEQ。仍匹配却未更新则保留写入错误。
		if scope != nil {
			var matches bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM messages m WHERE m.id=? AND m.imap_uid=? AND m.imap_modseq=? AND ("+scope.where+"))", append([]any{id, state.IMAPUID, state.IMAPModSeq}, scope.args...)...).Scan(&matches); err != nil {
				return err
			}
			if !matches {
				return errReadAllScopeChanged
			}
		}
		return sql.ErrNoRows
	}
	if err := tx.Commit(); err != nil {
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
		written, err := a.backfillMaildirMessage(ctx, id)
		if err != nil {
			// 一条写不出去（附件丢失、磁盘满、权限）就跳过它继续处理后面的，
			// 否则这一行永远排在最前面，整条补写队列原地卡死。
			a.log.Warn("failed to backfill maildir message", "message", id, "error", err)
			failures = append(failures, fmt.Sprintf("backfill %s: %v", id, err))
			// 把失败行推到队尾并退避 10 分钟：既不会饿死后面的邮件，
			// 也不会让一条永久坏行每 5 秒重试一次刷日志/占连接。
			_, _ = a.db.ExecContext(ctx, `UPDATE messages SET updated_at=? WHERE id=? AND raw_path=''`, a.now().UTC().Add(10*time.Minute).Format(time.RFC3339Nano), id)
			continue
		}
		if written {
			count++
		}
	}
	return count, failures, nil
}

// 移出再移回会更换 UID，标记变化只更新 MODSEQ。
type maildirLocation struct {
	MailboxID string
	FolderID  string
	IMAPUID   int64
}

func (l maildirLocation) matches(s maildirMessageState) bool {
	return l.MailboxID == s.MailboxID && l.FolderID == s.FolderID && l.IMAPUID == s.IMAPUID
}

// 移动目标和来源分别复核。软删除使用系统 Trash，旧库可能已把它同时绑定为镜像。
type maildirMoveScope struct {
	location     *maildirLocation
	localMessage bool
	localTarget  bool
	requireRead  bool
	snooze       *snoozeMove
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
	moveScope  maildirMoveScope
}

const maildirStateColumns = `COALESCE(m.mailbox_id,''),COALESCE(m.folder_id,''),m.message_id,m.raw_path,m.is_read,m.is_starred,m.imap_uid,m.imap_modseq`

func scanMaildirState(row *sql.Row, extra ...any) (maildirMessageState, error) {
	var state maildirMessageState
	var read, starred int
	dest := []any{&state.MailboxID, &state.FolderID, &state.MessageID, &state.RawPath, &read, &starred, &state.IMAPUID, &state.IMAPModSeq}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return maildirMessageState{}, err
	}
	state.IsRead, state.IsStarred = intBool(read), intBool(starred)
	return state, nil
}

func (a *App) maildirMessageState(ctx context.Context, id string) (maildirMessageState, error) {
	return scanMaildirState(a.db.QueryRowContext(ctx, `SELECT `+maildirStateColumns+` FROM messages m WHERE m.id=?`, id))
}

// 写入与移动均在消息锁内一次读取状态和目标目录。空目标沿用当前文件夹，
// 显式目标必须属于同一邮箱。提交时仍按原始标记、路径、UID 和 MODSEQ 复核。
func (a *App) maildirWriteState(ctx context.Context, id, targetFolderID string) (state maildirMessageState, base, folderName string, err error) {
	root := strings.TrimSpace(a.config().MaildirRoot)
	if root == "" {
		state, err = a.maildirMessageState(ctx, id)
		return state, "", "", err
	}
	var domain, localPart string
	row := a.db.QueryRowContext(ctx, `SELECT `+maildirStateColumns+`,COALESCE(d.name,''),COALESCE(mb.local_part,''),COALESCE(f.name,'')
 FROM messages m LEFT JOIN mailboxes mb ON mb.id=m.mailbox_id
 LEFT JOIN domains d ON d.id=mb.domain_id
 LEFT JOIN folders f ON f.mailbox_id=m.mailbox_id AND f.id=COALESCE(NULLIF(?,''),m.folder_id)
 WHERE m.id=?`, targetFolderID, id)
	state, err = scanMaildirState(row, &domain, &localPart, &folderName)
	if err != nil {
		return state, "", "", err
	}
	if state.MailboxID == "" || (state.FolderID == "" && targetFolderID == "") {
		return state, "", "", nil
	}
	if domain == "" || localPart == "" || folderName == "" {
		return state, "", "", sql.ErrNoRows
	}
	return state, filepath.Join(root, domain, localPart, "Maildir"), folderName, nil
}

func (a *App) storedMessageByID(ctx context.Context, id string) (storedMessage, error) {
	return storedMessageByIDWithQuery(ctx, a.db, id)
}

const storedMessageColumns = `COALESCE(mailbox_id,''),COALESCE(folder_id,''),recipient_addr,message_uid,message_id,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,sent_at,received_at,snippet,body_text,body_html,is_read,is_starred,raw_path`

func storedMessageByIDWithQuery(ctx context.Context, db dbQueryer, id string) (storedMessage, error) {
	row := db.QueryRowContext(ctx, `SELECT `+storedMessageColumns+` FROM messages WHERE id=?`, id)
	var msg storedMessage
	err := scanStoredMessage(row, &msg)
	return msg, err
}

func scanStoredMessage(row *sql.Row, msg *storedMessage, extra ...any) error {
	var toJSON, ccJSON, bccJSON, sent, received string
	var read, starred int
	dest := []any{&msg.MailboxID, &msg.FolderID, &msg.RecipientAddr, &msg.MessageUID, &msg.MessageID, &msg.Subject, &msg.From, &msg.FromName, &toJSON, &ccJSON, &bccJSON, &sent, &received, &msg.Snippet, &msg.BodyText, &msg.BodyHTML, &read, &starred, &msg.RawPath}
	err := row.Scan(append(dest, extra...)...)
	if err != nil {
		return err
	}
	msg.To = jsonDecodeSlice(toJSON)
	msg.CC = jsonDecodeSlice(ccJSON)
	msg.BCC = jsonDecodeSlice(bccJSON)
	msg.SentAt = parseTime(sent)
	msg.ReceivedAt = parseTime(received)
	msg.IsRead = intBool(read)
	msg.IsStarred = intBool(starred)
	return nil
}

func (a *App) attachmentInputsForMessage(ctx context.Context, messageID string) ([]AttachmentInput, error) {
	return a.readMessageAttachments(ctx, messageID, false)
}

// 在进程内直接拼装 MIME 时跳过 base64 编码和解码。
func (a *App) attachmentInputsForMessageRaw(ctx context.Context, messageID string) ([]AttachmentInput, error) {
	return a.readMessageAttachments(ctx, messageID, true)
}

// 转发和 Maildir 重建必须使用相同的附件元数据，尤其是正文引用的 Content-ID。
func (a *App) readMessageAttachments(ctx context.Context, messageID string, raw bool) ([]AttachmentInput, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT filename,content_type,storage_path,COALESCE(content_id,''),size_bytes FROM attachments WHERE message_id=? ORDER BY filename`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttachmentInput
	type attachmentFile struct {
		path string
		size int64
	}
	var files []attachmentFile
	for rows.Next() {
		var input AttachmentInput
		var stored attachmentFile
		if err := rows.Scan(&input.Filename, &input.ContentType, &stored.path, &input.ContentID, &stored.size); err != nil {
			return nil, err
		}
		out = append(out, input)
		files = append(files, stored)
	}
	// 先耗尽游标释放数据库连接，再执行文件读取和编码。
	if err := rows.Err(); err != nil {
		return nil, err
	}
	root := filepath.Join(a.config().DataDir, "attachments")
	for i, stored := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file, info, err := openRegularMailFile(root, stored.path)
		if err != nil {
			return nil, err
		}
		// A file may already have changed before it was opened. Rebuilding MIME
		// must not replace an intact original with incomplete attachment data.
		if info.Size() != stored.size {
			file.Close()
			return nil, fmt.Errorf("attachment size mismatch: expected %d bytes, got %d", stored.size, info.Size())
		}
		// Keep the recorded size as the limit and also detect changes while reading.
		data, err := readMaildirRawBytes(file, stored.size, stored.size)
		file.Close()
		if err != nil {
			return nil, err
		}
		if int64(len(data)) != stored.size {
			return nil, io.ErrUnexpectedEOF
		}
		if raw {
			out[i].decodedContent, out[i].contentDecoded = data, true
		} else {
			out[i].ContentBase64 = base64.StdEncoding.EncodeToString(data)
		}
	}
	return out, nil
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
// the no-replace rename in writeRawMessageToMaildirFolder.
func maildirFilename(messageID, headerMessageID string) string {
	base := strings.TrimSpace(headerMessageID)
	if base == "" {
		base = messageID
	}
	return fmt.Sprintf("%d.%s.%s", time.Now().UnixNano(), safeMaildirName(messageID), safeMaildirName(base))
}

// sameMaildirPath compares directory entries, not just file contents or inodes.
// A Maildir root can be configured with a relative or absolute spelling. Two
// different names may be independent deliveries even when they are hard links.
//
// Comparison is case-insensitive on Windows and macOS, whose filesystems are by default
// too: a case-only difference there is the same file, and treating it as a different one
// would delete what was just written.
func sameMaildirPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	a, err := filepath.Abs(a)
	if err != nil {
		return false
	}
	b, err = filepath.Abs(b)
	if err != nil {
		return false
	}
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
	base, sep, flags, extra := splitMaildirName(name)
	if sep == "" {
		sep = maildirFlagSeparator()
	}
	// 只管理 Seen 和 Flagged。保留其它客户端的关键字，按 Maildir 约定排序。
	kept := make([]rune, 0, len(flags)+2)
	for _, flag := range flags {
		if flag != 'S' && flag != 'F' {
			kept = append(kept, flag)
		}
	}
	if read {
		kept = append(kept, 'S')
	}
	if starred {
		kept = append(kept, 'F')
	}
	slices.Sort(kept)
	// cur/ 里的文件必须带信息段，哪怕标志位是空的。
	if len(kept) > 0 || extra != "" || filepath.Base(dir) == "cur" {
		base += sep + string(slices.Compact(kept)) + extra
	}
	return filepath.Join(dir, base)
}

// 迁移来的文件可能沿用另一平台的分隔符。逗号后的扩展字段不属于标志集合。
func splitMaildirName(name string) (base, sep, flags, extra string) {
	i := max(strings.LastIndex(name, ":2,"), strings.LastIndex(name, "!2,"))
	if i < 0 {
		return name, "", "", ""
	}
	info := name[i+3:]
	flags, _, _ = strings.Cut(info, ",")
	return name[:i], name[i : i+3], flags, info[len(flags):]
}

func maildirFlagSeparator() string {
	if runtime.GOOS == "windows" {
		return "!2,"
	}
	return ":2,"
}

// 只允许清理目录和 Maildir 根上的元数据。cur/new/tmp 内的文件名由投递方
// 决定，哪怕叫 dovecot-uidlist 也可能是一封尚未入库的邮件。
func emptyMaildirEntries(dir string) ([]string, bool) {
	var entries []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			if !d.IsDir() {
				return errors.New("expected maildir directory")
			}
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		switch d.Name() {
		case "cur", "new", "tmp":
			if !d.IsDir() {
				return errors.New("expected maildir subdirectory")
			}
			// 任意新增文件都会使目录删除失败，不能递归删除它。
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			_, readErr := f.Readdirnames(1)
			f.Close()
			if !errors.Is(readErr, io.EOF) {
				return errors.New("maildir is not empty")
			}
			entries = append(entries, rel)
			return filepath.SkipDir
		}
		if !d.IsDir() && (!d.Type().IsRegular() || !(strings.HasPrefix(d.Name(), "dovecot") || d.Name() == "maildirfolder")) {
			return errors.New("maildir contains data")
		}
		entries = append(entries, rel)
		return nil
	})
	return entries, err == nil || (errors.Is(err, os.ErrNotExist) && len(entries) == 0)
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
	base := filepath.Join(root, mb.Domain, mb.LocalPart, "Maildir")
	a.removeEmptyMaildirDir(base, maildirFolderPath(base, folderName))
}

// 普通文件夹和外部镜像共用同一套判空和清理逻辑。只有目标目录已移除或不存在，
// 调用方才可以继续尝试移除空的上级目录。
func (a *App) removeEmptyMaildirDir(base, folderBase string) bool {
	if ok, err := pathIsUnderRoot(base, folderBase); err != nil || !ok {
		return false
	}
	if ok, err := a.pathIsUnderMaildirRoot(folderBase); err != nil || !ok {
		return false
	}
	entries, empty := emptyMaildirEntries(folderBase)
	if !empty {
		return false
	}
	dir, err := os.OpenRoot(folderBase)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	// 自底向上只尝试移除检查过的条目。检查后到达的投递和嵌套文件夹必须保留。
	for _, rel := range slices.Backward(entries) {
		if err := dir.Remove(rel); err != nil && !errors.Is(err, os.ErrNotExist) {
			dir.Close()
			return false
		}
	}
	dir.Close()
	parent, err := os.OpenRoot(filepath.Dir(folderBase))
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	defer parent.Close()
	if err := parent.Remove(filepath.Base(folderBase)); err != nil && !errors.Is(err, os.ErrNotExist) {
		a.log.Warn("failed to remove maildir folder after delete", "folder", folderBase, "error", err)
		return false
	}
	return true
}
