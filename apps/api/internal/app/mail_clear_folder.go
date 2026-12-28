package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"strings"
)

// clearFolderBatchSize 每轮处理的邮件上限：每封都要动 maildir 文件（必要时删远端），
// 一次请求塞几千封会拖死 HTTP；前端按 remaining 续调，跟「全部已读」一致。
const clearFolderBatchSize = 200

func (a *App) handleClearMailFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MailboxID         mailActionScopeValue  `json:"mailboxId"`
		FolderID          mailActionScopeValue  `json:"folderId"`
		ExternalAccountID mailActionScopeValue  `json:"externalAccountId"`
		RemoteFolder      mailActionScopeValue  `json:"remoteFolder"`
		Limit             mailActionField[int]  `json:"limit"`
		Preview           mailActionField[bool] `json:"preview"`
	}
	req.Limit.value = clearFolderBatchSize
	if err := decodeMailAction(r, &req); err != nil || req.Limit.value < 1 {
		badRequest(w, errors.New("invalid clear-folder request"))
		return
	}
	// 本地目录和远端目录二选一。缺少外部账号时不能丢掉远端限制，退回本地清空。
	externalID, remoteFolder := string(req.ExternalAccountID), string(req.RemoteFolder)
	if (externalID == "") != (remoteFolder == "") || (externalID != "" && req.FolderID != "") {
		badRequest(w, errors.New("invalid clear-folder scope"))
		return
	}
	if req.Preview.value && !userHasPermission(currentUser(r), PermissionMailRead) {
		respondError(w, http.StatusForbidden, "permission required")
		return
	}
	mb, err := a.mailboxForCurrentUserWithID(r, string(req.MailboxID))
	if err != nil {
		respondMailScopeLookupError(w, "mailbox", err)
		return
	}
	ctx := withExternalIMAPFolderSnapshotCache(r.Context())
	var folder *MailFolder
	respondEmpty := func() {
		if req.Preview.value {
			respondClearFolderPreview(w, 0, 0, 0)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": 0, "remaining": 0})
	}
	if externalID != "" {
		if !a.config().ExternalIMAPEnabled {
			respondError(w, http.StatusBadRequest, "外部邮箱功能未启用")
			return
		}
		account, err := a.externalIMAPAccountByID(ctx, externalID)
		if err != nil {
			respondMailScopeLookupError(w, "external account", err)
			return
		}
		if account.UserID != currentUser(r).ID || account.MailboxID != mb.ID {
			respondError(w, http.StatusNotFound, "external account not found")
			return
		}
		role := ""
		if folders, _, ok := a.externalIMAPFolderSnapshot(ctx, account.ID); ok {
			for _, item := range folders {
				if item.Name == remoteFolder {
					role = strings.ToLower(strings.TrimSpace(item.Role))
					break
				}
			}
		}
		isTrash := role == "trash" || (role == "" && externalIMAPTrashNameMatch(remoteFolder))
		isSpam := role == "spam" || role == "junk" || (role == "" && normalizeExternalIMAPFolderName(externalIMAPFolderDisplayName(remoteFolder)) == "Spam")
		if !isTrash && !isSpam {
			respondError(w, http.StatusBadRequest, "只能清空回收站或垃圾邮件文件夹")
			return
		}
		if isTrash {
			role = "trash"
		} else {
			role = "spam"
		}
		// A missing mirror must never select a different folder with the same role.
		var localFolderID string
		err = a.db.QueryRowContext(ctx, `SELECT local_folder_id FROM external_imap_folder_states WHERE account_id=? AND remote_folder=?`, account.ID, remoteFolder).Scan(&localFolderID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusInternalServerError, "failed to resolve external folder")
			return
		}
		if localFolderID == "" {
			respondEmpty()
			return
		}
		folder, err = a.folderByID(ctx, localFolderID, mb.ID)
		if errors.Is(err, sql.ErrNoRows) {
			respondEmpty()
			return
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load external folder")
			return
		}
		if role == "trash" {
			folder.Role = "trash"
		} else {
			folder.Role = "spam"
		}
	} else {
		folderID := string(req.FolderID)
		if folderID == "" {
			badRequest(w, errors.New("folder id is required"))
			return
		}
		folder, err = a.folderByID(ctx, folderID, mb.ID)
		if err != nil {
			respondMailScopeLookupError(w, "folder", err)
			return
		}
		if !clearableFolder(folder) {
			respondError(w, http.StatusBadRequest, "只能清空回收站或垃圾邮件文件夹")
			return
		}
	}

	if req.Preview.value {
		// 只读本地索引，不连接远端。统计全部候选，limit 仅影响实际清理。
		where, eligible, args := clearFolderSelection(mb.ID, folder.ID, externalID, remoteFolder)
		var total, candidates int
		var size int64
		err := a.db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(candidate_bytes), COALESCE(SUM(candidate_bytes),0)
 FROM (SELECT CASE WHEN `+eligible+` THEN m.size_bytes END AS candidate_bytes
 FROM messages m WHERE `+where+`) selected`, args...).Scan(&total, &candidates, &size)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to preview folder")
			return
		}
		respondClearFolderPreview(w, total, candidates, size)
		return
	}
	cleared, remaining, err := a.clearMessagesInFolder(ctx, mb, folder, externalID, remoteFolder, req.Limit.value)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to clear folder")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"cleared":   cleared,
		"remaining": remaining,
	})
}

func externalIMAPTrashNameMatch(remote string) bool {
	for _, candidate := range externalIMAPTrashFolderNames {
		if strings.EqualFold(strings.TrimSpace(remote), candidate) {
			return true
		}
	}
	return strings.EqualFold(strings.TrimSpace(remote), "Trash")
}

func clearableFolder(folder *MailFolder) bool {
	// 本地请求不能凭镜像显示名清空邮件。远端目录需在上面按账号和原名解析。
	if maildirFolderIsExternalMirror(folder.Name) {
		return false
	}
	return strings.EqualFold(folder.Name, "Trash") || strings.EqualFold(folder.Name, "Spam") ||
		strings.EqualFold(folder.Role, "trash") || strings.EqualFold(folder.Role, "spam")
}

// 外部垃圾邮件可能移到远端回收站。候选邮件大小不代表可释放的磁盘空间。
func respondClearFolderPreview(w http.ResponseWriter, total, candidates int, size int64) {
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "preview": true, "cleared": 0, "remaining": total,
		"eligible": candidates, "skipped": total - candidates, "eligibleBytes": size})
}

func clearFolderSelection(mailboxID, folderID, accountScope, remoteFolder string) (string, string, []any) {
	where := `m.mailbox_id=? AND m.folder_id=?`
	scopeArgs := []any{mailboxID, folderID}
	if accountScope == "" {
		// 本地清空不能触发远端删除。混放的导入件只计入 skipped 和 remaining。
		return where, "NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)", scopeArgs
	}
	eligible := `(SELECT COUNT(DISTINCT em.account_id) FROM external_imap_messages em WHERE em.local_message_id=m.id)<=1`
	// Trash 和 Deleted 等远端目录可能翻译成相同的本地镜像名。清理和剩余数
	// 都必须限定到用户点选的远端目录，不能只靠 local_folder_id 推断。
	where += ` AND EXISTS (SELECT 1 FROM external_imap_messages em
            WHERE em.local_message_id=m.id AND em.account_id=? AND em.remote_folder=?
            AND EXISTS (SELECT 1 FROM external_imap_folder_states fs WHERE fs.account_id=em.account_id
                AND fs.remote_folder=em.remote_folder AND fs.local_folder_id=m.folder_id))`
	scopeArgs = append(scopeArgs, accountScope, remoteFolder)
	// 共用镜像中的映射必须属于点选的远端目录，且只能有一个可操作的 UID。
	// 过期或不唯一的映射仍计入 remaining，但不应占用批次名额或预览的可清理数量。
	eligible += ` AND EXISTS (SELECT 1 FROM external_imap_messages em
            JOIN external_imap_folder_states fs ON fs.account_id=em.account_id AND fs.remote_folder=em.remote_folder
            WHERE em.local_message_id=m.id AND fs.local_folder_id=m.folder_id
            GROUP BY em.local_message_id
            HAVING COUNT(DISTINCT em.remote_folder)=1 AND SUM(CASE WHEN em.uid>0 AND em.uid_validity>0
                AND (fs.uid_validity=0 OR fs.uid_validity=em.uid_validity) THEN 1 ELSE 0 END)=1)`
	return where, eligible, scopeArgs
}

// clearMessagesInFolder 清空回收站/垃圾邮件：本地纯邮件永久删除；外部导入件同步清理
// 远端。垃圾邮件移入远端回收站后也要移入本地镜像，以保留新的 UID 映射。
// 回收站里的邮件或远端没有回收站的垃圾邮件才走远端永久删除。
func (a *App) clearMessagesInFolder(ctx context.Context, mb *Mailbox, folder *MailFolder, accountScope, remoteFolder string, limit int) (int, int, error) {
	ctx = withExternalIMAPFolderSnapshotCache(ctx)
	if limit <= 0 || limit > clearFolderBatchSize {
		limit = clearFolderBatchSize
	}
	isTrash := strings.EqualFold(folder.Role, "trash") || (!strings.EqualFold(folder.Role, "spam") && isTrashFolderName(folder.Name))
	where, eligible, scopeArgs := clearFolderSelection(mb.ID, folder.ID, accountScope, remoteFolder)
	rows, err := a.db.QueryContext(ctx, `SELECT m.id,m.mailbox_id,COALESCE(m.folder_id,''),COALESCE(f.name,''),
		m.imap_uid,m.imap_modseq,CASE WHEN m.raw_path='' THEN 0 ELSE 1 END
		FROM messages m JOIN folders f ON f.id=m.folder_id
		WHERE `+where+` AND `+eligible+`
		ORDER BY m.id LIMIT ?`, append(scopeArgs, limit)...)
	if err != nil {
		return 0, 0, err
	}
	items := make([]*MailMessage, 0, limit)
	var hasFiles [clearFolderBatchSize]bool
	for rows.Next() {
		var msg MailMessage
		var hasFile int
		if err := rows.Scan(&msg.ID, &msg.MailboxID, &msg.FolderID, &msg.Folder, &msg.IMAPUID, &msg.IMAPModSeq, &hasFile); err != nil {
			rows.Close()
			return 0, 0, err
		}
		hasFiles[len(items)] = hasFile != 0
		items = append(items, &msg)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()
	var deleteMappings map[string][]externalIMAPRemoteMapping
	remoteFailed := map[string]error{}
	var trashID string
	if accountScope != "" && len(items) > 0 {
		var destination string
		var targetErr error
		if !isTrash {
			if hasTrash, known := a.externalIMAPRemoteTrashState(ctx, accountScope); !known || hasTrash {
				destination, _ = a.externalIMAPRemoteFolderForLocal(ctx, accountScope, "", "Trash")
				if destination == "" {
					targetErr = errExternalMirrorFolderRequired
				} else if err := a.db.QueryRowContext(ctx, `SELECT f.id FROM external_imap_folder_states fs
					JOIN folders f ON f.id=fs.local_folder_id
					WHERE fs.account_id=? AND fs.remote_folder=? AND f.mailbox_id=?`,
					accountScope, destination, mb.ID).Scan(&trashID); err != nil || trashID == folder.ID {
					targetErr = errExternalMirrorFolderRequired
				}
			}
		}
		if targetErr == nil {
			deleteMappings, remoteFailed = a.clearExternalFolderOnServer(ctx, items, accountScope, remoteFolder, destination)
		} else {
			for _, msg := range items {
				remoteFailed[msg.ID] = targetErr
			}
		}
	}

	// 只处理本批选中的行。按 Message-ID 追加清理会越过账号、文件夹和批次上限，
	// 还可能重试本批远端操作失败的邮件。
	cleared := 0
	batchLocal := accountScope == "" && a.config().DBDriver == databaseDriverSQLite
	for start := 0; start < len(items); {
		end := start + 1
		if batchLocal && !hasFiles[start] {
			// Group consecutive rows while keeping file-backed deletions in order.
			for end < len(items) && !hasFiles[end] {
				end++
			}
		}
		group := items[start:end]
		start = end
		if len(group) > 1 && a.clearFilelessLocalBatch(ctx, mb.ID, folder.ID, group) {
			cleared += len(group)
			continue
		}
		for _, msg := range group {
			if remoteFailed[msg.ID] != nil {
				a.log.Warn("clear folder remote cleanup failed", "message", msg.ID, "error", remoteFailed[msg.ID])
				continue
			}
			var err error
			if trashID != "" {
				err = a.moveMessageMaildirFrom(ctx, msg.ID, trashID, msg)
			} else {
				err = a.deleteMessageVersion(ctx, msg, nil, deleteMappings[msg.ID])
			}
			if err != nil {
				a.log.Warn("clear folder local cleanup failed", "message", msg.ID, "error", err)
				continue
			}
			cleared++
		}
	}

	var remaining int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages m WHERE `+where, scopeArgs...).Scan(&remaining); err != nil {
		return cleared, 0, err
	}
	return cleared, remaining, nil
}

