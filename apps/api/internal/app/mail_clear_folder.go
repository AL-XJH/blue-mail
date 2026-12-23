package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// clearFolderBatchSize 每轮处理的邮件上限：每封都要动 maildir 文件（必要时删远端），
// 一次请求塞几千封会拖死 HTTP；前端按 remaining 续调，跟「全部已读」一致。
const clearFolderBatchSize = 200

func (a *App) handleClearMailFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MailboxID         string `json:"mailboxId"`
		FolderID          string `json:"folderId"`
		ExternalAccountID string `json:"externalAccountId"`
		RemoteFolder      string `json:"remoteFolder"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	mb, err := a.mailboxForCurrentUserWithID(r, req.MailboxID)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	ctx := withExternalIMAPFolderSnapshotCache(r.Context())
	var folder *MailFolder
	if strings.TrimSpace(req.ExternalAccountID) != "" {
		if !a.config().ExternalIMAPEnabled {
			respondError(w, http.StatusBadRequest, "外部邮箱功能未启用")
			return
		}
		account, err := a.externalIMAPAccountByID(ctx, strings.TrimSpace(req.ExternalAccountID))
		if err != nil || account.UserID != currentUser(r).ID || account.MailboxID != mb.ID {
			respondError(w, http.StatusNotFound, "external account not found")
			return
		}
		remoteFolder := strings.TrimSpace(req.RemoteFolder)
		role := ""
		if folders, _, ok := a.externalIMAPFolderSnapshot(ctx, account.ID); ok {
			for _, item := range folders {
				if strings.EqualFold(item.Name, remoteFolder) {
					role = strings.ToLower(strings.TrimSpace(item.Role))
					remoteFolder = item.Name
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
		localFolderID := a.externalIMAPLocalFolderID(ctx, account.ID, remoteFolder)
		if localFolderID == "" {
			localFolderID, _ = a.externalIMAPMirrorFolderIDForRole(ctx, account.ID, strings.ToUpper(role[:1])+role[1:])
		}
		if localFolderID == "" {
			respondJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": 0, "remaining": 0})
			return
		}
		folder, err = a.folderByID(ctx, localFolderID, mb.ID)
		if err != nil {
			respondJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": 0, "remaining": 0})
			return
		}
		if role == "trash" {
			folder.Role = "trash"
		} else {
			folder.Role = "spam"
		}
	} else {
		folderID := strings.TrimSpace(req.FolderID)
		if folderID == "" {
			badRequest(w, errors.New("folder id is required"))
			return
		}
		folder, err = a.folderByID(ctx, folderID, mb.ID)
		if err != nil {
			respondError(w, http.StatusNotFound, "folder not found")
			return
		}
		if !clearableFolder(folder) {
			respondError(w, http.StatusBadRequest, "只能清空回收站或垃圾邮件文件夹")
			return
		}
	}

	cleared, remaining, err := a.clearMessagesInFolder(ctx, mb, folder, clearFolderBatchSize)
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
	return isTrashFolderName(folder.Name) || isSpamFolderName(folder.Name) ||
		strings.EqualFold(folder.Role, "trash") || strings.EqualFold(folder.Role, "spam")
}

// clearMessagesInFolder 清空回收站/垃圾邮件：本地纯邮件永久删除；外部导入件同步清理
// 远端（回收站里 EXPUNGE，垃圾邮件里优先移入远端回收站、无远端回收站则直接删除），
// 再永久删掉本地副本。远端删除失败的行保留，前端返回 remaining 供用户重试。
func (a *App) clearMessagesInFolder(ctx context.Context, mb *Mailbox, folder *MailFolder, limit int) (int, int, error) {
	ctx = withExternalIMAPFolderSnapshotCache(ctx)
	if limit <= 0 || limit > clearFolderBatchSize {
		limit = clearFolderBatchSize
	}
	isTrash := strings.EqualFold(folder.Role, "trash") || isTrashFolderName(folder.Name)
	rows, err := a.db.QueryContext(ctx, `SELECT m.id,m.mailbox_id,COALESCE(m.folder_id,''),COALESCE(f.name,''),m.is_read,m.is_starred,COALESCE(m.message_id,'')
		FROM messages m JOIN folders f ON f.id=m.folder_id
		WHERE m.mailbox_id=? AND m.folder_id=?
		ORDER BY m.id LIMIT ?`, mb.ID, folder.ID, limit)
	if err != nil {
		return 0, 0, err
	}
	items := make([]*MailMessage, 0, limit)
	for rows.Next() {
		var msg MailMessage
		var read, starred int
		if err := rows.Scan(&msg.ID, &msg.MailboxID, &msg.FolderID, &msg.Folder, &read, &starred, &msg.MessageID); err != nil {
			rows.Close()
			return 0, 0, err
		}
		msg.IsRead, msg.IsStarred = intBool(read), intBool(starred)
		items = append(items, &msg)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()
	if len(items) == 0 {
		return 0, 0, nil
	}

	externalAccounts := map[string]string{}
	marks := make([]string, 0, len(items))
	args := make([]any, 0, len(items)+1)
	args = append(args, mb.ID)
	for _, msg := range items {
		marks = append(marks, "?")
		args = append(args, msg.ID)
	}
	mapRows, err := a.db.QueryContext(ctx, `SELECT DISTINCT em.local_message_id,em.account_id
		FROM external_imap_messages em JOIN external_imap_accounts ea ON ea.id=em.account_id
		WHERE ea.mailbox_id=? AND em.local_message_id IN (`+strings.Join(marks, ",")+`)`, args...)
	if err != nil {
		return 0, 0, err
	}
	ambiguous := map[string]bool{}
	for mapRows.Next() {
		var localID, accountID string
		if err := mapRows.Scan(&localID, &accountID); err != nil {
			mapRows.Close()
			return 0, 0, err
		}
		if prev, ok := externalAccounts[localID]; ok && prev != accountID {
			ambiguous[localID] = true
			continue
		}
		externalAccounts[localID] = accountID
	}
	if err := mapRows.Err(); err != nil {
		mapRows.Close()
		return 0, 0, err
	}
	mapRows.Close()
	for id := range ambiguous {
		delete(externalAccounts, id)
	}

	remoteFailed := map[string]error{}
	if len(externalAccounts) > 0 {
		if isTrash {
			trashItems := make([]*MailMessage, 0, len(externalAccounts))
			for _, msg := range items {
				if externalAccounts[msg.ID] != "" {
					trashItems = append(trashItems, msg)
				}
			}
			remoteFailed = a.externalIMAPDeleteManyOnServer(ctx, trashItems)
		} else {
			byAccount := map[string][]*MailMessage{}
			for _, msg := range items {
				if accountID := externalAccounts[msg.ID]; accountID != "" {
					byAccount[accountID] = append(byAccount[accountID], msg)
				}
			}
			for accountID, list := range byAccount {
				if hasRemoteTrash, known := a.externalIMAPRemoteTrashState(ctx, accountID); known && !hasRemoteTrash {
					for id, itemErr := range a.externalIMAPDeleteManyOnServer(ctx, list) {
						remoteFailed[id] = itemErr
					}
					continue
				}
				trashID, _ := a.externalIMAPMirrorFolderIDForRole(ctx, accountID, "Trash")
				movedFailed := a.externalIMAPMoveManyOnServer(ctx, list, trashID, "Trash")
				for id, itemErr := range movedFailed {
					remoteFailed[id] = itemErr
				}
			}
		}
	}

	deleted := 0
	for _, msg := range items {
		if remoteFailed[msg.ID] != nil {
			a.log.Warn("clear folder remote cleanup failed", "message", msg.ID, "error", remoteFailed[msg.ID])
			continue
		}
		accountID := externalAccounts[msg.ID]
		if err := a.deleteMessage(ctx, msg.ID); err != nil {
			a.log.Warn("clear folder local delete failed", "message", msg.ID, "error", err)
			continue
		}
		if accountID != "" {
			a.applyMessageDeleteTwins(ctx, msg, map[string]bool{accountID: true})
		}
		deleted++
	}

	var remaining int
	_ = a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND folder_id=?`, mb.ID, folder.ID).Scan(&remaining)
	return deleted, remaining, nil
}