// 仅用于本地无原文文件的 SQLite 批次。与批量标记一样按 ID 升序加锁。
// 任何一行已变化、需要取消排期或写远端墓碑，都回滚后走原逐封流程。
func (a *App) clearFilelessLocalBatch(ctx context.Context, mailboxID, folderID string, items []*MailMessage) bool {
	args := make([]any, 0, 2+3*len(items))
	args = append(args, mailboxID, folderID)
	for i, msg := range items {
		if msg.ID == "" || (i > 0 && items[i-1].ID >= msg.ID) {
			return false
		}
		defer a.lockMaildirMessage(msg.ID)()
		args = append(args, msg.ID, msg.IMAPUID, msg.IMAPModSeq)
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	versions := strings.TrimSuffix(strings.Repeat("(?,?,?),", len(items)), ",")
	res, err := execMaildirMutation(ctx, tx, true, `DELETE FROM messages WHERE mailbox_id=? AND folder_id=? AND raw_path=''
 AND (id,imap_uid,imap_modseq) IN (VALUES `+versions+`)
 AND NOT EXISTS (SELECT 1 FROM external_imap_messages WHERE local_message_id=messages.id)
 AND NOT EXISTS (SELECT 1 FROM scheduled_sends WHERE draft_id=messages.id)`, args...)
	if err != nil {
		return false
	}
	if n, err := res.RowsAffected(); err != nil || n != int64(len(items)) {
		return false
	}
	var last int64
	if err := tx.QueryRowContext(ctx, `UPDATE folders SET highest_modseq=MAX(highest_modseq,0)+? WHERE id=? AND mailbox_id=? RETURNING highest_modseq`, len(items), folderID, mailboxID).Scan(&last); err != nil || last < int64(len(items)) {
		return false
	}
	if err := tx.Commit(); err != nil {
		return false
	}
	// attachments 已级联删除，提交后直接清理各邮件的附件目录。
	for _, msg := range items {
		a.removeMessageAttachmentDir(msg.ID)
	}
	return true
}

// A local mirror can represent multiple remote folders. Keep the requested source
// and the resolved destination attached to the batch through the IMAP command.
func (a *App) clearExternalFolderOnServer(ctx context.Context, items []*MailMessage, accountID, source, destination string) (map[string][]externalIMAPRemoteMapping, map[string]error) {
	failed := map[string]error{}
	mappings := a.externalIMAPBulkMappings(ctx, items, failed)
	type entry struct {
		id      string
		mapping externalIMAPRemoteMapping
	}
	groups := map[uint32][]entry{}
	for _, msg := range items {
		if failed[msg.ID] != nil {
			continue
		}
		var selected externalIMAPRemoteMapping
		ambiguous := false
		for _, m := range mappings[msg.ID] {
			if m.AccountID != accountID {
				ambiguous = true
				break
			}
			if m.RemoteFolder != source || !m.uidCurrent() || m.UID == 0 || m.UIDValidity == 0 {
				continue
			}
			if selected.UID != 0 {
				ambiguous = true
				break
			}
			selected = m
		}
		if ambiguous || selected.UID == 0 {
			failed[msg.ID] = externalIMAPRemoteError("外部邮件同步状态已变化，请稍后重试")
			continue
		}
		groups[selected.UIDValidity] = append(groups[selected.UIDValidity], entry{msg.ID, selected})
	}
	for validity, group := range groups {
		sort.Slice(group, func(i, j int) bool { return group[i].mapping.UID < group[j].mapping.UID })
		uids := make([]uint32, len(group))
		for i, item := range group {
			uids[i] = item.mapping.UID
		}
		writer, closeWriter, err := a.openExternalIMAPWriter(ctx, accountID)
		var newUIDs []uint32
		var destValidity uint32
		if err == nil {
			commandContext := withExternalIMAPUIDValidity(ctx, validity)
			if destination == "" {
				err = writer.DeleteMessages(commandContext, source, uids)
			} else {
				newUIDs, destValidity, err = writer.MoveMessages(commandContext, source, uids, destination)
			}
			closeWriter()
		}
		if err != nil {
			for _, item := range group {
				failed[item.id] = err
			}
			continue
		}
		if destination == "" {
			continue
		}
		if destValidity == 0 {
			destValidity, _ = a.externalIMAPFolderUIDValidity(ctx, accountID, destination)
		}
		// With no reliable COPYUID, sync will attach a fresh destination mapping.
		valid := destValidity != 0 && len(newUIDs) == len(group)
		for i, uid := range newUIDs {
			if uid == 0 || i > 0 && uid <= newUIDs[i-1] {
				valid = false
				break
			}
		}
		for i, item := range group {
			var uid uint32
			if valid {
				uid = newUIDs[i]
			}
			if err := a.persistExternalIMAPMove(ctx, item.id, item.mapping, destination, destValidity, uid); err != nil {
				failed[item.id] = err
			}
		}
	}
	return mappings, failed
}
