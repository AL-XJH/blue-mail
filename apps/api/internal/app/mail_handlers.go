package app

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

const mailMessagesPageSize = 30

// localThreadCountSQL counts a conversation's local copies only, with the same
// rules as /messages/{id}/thread: an empty thread_id is not a conversation, and
// external imports never inflate a local badge. webmail, OpenAPI and the
// external view all reuse it so the number on the row matches the detail page.
const localThreadCountSQL = `(CASE WHEN m.thread_id='' THEN 0 ELSE (SELECT COUNT(*) FROM messages mtt WHERE mtt.mailbox_id=m.mailbox_id AND mtt.thread_id=m.thread_id AND NOT EXISTS (SELECT 1 FROM external_imap_messages emt WHERE emt.local_message_id=mtt.id)) END)`

// localThreadCountExpr 与 localThreadCountSQL 同口径，但会把共享范围条件带进
// 计数子查询。custom 共享（只共享部分文件夹/标签）以前行上的「会话 N 封」按整个
// 邮箱数，会把没共享的 Sent / 私人文件夹里的邮件数量也泄露出来，而且和
// /messages/{id}/thread 实际返回的封数对不上。
func (a *App) localThreadCountExpr(access *mailboxReadAccess, alias string) (string, []any) {
	clause, args := a.mailShareVisibilitySQL(access, alias+"t")
	if clause == "" {
		// 只有 alias="m" 的调用方；没有共享范围时直接复用常量表达式。
		return localThreadCountSQL, nil
	}
	inner := alias + "t"
	return `(CASE WHEN ` + alias + `.thread_id='' THEN 0 ELSE (SELECT COUNT(*) FROM messages ` + inner +
		` WHERE ` + inner + `.mailbox_id=` + alias + `.mailbox_id AND ` + inner + `.thread_id=` + alias +
		`.thread_id AND NOT EXISTS (SELECT 1 FROM external_imap_messages emt WHERE emt.local_message_id=` + inner + `.id)` +
		clause + `) END)`, args
}

func mailMessagePageLimit(r *http.Request) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return mailMessagesPageSize, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || (limit != 20 && limit != 30 && limit != 50) {
		return 0, errors.New("limit must be 20, 30, or 50")
	}
	return limit, nil
}

const customFolderDefaultSortOrderBase = 100000

type AttachmentInput struct {
	Filename      string `json:"filename"`
	ContentType   string `json:"contentType"`
	ContentBase64 string `json:"contentBase64"`
	// ContentID 是 MIME 的 Content-ID（去掉尖括号），只对内嵌图有意义：
	// 正文里的 cid: 引用靠它映射到附件行。客户端请求不能伪造这个字段。
	ContentID string `json:"-"`

	decodedContent []byte `json:"-"`
	contentDecoded bool   `json:"-"`
}

func (a *AttachmentInput) contentBytes() ([]byte, error) {
	if a.contentDecoded {
		return a.decodedContent, nil
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(a.ContentBase64))
	if err != nil {
		return nil, err
	}
	a.decodedContent = data
	a.contentDecoded = true
	return data, nil
}

type storedMessage struct {
	MailboxID      string
	FolderID       string
	RecipientAddr  string
	MessageUID     string
	MessageID      string
	ThreadID       string
	InReplyTo      string
	References     string
	ReplyTo        string
	Subject        string
	From           string
	FromName       string
	To             []string
	CC             []string
	BCC            []string
	SentAt         time.Time
	ReceivedAt     time.Time
	Snippet        string
	BodyText       string
	BodyHTML       string
	IsRead         bool
	IsStarred      bool
	RawPath        string
	Authentication MailAuthentication
	// SpamVerdict 记录收信时 MTA/过滤器的判定（X-Spam-Status: Yes），
	// 用于「垃圾判定」统计；与用户黑名单拦截是两条独立来源。
	SpamVerdict bool
}

func (a *App) handleMyMailboxes(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	ownedOnly := r.URL.Query().Get("owned") == "1"
	rows, err := a.db.QueryContext(r.Context(), `SELECT mb.id,mb.user_id,mb.domain_id,mb.local_part,mb.address,mb.display_name,mb.quota_mb,mb.status,mb.created_at,
		u.email,CASE WHEN mb.user_id=? THEN 'owner' ELSE 'read' END,CASE WHEN mb.user_id=? THEN '' ELSE u.email END,COALESCE(ms.scope,''),COALESCE(ms.include_starred,0),COALESCE(ms.allow_attachments,1)
		FROM mailboxes mb
		JOIN domains d ON d.id=mb.domain_id
		JOIN users u ON u.id=mb.user_id
		LEFT JOIN mailbox_shares ms ON ms.mailbox_id=mb.id AND ms.owner_user_id=mb.user_id AND ms.shared_with_user_id=?
			AND ms.revoked_at IS NULL AND ms.left_at IS NULL AND (ms.expires_at IS NULL OR ms.expires_at>?)
		WHERE (mb.user_id=? OR (?=0 AND ms.id IS NOT NULL)) AND mb.status='active' AND d.status='active'
		ORDER BY CASE WHEN mb.user_id=? THEN 0 ELSE 1 END,mb.address`, user.ID, user.ID, user.ID, queueTimestamp(a.now()), user.ID, ownedOnly, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailboxes")
		return
	}
	defer rows.Close()
	items := []Mailbox{}
	for rows.Next() {
		var m Mailbox
		var created string
		if err := rows.Scan(&m.ID, &m.UserID, &m.DomainID, &m.LocalPart, &m.Address, &m.DisplayName, &m.QuotaMB, &m.Status, &created, &m.UserEmail, &m.Access, &m.SharedBy, &m.ShareScope, &m.ShareIncludesStarred, &m.ShareAllowsAttachments); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan mailboxes")
			return
		}
		m.CreatedAt = parseTime(created)
		items = append(items, m)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailboxes")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleMailFolders(w http.ResponseWriter, r *http.Request) {
	access, err := a.mailboxReadAccessForRequest(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	items, err := a.loadMailFolderCounts(r.Context(), access.Mailbox.ID, access.ShareID, !access.Owner && access.Scope == "custom")
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load folders")
		return
	}
	if hidden := a.hiddenExternalLocalFolderIDs(r.Context(), access.Mailbox.ID); len(hidden) > 0 {
		visible := items[:0]
		for _, item := range items {
			if hidden[item.ID] {
				continue
			}
			visible = append(visible, item)
		}
		items = visible
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleReorderMailFolders(w http.ResponseWriter, r *http.Request) {
	mb, err := a.mailboxForCurrentUser(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	var req struct {
		FolderIDs []string `json:"folderIds"`
		Folders   []struct {
			ID        string `json:"id"`
			SortOrder int    `json:"sortOrder"`
		} `json:"folders"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	seen := map[string]bool{}
	if len(req.Folders) == 0 {
		for i, id := range req.FolderIDs {
			id = strings.TrimSpace(id)
			req.Folders = append(req.Folders, struct {
				ID        string `json:"id"`
				SortOrder int    `json:"sortOrder"`
			}{ID: id, SortOrder: customFolderDefaultSortOrderBase + i + 1})
		}
	}
	for i := range req.Folders {
		req.Folders[i].ID = strings.TrimSpace(req.Folders[i].ID)
		if req.Folders[i].ID == "" || req.Folders[i].SortOrder <= 0 || seen[req.Folders[i].ID] {
			badRequest(w, errors.New("invalid folder order"))
			return
		}
		seen[req.Folders[i].ID] = true
	}
	if len(req.Folders) == 0 {
		badRequest(w, errors.New("folderIds is required"))
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT f.id,f.name FROM folders f WHERE f.mailbox_id=? AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states efs WHERE efs.local_folder_id=f.id)`, mb.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load folders")
		return
	}
	customIDs := map[string]bool{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to scan folders")
			return
		}
		if !isSystemFolderName(name) {
			customIDs[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		respondError(w, http.StatusInternalServerError, "failed to scan folders")
		return
	}
	rows.Close()
	// 只校验「提交的每个 id 都是这个邮箱的自定义文件夹」：要求请求必须
	// 包含全部文件夹时，另一个标签页新建一个文件夹就会让拖拽排序直接 400。
	for _, item := range req.Folders {
		if !customIDs[item.ID] {
			badRequest(w, errors.New("invalid folder order"))
			return
		}
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reorder folders")
		return
	}
	defer tx.Rollback()
	for _, item := range req.Folders {
		res, err := tx.ExecContext(r.Context(), `UPDATE folders SET sort_order=? WHERE id=? AND mailbox_id=?`, item.SortOrder, item.ID, mb.ID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to reorder folders")
			return
		}
		if affected, err := res.RowsAffected(); err != nil || affected != 1 {
			badRequest(w, errors.New("invalid folder order"))
			return
		}
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reorder folders")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleCreateMailFolder(w http.ResponseWriter, r *http.Request) {
	mb, err := a.mailboxForCurrentUser(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	name, err := normalizeCustomFolderName(req.Name)
	if err != nil {
		badRequest(w, err)
		return
	}
	// normalizeCustomFolderName 已经用 reservedSystemFolderName（isSystemFolderName
	// 的超集）拒绝过系统文件夹名，这里正常路径下不可达，仅作为 normalize 将来放宽
	// 校验时的防御性检查。
	if isSystemFolderName(name) {
		badRequest(w, errors.New("system folder already exists"))
		return
	}
	var externalFolder int
	switch err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM external_imap_folder_states efs JOIN folders f ON f.id=efs.local_folder_id WHERE f.mailbox_id=? AND lower(f.name)=lower(?)`, mb.ID, name).Scan(&externalFolder); {
	case err != nil:
		respondError(w, http.StatusInternalServerError, "failed to check folder")
		return
	case externalFolder > 0:
		badRequest(w, errors.New("folder name is reserved"))
		return
	}
	// 同名（大小写不敏感）文件夹已存在时必须明确报错：ensureCustomFolder 会直接
	// 复用旧行，以前接口仍返回 201，前端提示「文件夹已创建」并跳到老文件夹，
	// 用户以为新建成功了。UNIQUE(mailbox_id,name) 区分大小写，不能代替这次检查。
	var existingFolder string
	switch err := a.db.QueryRowContext(r.Context(), `SELECT id FROM folders WHERE mailbox_id=? AND lower(name)=lower(?)`, mb.ID, name).Scan(&existingFolder); {
	case err == nil:
		respondError(w, http.StatusConflict, "同名文件夹已存在")
		return
	case !errors.Is(err, sql.ErrNoRows):
		respondError(w, http.StatusInternalServerError, "failed to check folder")
		return
	}
	folderID, err := a.ensureCustomFolder(r.Context(), mb.ID, name)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create folder")
		return
	}
	folder, err := a.folderByID(r.Context(), folderID, mb.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load folder")
		return
	}
	respondJSON(w, http.StatusCreated, folder)
}

func (a *App) handleRenameMailFolder(w http.ResponseWriter, r *http.Request) {
	mb, err := a.mailboxForCurrentUser(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	folderID := strings.TrimSpace(chi.URLParam(r, "id"))
	if folderID == "" {
		badRequest(w, errors.New("folder id is required"))
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	name, err := normalizeCustomFolderName(req.Name)
	if err != nil {
		badRequest(w, err)
		return
	}
	var oldName, oldRole string
	if err := a.db.QueryRowContext(r.Context(), `SELECT name,role FROM folders WHERE id=? AND mailbox_id=?`, folderID, mb.ID).Scan(&oldName, &oldRole); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "folder not found")
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to load folder")
		return
	}
	if isSystemFolderName(oldName) || isSystemFolderName(oldRole) {
		badRequest(w, errors.New("system folders cannot be renamed"))
		return
	}
	var externalFolder int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM external_imap_folder_states WHERE local_folder_id=?`, folderID).Scan(&externalFolder); err != nil || externalFolder > 0 {
		respondError(w, http.StatusNotFound, "folder not found")
		return
	}
	if !strings.EqualFold(oldName, name) {
		var existing string
		switch err := a.db.QueryRowContext(r.Context(), `SELECT id FROM folders WHERE mailbox_id=? AND lower(name)=lower(?) AND id<>?`, mb.ID, name, folderID).Scan(&existing); {
		case err == nil:
			respondError(w, http.StatusConflict, "同名文件夹已存在")
			return
		case !errors.Is(err, sql.ErrNoRows):
			respondError(w, http.StatusInternalServerError, "failed to check folder")
			return
		}
	}

	// 自定义文件夹在 Maildir 里是「.名字」目录。只改数据库会让 IMAP 客户端
	// 继续看到旧目录，下一次扫描又会把旧邮件认领回来；先原子改名目录，再在
	// 同一个事务里改 folders 与 messages.raw_path。事务失败就把目录改回去。
	oldDir, newDir := "", ""
	movedDir := false
	if root := strings.TrimSpace(a.config().MaildirRoot); root != "" {
		maildirMB, err := a.maildirMailboxByID(r.Context(), mb.ID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load mailbox")
			return
		}
		base := filepath.Join(root, maildirMB.Domain, maildirMB.LocalPart, "Maildir")
		oldDir = maildirFolderPath(base, oldName)
		newDir = maildirFolderPath(base, name)
		if oldDir != newDir {
			_, oldStat := os.Stat(oldDir)
			oldExists := oldStat == nil
			if oldStat != nil && !os.IsNotExist(oldStat) {
				respondError(w, http.StatusInternalServerError, "failed to check folder directory")
				return
			}
			if _, newStat := os.Stat(newDir); newStat == nil {
				respondError(w, http.StatusConflict, "目标文件夹目录已存在")
				return
			} else if !os.IsNotExist(newStat) {
				respondError(w, http.StatusInternalServerError, "failed to check folder directory")
				return
			}
			if oldExists {
				if err := os.Rename(oldDir, newDir); err != nil {
					respondError(w, http.StatusInternalServerError, "failed to rename folder directory")
					return
				}
				movedDir = true
			}
		}
	}

	// 回滚目录改名失败时，磁盘目录已经改名而 folders.name / messages.raw_path
	// 仍指向旧路径，只记日志会留下无从诊断的长期不一致；这里把回滚失败写进
	// 日志并返回可区分的错误，提示该邮箱需要人工修复。
	rollbackDir := func() error {
		if !movedDir {
			return nil
		}
		if err := os.Rename(newDir, oldDir); err != nil {
			a.log.Error("failed to roll back folder directory rename; filesystem and database may diverge", "old_path", oldDir, "new_path", newDir, "error", err)
			return err
		}
		return nil
	}
	respondRenameFailure := func(message string, rollbackErr error) {
		if rollbackErr != nil {
			respondError(w, http.StatusInternalServerError, message+"; folder directory rollback failed, filesystem and database paths may diverge")
			return
		}
		respondError(w, http.StatusInternalServerError, message)
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondRenameFailure("failed to rename folder", rollbackDir())
		return
	}
	rollback := func() error {
		_ = tx.Rollback()
		return rollbackDir()
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE folders SET name=?,role=? WHERE id=? AND mailbox_id=?`, name, strings.ToLower(name), folderID, mb.ID); err != nil {
		respondRenameFailure("failed to rename folder", rollback())
		return
	}
	if movedDir {
		if _, err := tx.ExecContext(r.Context(), `UPDATE messages SET raw_path=replace(raw_path,?,?) WHERE mailbox_id=? AND folder_id=?`, oldDir, newDir, mb.ID, folderID); err != nil {
			respondRenameFailure("failed to update folder paths", rollback())
			return
		}
	}
	if _, err := a.bumpFolderModSeqWithDB(r.Context(), tx, folderID); err != nil {
		respondRenameFailure("failed to update folder metadata", rollback())
		return
	}
	if err := tx.Commit(); err != nil {
		respondRenameFailure("failed to rename folder", rollbackDir())
		return
	}
	folder, err := a.folderByID(r.Context(), folderID, mb.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load folder")
		return
	}
	respondJSON(w, http.StatusOK, folder)
}

func (a *App) handleDeleteMailFolder(w http.ResponseWriter, r *http.Request) {
	mb, err := a.mailboxForCurrentUser(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	folderID := strings.TrimSpace(chi.URLParam(r, "id"))
	if folderID == "" {
		badRequest(w, errors.New("folder id is required"))
		return
	}
	var folderName string
	if err := a.db.QueryRowContext(r.Context(), `SELECT name FROM folders WHERE id=? AND mailbox_id=?`, folderID, mb.ID).Scan(&folderName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			respondError(w, http.StatusNotFound, "folder not found")
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to load folder")
		return
	}
	if isSystemFolderName(folderName) {
		badRequest(w, errors.New("system folders cannot be deleted"))
		return
	}
	var externalFolder int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM external_imap_folder_states WHERE local_folder_id=?`, folderID).Scan(&externalFolder); err != nil || externalFolder > 0 {
		respondError(w, http.StatusNotFound, "folder not found")
		return
	}
	inboxID, err := a.ensureFolder(r.Context(), mb.ID, "Inbox")
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load inbox")
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT id FROM messages WHERE mailbox_id=? AND folder_id=? ORDER BY received_at,id`, mb.ID, folderID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load folder messages")
		return
	}
	var messageIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to scan folder messages")
			return
		}
		messageIDs = append(messageIDs, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		respondError(w, http.StatusInternalServerError, "failed to scan folder messages")
		return
	}
	rows.Close()
	// 必须逐封走 moveMessageMaildir，而不能只改 folder_id：
	// 只改库的话 maildir 文件还留在旧目录里，IMAP 客户端仍能看到这个文件夹，
	// 之后重建同名文件夹时旧邮件又会被同步吸回来。
	failed := 0
	for _, messageID := range messageIDs {
		if err := a.moveMessageMaildir(r.Context(), messageID, inboxID); err != nil {
			failed++
			a.log.Warn("failed to move message out of deleted folder", "message", messageID, "folder", folderID, "error", err)
		}
	}
	if failed > 0 {
		respondError(w, http.StatusInternalServerError, "failed to move folder messages")
		return
	}
	// 删除文件夹不能裸 DELETE：messages.folder_id 是 ON DELETE CASCADE，扫描列表
	// 之后新投递/规则搬进来的邮件会被级联删掉（文件成为孤儿，发件人已收到 250）。
	// 条件删除把「仍有一行指向这个文件夹」变成 409，文件夹与邮件都保留，用户可重试。
	result, err := a.db.ExecContext(r.Context(), `DELETE FROM folders WHERE id=? AND mailbox_id=? AND NOT EXISTS (SELECT 1 FROM messages WHERE folder_id=?)`, folderID, mb.ID, folderID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete folder")
		return
	}
	if affected, err := result.RowsAffected(); err != nil || affected == 0 {
		respondError(w, http.StatusConflict, "文件夹里还有邮件，未删除")
		return
	}
	a.removeMaildirFolderIfEmpty(mb.ID, folderName)
	_, _ = a.bumpFolderModSeq(r.Context(), inboxID)
	// 有规则还会往这个文件夹搬信时，删完它下次来邮件就会被 ensureFolder 重建，
	// 用户会以为「删了又自己回来了」，所以把引用它的规则名一起返回给前端提示。
	rules := a.ruleFolderReferences(r.Context(), mb.UserID, folderName)
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "moved": len(messageIDs), "rules": rules})
}

func (a *App) ensureCustomFolder(ctx context.Context, mailboxID, name string) (string, error) {
	return a.ensureFolder(ctx, mailboxID, name)
}

func (a *App) nextCustomFolderSortOrder(ctx context.Context, mailboxID string) (int, error) {
	var maxOrder int
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(sort_order),0) FROM folders WHERE mailbox_id=? AND lower(name) NOT IN ('inbox','sent','drafts','archive','spam','trash')`, mailboxID).Scan(&maxOrder); err != nil {
		return 0, err
	}
	if maxOrder < customFolderDefaultSortOrderBase {
		maxOrder = customFolderDefaultSortOrderBase
	}
	return maxOrder + 1, nil
}

func (a *App) handleMailMessages(w http.ResponseWriter, r *http.Request) {
	access, err := a.mailboxReadAccessForRequest(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	mb := access.Mailbox
	if labelID := strings.TrimSpace(r.URL.Query().Get("labelId")); labelID != "" {
		if !a.labelBelongsToMailbox(r.Context(), labelID, mb.ID) || !a.mailboxShareCanReadLabel(r.Context(), access, labelID) {
			respondError(w, http.StatusNotFound, "label not found")
			return
		}
		a.respondMailMessageList(w, r, access, `m.mailbox_id=? AND EXISTS (SELECT 1 FROM message_labels ml WHERE ml.message_id=m.id AND ml.label_id=?)`, []any{mb.ID, labelID})
		return
	}
	folder := r.URL.Query().Get("folder")
	if folder == "" {
		folder = "Inbox"
	}
	if normalized, err := normalizeFolderNameForUser(folder); err != nil {
		badRequest(w, err)
		return
	} else {
		folder = normalized
	}
	// 读列表不能顺手建文件夹：GET 必须幂等，否则任何 ?folder=xxx 都会变成
	// 一个真实的文件夹（还会绕过创建接口的校验和配额）。
	var folderID string
	err = a.db.QueryRowContext(r.Context(), `SELECT id FROM folders WHERE mailbox_id=? AND lower(name)=lower(?)`, mb.ID, folder).Scan(&folderID)
	if errors.Is(err, sql.ErrNoRows) {
		// 响应形状必须与正常列表一致：少了 totalCount 时前端分页会退化成
		// 「第 N 页」（拿不到总数），深链到已删除文件夹时尤其明显。
		respondJSON(w, http.StatusOK, map[string]any{"items": []MailMessage{}, "nextCursor": "", "totalCount": 0})
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load folder")
		return
	}
	if !a.mailboxShareCanReadFolder(r.Context(), access, folderID) {
		respondError(w, http.StatusNotFound, "folder not found")
		return
	}
	a.respondMailMessageList(w, r, access, `m.mailbox_id=? AND m.folder_id=?`, []any{mb.ID, folderID})
}

func (a *App) ownedActiveMailboxIDs(ctx context.Context, userID string) ([]string, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT mb.id FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id WHERE mb.user_id=? AND mb.status='active' AND d.status='active' ORDER BY mb.address`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// handleAllMailFolders 把当前用户各自有邮箱的文件夹按名字合并，返回合并后的未读/总数。
// 文件夹本身仍是各邮箱 Maildir 下的真实目录；这里只用于「全部邮件」视图展示与跳转。
func (a *App) handleAllMailFolders(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	if user == nil {
		respondError(w, http.StatusUnauthorized, "需要登录后才能操作")
		return
	}
	ids, err := a.ownedActiveMailboxIDs(r.Context(), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load folders")
		return
	}
	items := []MailFolder{}
	index := map[string]int{}
	for _, mailboxID := range ids {
		folders, err := a.loadMailFolderCounts(r.Context(), mailboxID, "", false)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load folders")
			return
		}
		hidden := a.hiddenExternalLocalFolderIDs(r.Context(), mailboxID)
		for _, item := range folders {
			if hidden[item.ID] {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(item.Name))
			if at, ok := index[key]; ok {
				items[at].UnreadCount += item.UnreadCount
				items[at].TotalCount += item.TotalCount
				continue
			}
			item.ID = "all:" + key
			index[key] = len(items)
			items = append(items, item)
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleAllMailLabels 聚合当前用户各自有邮箱的同名标签，计数相加。
func (a *App) handleAllMailLabels(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	if user == nil {
		respondError(w, http.StatusUnauthorized, "需要登录后才能操作")
		return
	}
	ids, err := a.ownedActiveMailboxIDs(r.Context(), user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load labels")
		return
	}
	items := []MailLabel{}
	index := map[string]int{}
	for _, mailboxID := range ids {
		labels, err := a.labelsForMailbox(r.Context(), mailboxID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to load labels")
			return
		}
		for _, item := range labels {
			key := strings.ToLower(strings.TrimSpace(item.Name))
			if at, ok := index[key]; ok {
				items[at].MessageCount += item.MessageCount
				continue
			}
			item.ID = "all:" + key
			index[key] = len(items)
			items = append(items, item)
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleAllStarredMessages 聚合当前用户所有自有邮箱的星标邮件（跨文件夹）。
func (a *App) handleAllStarredMessages(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	if user == nil {
		respondError(w, http.StatusUnauthorized, "需要登录后才能操作")
		return
	}
	where := `m.mailbox_id IN (SELECT mb.id FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id WHERE mb.user_id=? AND mb.status='active' AND d.status='active') AND m.is_starred=1`
	a.respondMailMessageListInternal(w, r, nil, where, []any{user.ID}, false, "")
}

// handleAllMailMessages 把当前用户名下所有 active 邮箱的同一文件夹合并成一个列表。
// 只聚合自有邮箱（不含共享只读邮箱）：该视图里仍允许打开/星标/删除，
// 合并只读共享箱会带来一半动作不可用的混合权限。
func (a *App) handleAllMailMessages(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	if user == nil {
		respondError(w, http.StatusUnauthorized, "需要登录后才能操作")
		return
	}
	folder := r.URL.Query().Get("folder")
	if folder == "" {
		folder = "Inbox"
	}
	if normalized, err := normalizeFolderNameForUser(folder); err != nil {
		badRequest(w, err)
		return
	} else {
		folder = normalized
	}
	if label := strings.TrimSpace(r.URL.Query().Get("label")); label != "" {
		where := `m.mailbox_id IN (SELECT mb.id FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id WHERE mb.user_id=? AND mb.status='active' AND d.status='active')` +
			` AND m.id IN (SELECT ml.message_id FROM message_labels ml JOIN mail_labels l ON l.id=ml.label_id WHERE l.mailbox_id=m.mailbox_id AND lower(l.name)=lower(?))`
		a.respondMailMessageListInternal(w, r, nil, where, []any{user.ID, label}, false, "")
		return
	}
	where := `m.mailbox_id IN (SELECT mb.id FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id WHERE mb.user_id=? AND mb.status='active' AND d.status='active')` +
		` AND m.folder_id IN (SELECT f2.id FROM folders f2 JOIN mailboxes mb2 ON mb2.id=f2.mailbox_id JOIN domains d2 ON d2.id=mb2.domain_id WHERE mb2.user_id=? AND mb2.status='active' AND d2.status='active' AND lower(f2.name)=lower(?))`
	a.respondMailMessageListInternal(w, r, nil, where, []any{user.ID, user.ID, folder}, false, "")
}

func (a *App) handleMailThreads(w http.ResponseWriter, r *http.Request) {
	access, err := a.mailboxReadAccessForRequest(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	mb := access.Mailbox
	// 只共享了部分文件夹/标签时，线程列表也必须按同一范围过滤。
	shareClause, shareArgs := a.mailShareVisibilitySQL(access, "m")
	// 之前这条查询没有 LIMIT：整个邮箱的所有会话一次全取出，每行还带两个
	// 相关子查询（计数 + 取会话最新一封），几万封就是一个必超时的接口。
	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = min(parsed, 500)
		}
	}
	// 线程锚点必须也在「这个共享用户能看到的范围」里找：否则最新一封在 Sent
	// 里（未共享）就会把整个线程从共享视图里抹掉；空 thread_id 也不能互相归并。
	anchorShareClause, anchorShareArgs := a.mailShareVisibilitySQL(access, "m2")
	// 会话计数必须和列表/详情同口径：只按整个邮箱数会把没共享的 Sent / 私人
	// 文件夹里的邮件也算进「会话 N 封」，和打开后实际返回的封数对不上。
	countExpr, countArgs := a.localThreadCountExpr(access, "m")
	threadArgs := []any{mb.ID}
	threadArgs = append(threadArgs, shareArgs...)
	threadArgs = append(threadArgs, anchorShareArgs...)
	threadArgs = append(threadArgs, limit)
	// 计数表达式在 SELECT 里，占位符参数必须排在 WHERE 参数之前。
	queryArgs := append(append([]any{}, countArgs...), threadArgs...)
	rows, err := a.db.QueryContext(r.Context(), `SELECT m.id,m.mailbox_id,m.folder_id,COALESCE(f.name,''),m.message_uid,m.imap_uid,m.imap_modseq,m.message_id,COALESCE(m.thread_id,''),m.subject,m.from_addr,COALESCE(m.from_name,''),m.to_addrs,m.cc_addrs,m.bcc_addrs,m.sent_at,m.received_at,m.snippet,m.is_read,m.is_starred,m.has_attachments,m.size_bytes,substr(COALESCE(m.body_text,''),1,8000),`+countExpr+` FROM messages m LEFT JOIN folders f ON f.id=m.folder_id WHERE m.mailbox_id=? AND m.thread_id<>'' AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)`+shareClause+` AND m.id=(SELECT m2.id FROM messages m2 WHERE m2.mailbox_id=m.mailbox_id AND m2.thread_id=m.thread_id AND m2.thread_id<>'' AND NOT EXISTS (SELECT 1 FROM external_imap_messages em2 WHERE em2.local_message_id=m2.id)`+anchorShareClause+` ORDER BY m2.received_at DESC,m2.id DESC LIMIT 1) ORDER BY m.received_at DESC,m.id DESC LIMIT ?`, queryArgs...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load threads")
		return
	}
	defer rows.Close()
	items := []MailMessage{}
	for rows.Next() {
		msg, err := scanMessageSummary(rows)
		if err != nil {
			respondError(w, 500, "failed to scan threads")
			return
		}
		items = append(items, msg)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load threads")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleMailMessageThread(w http.ResponseWriter, r *http.Request) {
	msg, err := a.loadMessageForReadRequest(r, chi.URLParam(r, "id"), false)
	if err != nil {
		respondError(w, 404, "message not found")
		return
	}
	var external int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM external_imap_messages WHERE local_message_id=?`, msg.ID).Scan(&external); err != nil || external > 0 {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	if msg.ThreadID == "" {
		// thread_id 为空的历史/导入邮件不能当成一条线程，否则会把邮箱里所有无 thread 的邮件都吐出来。
		respondJSON(w, 200, map[string]any{"items": []MailMessage{*msg}})
		return
	}
	access, accessErr := a.mailboxReadAccessWithID(r, msg.MailboxID)
	if accessErr != nil {
		respondError(w, 404, "message not found")
		return
	}
	shareClause, shareArgs := a.mailShareVisibilitySQL(access, "m")
	threadArgs := append([]any{msg.MailboxID, msg.ThreadID}, shareArgs...)
	// 会话计数同样要带共享范围：否则详情页每行显示「会话 N 封」，实际返回的
	// 却是过滤后的 1 封（N 里包含没共享的 Sent/私人文件夹）。
	countExpr, countArgs := a.localThreadCountExpr(access, "m")
	query := `SELECT m.id,m.mailbox_id,m.folder_id,COALESCE(f.name,''),m.message_uid,m.imap_uid,m.imap_modseq,m.message_id,COALESCE(m.thread_id,''),m.subject,m.from_addr,COALESCE(m.from_name,''),m.to_addrs,m.cc_addrs,m.bcc_addrs,m.sent_at,m.received_at,m.snippet,m.is_read,m.is_starred,m.has_attachments,m.size_bytes,substr(COALESCE(m.body_text,''),1,8000),` + countExpr + ` FROM messages m LEFT JOIN folders f ON f.id=m.folder_id WHERE m.mailbox_id=? AND m.thread_id=? AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)` + shareClause + ` ORDER BY m.received_at,m.id`
	rows, err := a.db.QueryContext(r.Context(), query, append(append([]any{}, countArgs...), threadArgs...)...)
	if err != nil {
		respondError(w, 500, "failed to load thread")
		return
	}
	defer rows.Close()
	items := []MailMessage{}
	for rows.Next() {
		item, e := scanMessageSummary(rows)
		if e != nil {
			respondError(w, 500, "failed to scan thread")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load thread")
		return
	}
	respondJSON(w, 200, map[string]any{"items": items})
}

func (a *App) handleStarredMessages(w http.ResponseWriter, r *http.Request) {
	access, err := a.mailboxReadAccessForRequest(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	if !access.Owner && access.Scope == "custom" && !access.IncludeStarred {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	// 星标是跨来源的一个口径：外部账号导入/直连的邮件被加星后也必须出现在这里，
	// 否则用户在外部视图里点的星在「星标邮件」里找不到。
	a.respondMailMessageListInternal(w, r, access, `m.mailbox_id=? AND m.is_starred=1`, []any{access.Mailbox.ID}, true, "")
}

func (a *App) respondMailMessageList(w http.ResponseWriter, r *http.Request, access *mailboxReadAccess, where string, args []any) {
	a.respondMailMessageListInternal(w, r, access, where, args, false, "")
}

func (a *App) respondMailMessageListInternal(w http.ResponseWriter, r *http.Request, access *mailboxReadAccess, where string, args []any, includeExternal bool, externalAccountID string) {
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("filter"))) {
	case "unread":
		where += ` AND m.is_read=0`
	case "starred":
		where += ` AND m.is_starred=1`
	case "attachments":
		where += ` AND m.has_attachments=1`
	}
	if !includeExternal {
		where += ` AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)`
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	cursorReceivedAt, cursorID, offset, err := parseMessageListCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		badRequest(w, err)
		return
	}
	limit, err := mailMessagePageLimit(r)
	if err != nil {
		badRequest(w, err)
		return
	}

	if q != "" {
		if err := validateMessageSearchQuery(q); err != nil {
			badRequest(w, err)
			return
		}
		// 只含引号/空白的查询解析后没有任何词，不能静默退化成「无过滤」返回全部邮件（BUG-002）。
		if len(messageFTSTerms(q)) == 0 {
			badRequest(w, errors.New("search query is empty"))
			return
		}
		if a.canUseMessageFTS(q) {
			// 附件名子查询必须与 FTS 结果合并成一个 IN 子查询：写成
			// 「rowid IN (FTS) OR EXISTS(attachments)」会让 SQLite 放弃 FTS
			// 索引驱动，退化成整箱扫描。
			where += ` AND m.id IN (SELECT id FROM messages WHERE rowid IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?) UNION SELECT sa.message_id FROM attachments sa WHERE LOWER(sa.filename) LIKE LOWER(?) ESCAPE '\')`
			args = append(args, messageFTSLiteralQuery(q, webmailSearchColumns), "%"+escapeLike(q)+"%")
		} else {
			where += ` AND (LOWER(m.subject) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.from_addr) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.from_name) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.to_addrs) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.cc_addrs) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.bcc_addrs) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.recipient_addr) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.snippet) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.body_text) LIKE LOWER(?) ESCAPE '\' OR EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND LOWER(sa.filename) LIKE LOWER(?) ESCAPE '\'))`
			like := "%" + escapeLike(q) + "%"
			args = append(args, like, like, like, like, like, like, like, like, like, like)
		}
	}
	if value := strings.TrimSpace(r.URL.Query().Get("from")); value != "" {
		where += ` AND (LOWER(m.from_addr) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.from_name) LIKE LOWER(?) ESCAPE '\')`
		like := "%" + escapeLike(value) + "%"
		args = append(args, like, like)
	}
	if value := strings.TrimSpace(r.URL.Query().Get("to")); value != "" {
		where += ` AND (LOWER(m.to_addrs) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.cc_addrs) LIKE LOWER(?) ESCAPE '\' OR LOWER(m.bcc_addrs) LIKE LOWER(?) ESCAPE '\')`
		like := "%" + escapeLike(value) + "%"
		args = append(args, like, like, like)
	}
	if value := strings.TrimSpace(r.URL.Query().Get("subject")); value != "" {
		where += ` AND LOWER(m.subject) LIKE LOWER(?) ESCAPE '\'`
		args = append(args, "%"+escapeLike(value)+"%")
	}
	if value := strings.TrimSpace(r.URL.Query().Get("attachment")); value != "" {
		where += ` AND EXISTS (SELECT 1 FROM attachments sa WHERE sa.message_id=m.id AND LOWER(sa.filename) LIKE LOWER(?) ESCAPE '\')`
		args = append(args, "%"+escapeLike(value)+"%")
	}
	if value := strings.TrimSpace(r.URL.Query().Get("after")); value != "" {
		if _, err := time.Parse("2006-01-02", value); err != nil {
			badRequest(w, fmt.Errorf("invalid after date"))
			return
		}
		// received_at 是 RFC3339Nano（可能带小数秒）。边界若写成 "…T00:00:00Z"，
		// 字典序上 "…00:00:00.250Z" < "…00:00:00Z"（'.' < 'Z'），当天第一秒
		// 的邮件会被 >= 漏掉。补足 9 位小数让两种形态可比较。
		where += ` AND m.received_at>=?`
		args = append(args, value+"T00:00:00.000000000Z")
	}
	if value := strings.TrimSpace(r.URL.Query().Get("before")); value != "" {
		if _, err := time.Parse("2006-01-02", value); err != nil {
			badRequest(w, fmt.Errorf("invalid before date"))
			return
		}
		where += ` AND m.received_at<?`
		args = append(args, value+"T00:00:00.000000000Z")
	}
	countWhere := where
	countArgs := append([]any(nil), args...)
	var totalCount int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM messages m WHERE `+countWhere, countArgs...).Scan(&totalCount); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to count messages")
		return
	}
	if cursorReceivedAt != "" {
		where += ` AND (m.received_at,m.id) < (?,?)`
		args = append(args, cursorReceivedAt, cursorID)
	}
	args = append(args, limit+1)
	// 会话计数必须与 /thread 接口同一口径：本地视图只数本地自有邮件，
	// 外部视图只数同一账号导入的副本。以前无条件数全部 messages，
	// 本地会话里混入外部导入件时行上的「会话 N 封」会比详情页多。
	threadCountExpr, threadCountArgs := a.localThreadCountExpr(access, "m")
	if includeExternal {
		if externalAccountID != "" {
			threadCountExpr = `(CASE WHEN m.thread_id='' THEN 0 ELSE (SELECT COUNT(*) FROM messages mtt WHERE mtt.mailbox_id=m.mailbox_id AND mtt.thread_id=m.thread_id AND EXISTS (SELECT 1 FROM external_imap_messages emt WHERE emt.local_message_id=mtt.id AND emt.account_id IN (SELECT em2.account_id FROM external_imap_messages em2 WHERE em2.local_message_id=m.id))) END)`
			threadCountArgs = nil
		} else {
			// 星标视图是本地行与外部导入镜像混在一起的：纯本地星标行没有 em2
			// 映射，沿用外部口径会把会话数数成 0。这里按行是否带导入镜像二选一：
			// 带镜像只数同一账号的副本，不带镜像按本地口径数（排除导入件）。
			shareClause, shareArgs := a.mailShareVisibilitySQL(access, "mtt")
			threadCountExpr = `(CASE WHEN m.thread_id='' THEN 0 ELSE (SELECT COUNT(*) FROM messages mtt WHERE mtt.mailbox_id=m.mailbox_id AND mtt.thread_id=m.thread_id` + shareClause + ` AND ((EXISTS (SELECT 1 FROM external_imap_messages em2 WHERE em2.local_message_id=m.id) AND EXISTS (SELECT 1 FROM external_imap_messages emt WHERE emt.local_message_id=mtt.id AND emt.account_id IN (SELECT em2.account_id FROM external_imap_messages em2 WHERE em2.local_message_id=m.id))) OR (NOT EXISTS (SELECT 1 FROM external_imap_messages em2 WHERE em2.local_message_id=m.id) AND NOT EXISTS (SELECT 1 FROM external_imap_messages emt WHERE emt.local_message_id=mtt.id)))) END)`
			threadCountArgs = shareArgs
		}
	}
	query := `SELECT m.id,m.mailbox_id,m.folder_id,COALESCE(f.name,''),m.message_uid,m.imap_uid,m.imap_modseq,m.message_id,COALESCE(m.thread_id,''),m.subject,m.from_addr,COALESCE(m.from_name,''),m.to_addrs,m.cc_addrs,m.bcc_addrs,m.sent_at,m.received_at,m.snippet,m.is_read,m.is_starred,m.has_attachments,m.size_bytes,substr(COALESCE(m.body_text,''),1,8000),` + threadCountExpr + `
		FROM messages m LEFT JOIN folders f ON f.id=m.folder_id WHERE ` + where + ` ORDER BY m.received_at DESC,m.id DESC LIMIT ?`
	if offset > 0 {
		query += ` OFFSET ?`
		args = append(args, offset)
	}
	rows, err := a.db.QueryContext(r.Context(), query, append(append([]any{}, threadCountArgs...), args...)...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load messages")
		return
	}
	defer rows.Close()
	items := []MailMessage{}
	for rows.Next() {
		msg, err := scanMessageSummary(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan messages")
			return
		}
		msg.ExternalAccountID = externalAccountID
		items = append(items, msg)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load messages")
		return
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next = encodeMessageListCursor(last.ReceivedAt, last.ID)
	}
	if err := a.attachLabelsToMessages(r.Context(), items); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load labels")
		return
	}
	if access != nil && !access.Owner && access.Scope == "custom" {
		for i := range items {
			visible := items[i].Labels[:0]
			for _, label := range items[i].Labels {
				if a.mailboxShareCanReadLabel(r.Context(), access, label.ID) {
					visible = append(visible, label)
				}
			}
			items[i].Labels = visible
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next, "totalCount": totalCount})
}

func (a *App) handleMailLabels(w http.ResponseWriter, r *http.Request) {
	access, err := a.mailboxReadAccessForRequest(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	labels, err := a.labelsForMailbox(r.Context(), access.Mailbox.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load labels")
		return
	}
	if !access.Owner && access.Scope == "custom" {
		visible := labels[:0]
		for _, label := range labels {
			if a.mailboxShareCanReadLabel(r.Context(), access, label.ID) {
				visible = append(visible, label)
			}
		}
		labels = visible
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": labels})
}

func (a *App) handleReorderMailLabels(w http.ResponseWriter, r *http.Request) {
	mb, err := a.mailboxForCurrentUser(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	var req struct {
		LabelIDs []string `json:"labelIds"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	seen := map[string]bool{}
	ids := make([]string, 0, len(req.LabelIDs))
	for _, id := range req.LabelIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			badRequest(w, errors.New("invalid label order"))
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		badRequest(w, errors.New("labelIds is required"))
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT id FROM mail_labels WHERE mailbox_id=? ORDER BY sort_order,created_at,id`, mb.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load labels")
		return
	}
	valid := map[string]bool{}
	existingOrder := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to scan labels")
			return
		}
		valid[id] = true
		existingOrder = append(existingOrder, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		respondError(w, http.StatusInternalServerError, "failed to scan labels")
		return
	}
	_ = rows.Close()
	for _, id := range ids {
		if !valid[id] {
			badRequest(w, errors.New("invalid label order"))
			return
		}
	}
	// 请求里的顺序是权威的：未列出的标签排在其后、保持原有相对顺序。只给请求里
	// 的 id 编号会让未列出的标签保留旧 sort_order，与已列出项撞号后顺序退化成
	// created_at（脚本只提交部分 id 时表现不可预测）。UI 每次都发全量，这里兜底。
	ordered := append([]string{}, ids...)
	for _, id := range existingOrder {
		if !seen[id] {
			ordered = append(ordered, id)
		}
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reorder labels")
		return
	}
	defer tx.Rollback()
	for index, id := range ordered {
		if _, err := tx.ExecContext(r.Context(), `UPDATE mail_labels SET sort_order=?,updated_at=? WHERE id=? AND mailbox_id=?`, index+1, a.now().UTC().Format(time.RFC3339Nano), id, mb.ID); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to reorder labels")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reorder labels")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleCreateMailLabel(w http.ResponseWriter, r *http.Request) {
	mb, err := a.mailboxForCurrentUser(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	var req struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	label, err := a.ensureLabel(r.Context(), mb.ID, req.Name, req.Color)
	if err != nil {
		badRequest(w, err)
		return
	}
	respondJSON(w, http.StatusCreated, label)
}

func (a *App) handleUpdateMailLabel(w http.ResponseWriter, r *http.Request) {
	mb, err := a.mailboxForCurrentUser(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	labelID := chi.URLParam(r, "id")
	if labelID == "" || !a.labelBelongsToMailbox(r.Context(), labelID, mb.ID) {
		respondError(w, http.StatusNotFound, "label not found")
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	name := normalizeLabelName(req.Name)
	if name == "" {
		badRequest(w, errors.New("label name is required"))
		return
	}
	var duplicate string
	err = a.db.QueryRowContext(r.Context(), `SELECT id FROM mail_labels WHERE mailbox_id=? AND lower(name)=lower(?) AND id<>?`, mb.ID, name, labelID).Scan(&duplicate)
	if err == nil {
		respondError(w, http.StatusConflict, "label name already exists")
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusInternalServerError, "failed to check label name")
		return
	}
	result, err := a.db.ExecContext(r.Context(), `UPDATE mail_labels SET name=?,updated_at=? WHERE id=? AND mailbox_id=?`, name, a.now().UTC().Format(time.RFC3339Nano), labelID, mb.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update label")
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		respondError(w, http.StatusNotFound, "label not found")
		return
	}
	var label MailLabel
	if err := a.db.QueryRowContext(r.Context(), `SELECT id,mailbox_id,name,color,sort_order FROM mail_labels WHERE id=? AND mailbox_id=?`, labelID, mb.ID).Scan(&label.ID, &label.MailboxID, &label.Name, &label.Color, &label.SortOrder); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load label")
		return
	}
	respondJSON(w, http.StatusOK, label)
}

func (a *App) handleDeleteMailLabel(w http.ResponseWriter, r *http.Request) {
	mb, err := a.mailboxForCurrentUser(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	labelID := chi.URLParam(r, "id")
	if labelID == "" {
		badRequest(w, fmt.Errorf("label id is required"))
		return
	}
	ctx := r.Context()
	if !a.labelBelongsToMailbox(ctx, labelID, mb.ID) {
		respondError(w, http.StatusNotFound, "label not found")
		return
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to begin transaction")
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM message_labels WHERE label_id = ?", labelID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to remove label associations")
		return
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM mail_labels WHERE id=? AND mailbox_id=?`, labelID, mb.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete label")
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		respondError(w, http.StatusNotFound, "label not found")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to commit transaction")
		return
	}
	labels, err := a.labelsForMailbox(ctx, mb.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load labels")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"labels": labels})
}

func (a *App) handleAddMessageLabel(w http.ResponseWriter, r *http.Request) {
	msg, err := a.loadMessageForRequest(r, chi.URLParam(r, "id"), false)
	if err != nil {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	// 外部邮箱导入件只在外部视图里出现，标签视图按设计排除导入件；给它们打标签
	// 会变成「行上有色点、点标签却 0 封、计数又算进去」。详情接口早已对导入件
	// 返回 404，这里用同一口径拒绝，前端也已在外部视图隐藏标签入口。
	if external, err := a.messageIsExternalImport(r.Context(), msg.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load message")
		return
	} else if external {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	var req struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	label, err := a.ensureLabel(r.Context(), msg.MailboxID, req.Name, req.Color)
	if err != nil {
		badRequest(w, err)
		return
	}
	query := insertIgnoreSQL(databaseDriverSQLite, `INSERT INTO message_labels(message_id,label_id,created_at) VALUES(?,?,?)`, `(message_id,label_id)`)
	_, err = a.db.ExecContext(r.Context(), query, msg.ID, label.ID, a.now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to add label")
		return
	}
	labels, err := a.labelsForMessage(r.Context(), msg.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load labels")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"labels": labels})
}

func (a *App) handleRemoveMessageLabel(w http.ResponseWriter, r *http.Request) {
	msg, err := a.loadMessageForRequest(r, chi.URLParam(r, "id"), false)
	if err != nil {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	if external, err := a.messageIsExternalImport(r.Context(), msg.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load message")
		return
	} else if external {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	labelID := strings.TrimSpace(chi.URLParam(r, "labelID"))
	if strings.HasPrefix(labelID, "all:") {
		// 「全部邮件」聚合标签列表里的 ID 是合成 ID「all:标签名」，按标签名删除
		// 这封邮件在自己所属邮箱下的真实标签关联。
		labelName := strings.TrimSpace(strings.TrimPrefix(labelID, "all:"))
		if labelName == "" {
			badRequest(w, errors.New("label name is required"))
			return
		}
		if _, err := a.db.ExecContext(r.Context(), `DELETE FROM message_labels WHERE message_id=? AND label_id IN (SELECT id FROM mail_labels WHERE mailbox_id=? AND lower(name)=lower(?))`, msg.ID, msg.MailboxID, labelName); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to remove label")
			return
		}
	} else {
		if !a.labelBelongsToMailbox(r.Context(), labelID, msg.MailboxID) {
			respondError(w, http.StatusNotFound, "label not found")
			return
		}
		if _, err := a.db.ExecContext(r.Context(), `DELETE FROM message_labels WHERE message_id=? AND label_id=?`, msg.ID, labelID); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to remove label")
			return
		}
	}
	labels, err := a.labelsForMessage(r.Context(), msg.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load labels")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"labels": labels})
}

func (a *App) handleMailMessage(w http.ResponseWriter, r *http.Request) {
	msg, err := a.loadMessageForReadRequest(r, chi.URLParam(r, "id"), true)
	if err != nil {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	if external, err := a.messageIsExternalImport(r.Context(), msg.ID); err != nil || external {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	access, err := a.mailboxReadAccessWithID(r, msg.MailboxID)
	if err != nil {
		// 权限查询失败时不能落进下面的「无限制」分支：那样会把共享明确禁止的
		// 附件文件名/大小/cid 照样返回。
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	// 共享里关掉附件下载（allowAttachments=false）时，详情也不能回附件
	// 文件名/大小/cid：文件名经常就是合同号、账单号这些敏感信息，下载 404
	// 但元数据照发等于把「里面有这些文件」也给了对方。
	if access != nil && !access.Owner && !access.AllowAttachments {
		msg.Attachments = []Attachment{}
	}
	if access != nil && access.Owner && r.URL.Query().Get("markRead") != "0" && !msg.IsRead && userHasPermission(currentUser(r), PermissionMailOrganize) {
		read := true
		// 只有 maildir 侧真的写成功（或本来就没有磁盘副本）才把库里标成已读：
		// 反过来做的话，rename 失败会让库显示已读、文件仍缺 S 标志，下一轮
		// maildir 同步按文件名把它翻回未读——用户看到的就是「点了已读又变未读」。
		if err := a.updateMessageMaildirFlags(r.Context(), msg.ID, &read, nil); err != nil {
			a.log.Warn("failed to update maildir read flag", "message_id", msg.ID, "error", err)
			respondJSON(w, http.StatusOK, msg)
			return
		}
		var dbErr error
		if modSeq, err := a.updateMessageModSeq(r.Context(), msg.ID, msg.FolderID); err == nil && modSeq > 0 {
			_, dbErr = a.db.ExecContext(r.Context(), `UPDATE messages SET is_read=1, imap_modseq=?, updated_at=? WHERE id=?`, modSeq, a.now().UTC().Format(time.RFC3339Nano), msg.ID)
		} else {
			_, dbErr = a.db.ExecContext(r.Context(), `UPDATE messages SET is_read=1, updated_at=? WHERE id=?`, a.now().UTC().Format(time.RFC3339Nano), msg.ID)
		}
		// 库写失败时不能对客户端谎报已读（r10 BUG-005）。
		if dbErr != nil {
			a.log.Warn("failed to persist read flag", "message_id", msg.ID, "error", dbErr)
		} else {
			msg.IsRead = true
		}
	}
	respondJSON(w, http.StatusOK, msg)
}

// messageIsExternalImport 判断这行本地邮件是不是外部邮箱导入件的镜像。
// 这类邮件只在外部视图里出现：本地详情、标签接口、标签视图都按设计把它们排除，
// 任何会留下「看不见的痕迹」的写接口都必须用同一口径。
func (a *App) messageIsExternalImport(ctx context.Context, messageID string) (bool, error) {
	if strings.TrimSpace(messageID) == "" {
		return false, nil
	}
	var count int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_messages WHERE local_message_id=?`, messageID).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

type mailComposeInput struct {
	MailboxID   string            `json:"mailboxId"`
	From        string            `json:"from"`
	FromName    string            `json:"fromName"`
	To          []string          `json:"to"`
	CC          []string          `json:"cc"`
	BCC         []string          `json:"bcc"`
	Subject     string            `json:"subject"`
	Text        string            `json:"text"`
	HTML        string            `json:"html"`
	InReplyTo   string            `json:"inReplyTo"`
	References  string            `json:"references"`
	Attachments []AttachmentInput `json:"attachments"`
	ClientToken string            `json:"clientToken"`
}

type mailDraftInput struct {
	MailboxID   string             `json:"mailboxId"`
	To          []string           `json:"to"`
	CC          []string           `json:"cc"`
	BCC         []string           `json:"bcc"`
	Subject     string             `json:"subject"`
	Text        string             `json:"text"`
	HTML        string             `json:"html"`
	InReplyTo   string             `json:"inReplyTo"`
	References  string             `json:"references"`
	Attachments *[]AttachmentInput `json:"attachments"`
	ClientToken string             `json:"clientToken"`
	// BaseModseq 是客户端打开/上次保存草稿时拿到的 imap_modseq。带上它时
	// 更新按 CAS 生效：另一个标签页先保存过就会 409，而不是后写整封覆盖先写。
	// 省略时保持旧行为（创建重试、老客户端）。
	BaseModseq *int64 `json:"baseModseq"`
}

type scheduledSendPayload struct {
	MailboxID   string            `json:"mailboxId"`
	From        string            `json:"from"`
	FromName    string            `json:"fromName"`
	To          []string          `json:"to"`
	CC          []string          `json:"cc"`
	BCC         []string          `json:"bcc"`
	Subject     string            `json:"subject"`
	Text        string            `json:"text"`
	HTML        string            `json:"html"`
	InReplyTo   string            `json:"inReplyTo"`
	References  string            `json:"references"`
	Attachments []AttachmentInput `json:"attachments"`
	DraftID     string            `json:"draftId,omitempty"`
	// 分别发送 + 定时的批次号：同一批里只有第一条排期挂 draftId，其余靠这个
	// 字段与草稿关联，删草稿时一并取消。
	BatchID string `json:"batchId,omitempty"`
}

type ScheduledSend struct {
	ID        string     `json:"id"`
	MailboxID string     `json:"mailboxId"`
	DraftID   string     `json:"draftId,omitempty"`
	Subject   string     `json:"subject"`
	To        []string   `json:"to"`
	Snippet   string     `json:"snippet"`
	SendAt    time.Time  `json:"sendAt"`
	Status    string     `json:"status"`
	Error     string     `json:"error,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	SentAt    *time.Time `json:"sentAt,omitempty"`
}

func (a *App) handleMailSend(w http.ResponseWriter, r *http.Request) {
	var req mailComposeInput
	if err := a.decodeComposeJSON(r, &req); err != nil {
		respondComposeDecodeError(w, err)
		return
	}
	mb, err := a.mailboxForCurrentUserWithID(r, req.MailboxID)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if idempotencyKey == "" {
		idempotencyKey = strings.TrimSpace(req.ClientToken)
	}
	reserved := false
	committed := false
	if idempotencyKey != "" {
		if len(idempotencyKey) > 128 || strings.ContainsAny(idempotencyKey, "\r\n") {
			badRequest(w, errors.New("invalid Idempotency-Key"))
			return
		}
		payload, _ := json.Marshal(req)
		status, replayed, err := a.reserveOpenAPISendIdempotency(r.Context(), currentUser(r).ID, idempotencyKey, hashToken(string(payload)))
		if err != nil {
			// 写信窗口整个生命周期只用一个 clientToken：响应丢失后用户改了正文再点发送，
			// 同一个键就与上次的内容不一致。给一条能照着做的中文提示，别让用户
			// 反复点到一个被前端吞成「数据已变化」的英文错误上。
			switch {
			case errors.Is(err, errIdempotencyKeyReused):
				respondError(w, http.StatusConflict, "这封邮件已用同一个发送请求发过一次，本次内容与上次不同。如需按现在的内容再发一封，请关闭写信窗口重新打开后再发送；如果只是想确认上次是否发出，请到「已发送」查看。")
			case errors.Is(err, errIdempotencyKeyInProgress):
				respondError(w, http.StatusConflict, "上一封邮件还在发送中，请稍后在发送队列确认结果再重试。")
			default:
				respondError(w, http.StatusConflict, err.Error())
			}
			return
		}
		if replayed {
			msg, err := a.messageByID(r.Context(), status.MessageID, true)
			if err != nil {
				respondError(w, http.StatusNotFound, "sent message not found")
				return
			}
			respondJSON(w, http.StatusOK, msg)
			return
		}
		reserved = true
		defer func() {
			if reserved && !committed {
				// 不随请求取消，但必须限时，避免 SQLite busy 时挂住处理协程（BUG-042）。
				cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
				defer cancel()
				if _, err := a.db.ExecContext(cleanupCtx, `DELETE FROM send_idempotency_keys WHERE user_id=? AND idempotency_key=? AND sent_message_id=''`, currentUser(r).ID, idempotencyKey); err != nil {
					a.log.Warn("failed to release send idempotency key", "error", err)
				}
			}
		}()
	}
	msg, err := a.sendMailNow(r.Context(), currentUser(r), mb, req)
	if err != nil {
		if errors.Is(err, errMessageTooLarge) {
			respondError(w, http.StatusRequestEntityTooLarge, err.Error())
			return
		}
		if errors.Is(err, errNoRecipients) || errors.Is(err, errTooManyRecipients) || errors.Is(err, errInvalidRecipient) {
			badRequest(w, err)
			return
		}
		if errors.Is(err, errInvalidMIME) {
			a.respondComposeInputError(w, err)
			return
		}
		if errors.Is(err, errAttachmentTooLarge) || errors.Is(err, errTooManyAttachments) {
			badRequest(w, err)
			return
		}
		if errors.Is(err, errSMTPRateLimited) {
			respondError(w, http.StatusTooManyRequests, err.Error())
			return
		}
		if errors.Is(err, errSenderNotAuthorized) {
			respondError(w, http.StatusForbidden, err.Error())
			return
		}
		if errors.Is(err, errMailboxQuotaExceeded) {
			respondError(w, http.StatusInsufficientStorage, err.Error())
			return
		}
		if errors.Is(err, errSendQueueInFlight) {
			respondError(w, http.StatusConflict, "同一封邮件正在投递中，请稍后重发")
			return
		}
		a.log.Error("request failed", "handler", "send message", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to send message")
		return
	}
	if reserved {
		var queueID string
		if err := a.db.QueryRowContext(r.Context(), `SELECT COALESCE((SELECT id FROM send_queue WHERE sent_message_id=? ORDER BY created_at DESC,id DESC LIMIT 1),'')`, msg.ID).Scan(&queueID); err != nil {
			a.log.Warn("failed to resolve send queue for idempotency key", "message", msg.ID, "error", err)
		}
		a.finalizeOpenAPISendIdempotency(r.Context(), currentUser(r).ID, idempotencyKey, msg.ID, queueID)
		committed = true
	}
	respondJSON(w, http.StatusCreated, msg)
}

var errNoRecipients = errors.New("at least one recipient is required")

// maxRecipientsPerMessage bounds a single send.
//
// Without it one message could carry thousands of recipients while consuming a
// single unit of the SMTP quota, which both defeats the quota and turns the local
// delivery loop into an amplifier: every local recipient costs an insertMessage plus
// a Maildir write.
const maxRecipientsPerMessage = 100

// maxScheduledBatchRows 是「分别发送 + 定时」单批的收件人上限。每行都带一份
// 完整附件 payload，批次越大存储与内存放大越明显。
const maxScheduledBatchRows = 50

var errTooManyRecipients = errors.New("too many recipients")
var errInvalidMIME = errors.New("invalid mime message")

// normalizeMailSubject：R6 BUG-005，Subject 中的 CR/LF 及其他 C0/DEL 控制字符
// 替换为空格后再入库与建 MIME，避免下游（IMAP ENVELOPE、导出、通知）二次注入。
func normalizeMailSubject(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

// respondComposeInputError 统一发送/草稿/定时发送的输入错误响应。R6 BUG-004：
// errInvalidMIME 包裹的是解码器原始报错，只写日志，客户端收到固定文案。
func (a *App) respondComposeInputError(w http.ResponseWriter, err error) {
	if errors.Is(err, errInvalidMIME) {
		a.log.Warn("invalid compose input", "error", err)
		respondError(w, http.StatusBadRequest, "附件内容编码无效")
		return
	}
	badRequest(w, err)
}

var errAttachmentTooLarge = errors.New("attachment size exceeds permission limit")
var errSMTPRateLimited = errors.New("smtp send rate limit exceeded")
var errSenderNotAuthorized = errors.New("sender address is not authorized")
var errMailboxQuotaExceeded = errors.New("mailbox quota exceeded")

func (a *App) sendMailNow(ctx context.Context, user *User, mb *Mailbox, req mailComposeInput) (*MailMessage, error) {
	return a.sendMailWithSource(ctx, user, mb, req, sendSourceWebmail)
}

func (a *App) sendMailWithSource(ctx context.Context, user *User, mb *Mailbox, req mailComposeInput, source string) (*MailMessage, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		source = sendSourceWebmail
	}
	if err := validateAttachmentLimit(req.Attachments, userLimits(user)); err != nil {
		return nil, err
	}
	to, err := dedupeRecipientAddressesStrict(req.To)
	if err != nil {
		return nil, err
	}
	cc, err := dedupeRecipientAddressesStrict(req.CC)
	if err != nil {
		return nil, err
	}
	bcc, err := dedupeRecipientAddressesStrict(req.BCC)
	if err != nil {
		return nil, err
	}
	req.To, req.CC, req.BCC = to, cc, bcc
	allRecipients := append(append([]string{}, req.To...), append(req.CC, req.BCC...)...)
	if len(allRecipients) == 0 {
		return nil, errNoRecipients
	}
	if len(allRecipients) > maxRecipientsPerMessage {
		return nil, fmt.Errorf("%w: max %d", errTooManyRecipients, maxRecipientsPerMessage)
	}
	deliveryPlan, err := a.resolveLocalDelivery(ctx, allRecipients)
	if err != nil {
		return nil, err
	}
	if len(deliveryPlan.Missing) > 0 {
		return nil, fmt.Errorf("%w: 收件人无有效去处 (%s)", errInvalidRecipient, strings.Join(deliveryPlan.Missing, ", "))
	}
	if strings.TrimSpace(a.config().SMTPHost) == "" && len(deliveryPlan.External) > 0 {
		return nil, fmt.Errorf("%w: 未配置中继，无法投递外域收件人 (%s)", errInvalidRecipient, strings.Join(deliveryPlan.External, ", "))
	}
	req.Subject = normalizeMailSubject(req.Subject)
	if strings.TrimSpace(req.Subject) == "" {
		req.Subject = "(no subject)"
	}
	req.HTML = a.policy.Sanitize(req.HTML)
	if strings.TrimSpace(req.Text) == "" {
		req.Text = stripTags(req.HTML)
	}
	if strings.TrimSpace(req.HTML) == "" {
		req.HTML = "<p>" + htmlEscape(req.Text) + "</p>"
	}

	now := a.now().UTC()
	fromAddress, fromName, err := a.authorizedSender(ctx, mb, req.From)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.FromName) != "" && normalizeEmail(req.From) == normalizeEmail(mb.Address) {
		fromName = strings.TrimSpace(req.FromName)
	}
	// R7 BUG-004：显示名与 Subject 一样过滤 CR/LF 等控制字符后再入库、建 MIME。
	fromName = strings.TrimSpace(normalizeMailSubject(fromName))
	messageID := fmt.Sprintf("<%s@%s>", newID("msg"), strings.Split(mb.Address, "@")[1])
	req.InReplyTo = formatMessageIDHeader(req.InReplyTo)
	req.References = normalizeReferencesHeader(req.References)
	mimeBytes, err := BuildMIME(MIMEMessage{
		From: fromAddress, FromName: fromName, To: req.To, CC: req.CC, BCC: req.BCC, Subject: req.Subject, Text: req.Text, HTML: req.HTML, MessageID: messageID, InReplyTo: req.InReplyTo, References: req.References, Date: now, Attachments: req.Attachments,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidMIME, err)
	}
	if err := validateOutboundMessageSize(*a.config(), int64(len(mimeBytes))); err != nil {
		return nil, err
	}

	sentFolderID, err := a.ensureFolder(ctx, mb.ID, "Sent")
	if err != nil {
		return nil, fmt.Errorf("failed to load sent folder: %w", err)
	}
	base := storedMessage{MailboxID: mb.ID, FolderID: sentFolderID, MessageUID: newID("uid"), MessageID: messageID, InReplyTo: req.InReplyTo, References: req.References, Subject: req.Subject, From: fromAddress, FromName: fromName, To: req.To, CC: req.CC, BCC: req.BCC, SentAt: now, ReceivedAt: now, Snippet: snippetFrom(req.Text, req.HTML), BodyText: req.Text, BodyHTML: req.HTML, IsRead: true}
	sentID, err := a.insertMessage(ctx, base, req.Attachments)
	if err != nil {
		return nil, fmt.Errorf("failed to store sent message: %w", err)
	}
	if err := a.writeRawMessageToMaildir(ctx, sentID, privateMIMECopy(mimeBytes, req.BCC), false); err != nil {
		a.deleteMessage(context.WithoutCancel(ctx), sentID)
		return nil, fmt.Errorf("failed to store sent message in maildir: %w", err)
	}
	// 配额在真的存下来之后才扣：以前先扣再建 MIME，配额已满的尝试也会烧掉
	// 一次每日额度，几次之后连正常发信都被限速挡住。
	// 未配置中继时外部收件人无法投递，不能返回成功后静默丢弃（BUG-013）。
	if strings.TrimSpace(a.config().SMTPHost) == "" {
		_, unknown, lerr := a.localRecipientTargets(ctx, allRecipients)
		if lerr != nil {
			a.deleteMessage(context.WithoutCancel(ctx), sentID)
			return nil, lerr
		}
		// 本地域下的未注册地址交给 catch-all 处理，只有非本地域才算外部收件人。
		var external []string
		for _, addr := range unknown {
			var n int
			if derr := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM domains WHERE name=? AND status='active'`, normalizeDomain(domainPart(addr))).Scan(&n); derr != nil {
				a.deleteMessage(context.WithoutCancel(ctx), sentID)
				return nil, derr
			}
			if n == 0 {
				external = append(external, addr)
			}
		}
		if len(external) > 0 {
			a.deleteMessage(context.WithoutCancel(ctx), sentID)
			return nil, fmt.Errorf("%w: external delivery is not configured (%s)", errInvalidRecipient, strings.Join(external, ", "))
		}
	}
	chargeID, err := a.recordSMTPRate(ctx, user, mb, len(allRecipients))
	if err != nil {
		a.deleteMessage(context.WithoutCancel(ctx), sentID)
		return nil, err
	}
	// 补偿步骤不能绑在请求 ctx 上：客户端在扣额度/写入 Sent 之后断开时 ctx 已取消，
	// 按 ctx 回滚会静默失败，额度被白扣、Sent 副本和重试重复都留了下来。
	cleanupCtx := context.WithoutCancel(ctx)
	// 先入队再发 send.accepted：反过来的话 enqueue 失败时，外部消费者已经
	// 收到「已接受」却永远等不到终态事件。
	// 决策5：本站地址本地投递，其余地址（含别名指向的外域目的地）整封入队走 SMTP。
	localRcpts := []string{}
	for _, addr := range allRecipients {
		local, classifyErr := a.localDomainIsActive(ctx, addr)
		if classifyErr != nil {
			a.releaseSMTPRateCharge(cleanupCtx, chargeID)
			a.deleteMessage(cleanupCtx, sentID)
			return nil, classifyErr
		}
		if local {
			localRcpts = append(localRcpts, addr)
		}
	}
	externalRcpts := deliveryPlan.External
	var queueID string
	if len(externalRcpts) > 0 {
		queueID, err = a.enqueueSend(ctx, sendQueueInput{UserID: user.ID, MailboxID: mb.ID, SentMessageID: sentID, MessageID: messageID, Source: source, MailFrom: fromAddress, HeaderFrom: fromAddress, Recipients: externalRcpts, MIMEBytes: mimeBytes, Now: now})
	}
	if err != nil {
		// 信根本没进队列，这次额度也退回去，否则重试几次就把当天额度烧光。
		a.releaseSMTPRateCharge(cleanupCtx, chargeID)
		a.deleteMessage(cleanupCtx, sentID)
		a.recordSendAudit(cleanupCtx, sendAuditFailed, sendQueueStatusFailed, sendAuditInput{UserID: user.ID, MailboxID: mb.ID, SentMessageID: sentID, Source: source, MailFrom: fromAddress, HeaderFrom: fromAddress, Recipients: allRecipients, Error: "failed to enqueue delivery"})
		return nil, fmt.Errorf("failed to enqueue delivery: %w", err)
	}
	a.recordSendAudit(ctx, sendAuditAccepted, sendQueueStatusQueued, sendAuditInput{QueueID: queueID, UserID: user.ID, MailboxID: mb.ID, SentMessageID: sentID, Source: source, MailFrom: fromAddress, HeaderFrom: fromAddress, Recipients: allRecipients})

	if len(localRcpts) > 0 && (len(deliveryPlan.Targets) > 0 || len(deliveryPlan.Unknown) > 0) {
		if err := a.deliverLocalRecipients(ctx, sentID, localRcpts, base, req.Attachments); err != nil {
			// 这时 Sent 副本和队列行都已经落库了，再返回 500 会让客户端重发，
			// 结果是第二份 Sent 副本 + 第二次投递。失败交给 local_delivery_jobs 重试。
			a.log.Warn("local delivery failed, left to retry worker", "message", sentID, "error", err)
		}
	}

	// 读回详情不能绑在请求 ctx 上：信已入队，客户端断开会取消 ctx，旧写法
	// `msg, _ :=` 于是把 nil 当成功返回 —— webmail 拿到 201+null，OpenAPI
	// 直接解引用 panic。用脱钩的 ctx 重读，读不到就用刚写下的字段兜底。
	msg, err := a.messageByID(context.WithoutCancel(ctx), sentID, true)
	if err != nil {
		if a.log != nil {
			a.log.Warn("failed to reload sent message", "message", sentID, "error", err)
		}
		return sentMessageFallback(base, sentID), nil
	}
	return msg, nil
}

// sentMessageFallback builds the response for a message that was stored but
// could not be re-read, so a successful send never returns a null body.
func sentMessageFallback(base storedMessage, id string) *MailMessage {
	return &MailMessage{
		ID:             id,
		MailboxID:      base.MailboxID,
		FolderID:       base.FolderID,
		Folder:         "Sent",
		MessageUID:     base.MessageUID,
		MessageID:      base.MessageID,
		ThreadID:       base.ThreadID,
		InReplyTo:      base.InReplyTo,
		References:     base.References,
		Subject:        base.Subject,
		From:           base.From,
		FromName:       base.FromName,
		ReplyTo:        base.ReplyTo,
		To:             base.To,
		CC:             base.CC,
		BCC:            base.BCC,
		SentAt:         base.SentAt,
		ReceivedAt:     base.ReceivedAt,
		Snippet:        base.Snippet,
		BodyText:       base.BodyText,
		BodyHTML:       base.BodyHTML,
		IsRead:         true,
		SizeBytes:      int64(len(base.BodyText) + len(base.BodyHTML)),
		Authentication: base.Authentication,
	}
}

func userLimits(user *User) PermissionLimits {
	if user == nil {
		return defaultPermissionLimits()
	}
	return user.Limits
}

// maxAttachmentsPerMessage bounds how many parts one message may carry.
//
// The size limit is per attachment, so without a count bound a single request could
// carry thousands of tiny files, each costing a MIME part, an attachments row and a
// file on disk.
const maxAttachmentsPerMessage = 20

var errTooManyAttachments = errors.New("too many attachments")

// composeRequestBodyLimit derives a compose endpoint's request body cap from the
// sender's attachment allowance instead of always using the global ceiling.
//
// base64 inflates by 4/3 and a message may carry up to maxAttachmentsPerMessage parts,
// so that is the bound, plus 1 MB for headers and both bodies. An unlimited attachment
// allowance keeps the global ceiling, and so does any computed value above it.
func composeRequestBodyLimit(limits PermissionLimits) int64 {
	limitBytes := attachmentLimitBytes(limits)
	if limitBytes <= 0 {
		return maxJSONRequestBodyBytes
	}
	limit := limitBytes/3*4*maxAttachmentsPerMessage + 1<<20
	if limit <= 0 || limit > maxJSONRequestBodyBytes {
		return maxJSONRequestBodyBytes
	}
	return limit
}

func (a *App) decodeComposeJSON(r *http.Request, dst any) error {
	return decodeJSONWithLimit(r, dst, composeRequestBodyLimit(userLimits(currentUser(r))))
}

// respondComposeDecodeError 请求体超限回 413 固定文案，其余按 400 处理。
func respondComposeDecodeError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		respondError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	badRequest(w, err)
}

// openAttachmentUnderRoot 通过 os.Root 打开附件，校验与打开之间路径被替换成
// 指向根外的符号链接时也无法逃逸（消除 TOCTOU）。
func openAttachmentUnderRoot(rootDir, path string) (*os.File, error) {
	rel, ok, err := pathRelUnderRoot(rootDir, path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, os.ErrNotExist
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(rel)
}

func validateAttachmentLimit(attachments []AttachmentInput, limits PermissionLimits) error {
	if len(attachments) > maxAttachmentsPerMessage {
		return fmt.Errorf("%w: max %d", errTooManyAttachments, maxAttachmentsPerMessage)
	}
	limitBytes := attachmentLimitBytes(limits)
	// 请求体 64MB（base64 后），解码上限约 48MB。逐封只查单附件的话，
	// 多封大附件会在 decodeJSON 里以「body too large」失败，用户
	// 看不到是哪条限制。这里按解码后总量提前给明确错误；发送策略的
	// 硬上限仍是整封编码后 35MB（validateOutboundMessageSize，返回 413）。
	const maxTotalDecodedAttachmentBytes int64 = 45 << 20
	var totalBytes int64
	for i := range attachments {
		// Reject from the encoded length first. base64 expands by 4/3 plus padding, so
		// anything longer than that bound cannot fit under the limit once decoded, and
		// checking it here avoids materialising an oversized attachment in memory just
		// to refuse it. Requests are capped at 64 MB, far above the 25 MB default.
		if limitBytes > 0 && int64(len(attachments[i].ContentBase64)) > limitBytes/3*4+16 {
			return fmt.Errorf("%w: max %d MB", errAttachmentTooLarge, limits.MaxAttachmentMB)
		}
		decoded, err := attachments[i].contentBytes()
		if err != nil {
			return fmt.Errorf("%w: %v", errInvalidMIME, err)
		}
		if limitBytes > 0 && int64(len(decoded)) > limitBytes {
			return fmt.Errorf("%w: max %d MB", errAttachmentTooLarge, limits.MaxAttachmentMB)
		}
		totalBytes += int64(len(decoded))
		if totalBytes > maxTotalDecodedAttachmentBytes {
			return fmt.Errorf("%w: total attachments exceed 45 MB", errAttachmentTooLarge)
		}
	}
	return nil
}

var errIMAPRateLimited = errors.New("imap rate limit exceeded")
var errPOP3RateLimited = errors.New("pop3 rate limit exceeded")

func (a *App) checkAndRecordProtocolRate(ctx context.Context, user *User, mb *Mailbox, table string, dailyLimit, minuteLimit int) error {
	if dailyLimit == 0 && minuteLimit == 0 {
		return nil
	}
	now := a.now().UTC()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := a.lockUserQuotaRowTx(ctx, tx, user.ID); err != nil {
		return err
	}
	if dailyLimit > 0 {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE user_id=? AND created_at>=?", user.ID, now.Add(-24*time.Hour).Format(time.RFC3339Nano)).Scan(&count); err != nil {
			return err
		}
		if count >= dailyLimit {
			return fmt.Errorf("daily limit %d", dailyLimit)
		}
	}
	if minuteLimit > 0 {
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE user_id=? AND created_at>=?", user.ID, now.Add(-time.Minute).Format(time.RFC3339Nano)).Scan(&count); err != nil {
			return err
		}
		if count >= minuteLimit {
			return fmt.Errorf("per-minute limit %d", minuteLimit)
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+"(id,user_id,mailbox_id,created_at) VALUES(?,?,?,?)", newID("evt"), user.ID, mb.ID, now.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

// dovecotAuthPolicyRequest includes the default attributes sent by both Dovecot
// 2.3 and 2.4, even when auth_policy_request_attributes adds custom attributes.
// Keep this protocol model local; other API requests still use decodeJSON.
type dovecotAuthPolicyRequest struct {
	Login        string `json:"login"`
	Protocol     string `json:"protocol"`
	Username     string `json:"username"`
	IP           string `json:"ip"`
	Remote       string `json:"remote"`
	DeviceID     string `json:"device_id"`
	FailType     string `json:"fail_type"`
	PasswordHash string `json:"pwhash"`
	SessionID    string `json:"session_id"`
	TLS          *bool  `json:"tls"`
	Success      *bool  `json:"success"`
	PolicyReject *bool  `json:"policy_reject"`
}

// handleAuthPolicy answers authenticated Dovecot allow/report requests. Any
// malformed request or unavailable policy state rejects authentication.
func (a *App) handleAuthPolicy(w http.ResponseWriter, r *http.Request) {
	reject := func() {
		respondJSON(w, http.StatusOK, map[string]any{"status": -1, "msg": "policy rejected"})
	}
	// Dovecot appends ?command=allow/report even to a URL containing ?key=.
	// Parse that delimiter as a query separator, without accepting duplicate or
	// conflicting commands. Do not change global URL or JSON parsing behavior.
	query, err := url.ParseQuery(strings.Replace(r.URL.RawQuery, "?command=", "&command=", 1))
	if err != nil || len(query["key"]) != 1 || len(query["command"]) != 1 {
		reject()
		return
	}
	secret := strings.TrimSpace(a.config().AuthPolicySecret)
	command := query.Get("command")
	if secret == "" || subtle.ConstantTimeCompare([]byte(query.Get("key")), []byte(secret)) != 1 || (command != "allow" && command != "report") {
		reject()
		return
	}
	// Policy requests contain only small metadata. Decode the entire bounded
	// body, including trailing bytes, so an oversized or second JSON value can
	// never become an allow response.
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	var req dovecotAuthPolicyRequest
	if err := dec.Decode(&req); err != nil {
		reject()
		return
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		reject()
		return
	}
	login := normalizeEmail(req.Login)
	if login == "" {
		login = normalizeEmail(req.Username)
	}
	if login == "" || (command == "allow" && (req.Success != nil || req.PolicyReject != nil || req.FailType != "")) {
		reject()
		return
	}
	clientIP := strings.TrimSpace(req.IP)
	if clientIP == "" {
		clientIP = strings.TrimSpace(req.Remote)
	}
	if retryAfter, err := a.checkLoginRateLimit(r.Context(), login, clientIP); err != nil || retryAfter > 0 {
		reject()
		return
	}
	if command == "report" {
		// Policy rejections are not bad-password attempts. A contradictory success
		// must not clear failures; an explicit fail_type always outweighs success.
		if req.PolicyReject != nil && *req.PolicyReject {
			reject()
			return
		}
		if (req.Success != nil && !*req.Success) || req.FailType != "" {
			_, _ = a.recordLoginFailure(r.Context(), login, clientIP)
			reject()
			return
		}
		if req.Success == nil || !*req.Success {
			reject()
			return
		}
	}
	var user *User
	var mailbox *Mailbox
	if login != "" {
		if mb, err := a.mailboxByAddress(r.Context(), login); err == nil {
			mailbox = mb
			user, _ = a.userByID(r.Context(), mb.UserID)
		}
		if user == nil {
			var passHash string
			user, passHash, _ = a.userByEmail(r.Context(), login)
			_ = passHash
		}
	}
	if user == nil || user.Disabled {
		respondJSON(w, http.StatusOK, map[string]any{"status": -1, "msg": "policy rejected"})
		return
	}
	if command == "report" {
		// A successful report must not charge another protocol attempt. Delete
		// only unlocked account history; a concurrent failure may have installed
		// a lock after the check above. IP history is never cleared by success.
		_, err := a.db.ExecContext(r.Context(), `DELETE FROM login_rate_limits
			WHERE scope=? AND subject_hash=? AND (blocked_until='' OR blocked_until<=?)`,
			loginRateLimitAccountScope, loginRateLimitHash(loginRateLimitAccountScope, login), a.now().UTC().Format(time.RFC3339Nano))
		if err != nil {
			reject()
			return
		}
		respondJSON(w, http.StatusOK, map[string]int{"status": 0})
		return
	}
	if user.Role == "admin" {
		respondJSON(w, http.StatusOK, map[string]int{"status": 0})
		return
	}
	limits := user.Limits
	switch strings.ToLower(req.Protocol) {
	case "imap":
		if limits.IMAPMinuteLimit > 0 {
			if mailbox == nil {
				err = errors.New("mailbox not found")
			} else {
				err = a.checkAndRecordProtocolRate(r.Context(), user, mailbox, "imap_events", 0, limits.IMAPMinuteLimit)
			}
		}
	case "pop3":
		if limits.POP3MinuteLimit > 0 {
			if mailbox == nil {
				err = errors.New("mailbox not found")
			} else {
				err = a.checkAndRecordProtocolRate(r.Context(), user, mailbox, "pop3_events", 0, limits.POP3MinuteLimit)
			}
		}
	}
	if err != nil {
		respondJSON(w, http.StatusOK, map[string]any{"status": -1, "msg": err.Error()})
	} else {
		respondJSON(w, http.StatusOK, map[string]int{"status": 0})
	}
}

// recordSMTPRate charges the sender's SMTP allowance for one message.
//
// recipients is the number of addresses the message carries. The daily allowance is a
// volume budget, so it is charged per recipient: charging one unit per message let a
// user with smtpDailyLimit=200 push maxRecipientsPerMessage times that many addresses
// through it, which is both a quota bypass and an outbound-spam amplifier.
//
// The per-minute allowance is deliberately still counted per message. It exists to
// throttle request rate, not volume, and operators have already configured values in
// that unit — reinterpreting them as recipients would silently make a legitimate
// 30-address send impossible under the default of 20.
// recordSMTPRate 扣一次发信额度并返回这次扣减的事件 ID（空串表示没扣：
// 管理员或未配置限额）。返回 ID 是为了让调用方在后续步骤失败时能退回额度。
func (a *App) recordSMTPRate(ctx context.Context, user *User, mb *Mailbox, recipients int) (string, error) {
	if user == nil || mb == nil || user.Role == "admin" {
		return "", nil
	}
	limits := user.Limits
	if limits.SMTPDailyLimit == 0 && limits.SMTPMinuteLimit == 0 {
		return "", nil
	}
	if recipients < 1 {
		recipients = 1
	}
	now := a.now().UTC()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := a.lockUserQuotaRowTx(ctx, tx, user.ID); err != nil {
		return "", err
	}
	if limits.SMTPDailyLimit > 0 {
		var used int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(recipients),0) FROM smtp_send_events WHERE user_id=? AND created_at>=?`, user.ID, now.Add(-24*time.Hour).Format(time.RFC3339Nano)).Scan(&used); err != nil {
			return "", err
		}
		if used+recipients > limits.SMTPDailyLimit {
			return "", fmt.Errorf("%w: daily limit %d", errSMTPRateLimited, limits.SMTPDailyLimit)
		}
	}
	if limits.SMTPMinuteLimit > 0 {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM smtp_send_events WHERE user_id=? AND created_at>=?`, user.ID, now.Add(-time.Minute).Format(time.RFC3339Nano)).Scan(&count); err != nil {
			return "", err
		}
		if count >= limits.SMTPMinuteLimit {
			return "", fmt.Errorf("%w: per-minute limit %d", errSMTPRateLimited, limits.SMTPMinuteLimit)
		}
	}
	chargeID := newID("smtp")
	if _, err := tx.ExecContext(ctx, `INSERT INTO smtp_send_events(id,user_id,mailbox_id,created_at,recipients) VALUES(?,?,?,?,?)`, chargeID, user.ID, mb.ID, now.Format(time.RFC3339Nano), recipients); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return chargeID, nil
}

// releaseSMTPRateCharge 撤销一次额度扣减：调用方在扣减之后失败（入队失败、
// 附件写盘失败等）时要退回去，否则重试几次就把当天额度烧光。
func (a *App) releaseSMTPRateCharge(ctx context.Context, chargeID string) {
	if strings.TrimSpace(chargeID) == "" {
		return
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM smtp_send_events WHERE id=?`, chargeID); err != nil {
		a.log.Warn("failed to release smtp rate charge", "charge", chargeID, "error", err)
	}
}

func (a *App) handleSaveDraft(w http.ResponseWriter, r *http.Request) {
	var req mailDraftInput
	if err := a.decodeComposeJSON(r, &req); err != nil {
		respondComposeDecodeError(w, err)
		return
	}
	mb, err := a.mailboxForCurrentUserWithID(r, req.MailboxID)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	if req.Attachments != nil {
		if err := validateAttachmentLimit(*req.Attachments, userLimits(currentUser(r))); err != nil {
			if errors.Is(err, errAttachmentTooLarge) || errors.Is(err, errTooManyAttachments) || errors.Is(err, errInvalidMIME) {
				a.respondComposeInputError(w, err)
				return
			}
			a.log.Error("request failed", "handler", "save draft", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save draft")
			return
		}
	}
	compose := mailComposeInput{MailboxID: req.MailboxID, To: req.To, CC: req.CC, BCC: req.BCC, Subject: normalizeMailSubject(req.Subject), Text: req.Text, HTML: req.HTML, InReplyTo: req.InReplyTo, References: req.References}
	// 草稿也不能静默丢弃无效收件人，否则用户填的地址无提示消失（BUG-038）。
	var invalidRecipients []string
	for _, list := range [][]string{compose.To, compose.CC, compose.BCC} {
		if _, dropped := dedupeRecipientAddressesWithDropped(list); len(dropped) > 0 {
			invalidRecipients = append(invalidRecipients, dropped...)
		}
	}
	if len(invalidRecipients) > 0 {
		badRequest(w, fmt.Errorf("invalid recipient address: %s", strings.Join(invalidRecipients, ", ")))
		return
	}
	compose.To, compose.CC, compose.BCC = dedupeEmails(compose.To), dedupeEmails(compose.CC), dedupeEmails(compose.BCC)
	compose.InReplyTo = formatMessageIDHeader(compose.InReplyTo)
	compose.References = normalizeReferencesHeader(compose.References)
	subject := strings.TrimSpace(compose.Subject)
	if subject == "" {
		subject = "(无主题)"
	}
	compose.HTML = a.policy.Sanitize(compose.HTML)
	if strings.TrimSpace(compose.Text) == "" {
		compose.Text = stripTags(compose.HTML)
	}
	if strings.TrimSpace(compose.HTML) == "" && strings.TrimSpace(compose.Text) != "" {
		compose.HTML = "<p>" + htmlEscape(compose.Text) + "</p>"
	}

	now := a.now().UTC()
	draftID := strings.TrimSpace(chi.URLParam(r, "id"))
	draftsFolderID, err := a.ensureFolder(r.Context(), mb.ID, "Drafts")
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load drafts folder")
		return
	}
	clientToken := strings.TrimSpace(req.ClientToken)
	if draftID == "" && clientToken != "" {
		var existingID string
		err := a.db.QueryRowContext(r.Context(), `SELECT id FROM messages WHERE mailbox_id=? AND draft_token=? LIMIT 1`, mb.ID, clientToken).Scan(&existingID)
		switch {
		case err == nil:
			// 同一个写信会话的重试。客户端可能已经继续编辑（首次保存的响应丢了/
			// 超时，自动保存仍在用创建接口），所以不能直接返回旧草稿——那样这次
			// 的新正文和新附件会被静默丢弃。落到下面的更新分支写进去。
			draftID = existingID
		case !errors.Is(err, sql.ErrNoRows):
			respondError(w, http.StatusInternalServerError, "failed to save draft")
			return
		}
	}
	if draftID == "" {
		messageID := fmt.Sprintf("<%s@%s>", newID("draft"), strings.Split(mb.Address, "@")[1])
		attachments := []AttachmentInput{}
		if req.Attachments != nil {
			attachments = *req.Attachments
		}
		var attachmentBytes int64
		for i := range attachments {
			attachmentBytes += attachmentDecodedBytes(attachments[i].ContentBase64)
		}
		// 存得下不等于发得出去：以前 2×22 MiB 附件草稿返回 201，同一内容
		// /mail/send 却是 413，草稿永远发不出。落库前按编码后的整封大小预检。
		if err := validateDraftMIMESizeWithAttachmentHeaders(*a.config(), compose.InReplyTo, compose.References, subject, compose.To, compose.CC, compose.BCC, compose.Text, compose.HTML, attachmentBytes, len(attachments), draftAttachmentHeaderBytes(attachments)); err != nil {
			respondError(w, http.StatusRequestEntityTooLarge, err.Error())
			return
		}
		stored := storedMessage{MailboxID: mb.ID, FolderID: draftsFolderID, MessageUID: newID("uid"), MessageID: messageID, InReplyTo: compose.InReplyTo, References: compose.References, Subject: subject, From: mb.Address, FromName: mb.DisplayName, To: compose.To, CC: compose.CC, BCC: compose.BCC, SentAt: now, ReceivedAt: now, Snippet: snippetFrom(compose.Text, compose.HTML), BodyText: compose.Text, BodyHTML: compose.HTML, IsRead: true}
		draftID, err = a.insertMessage(r.Context(), stored, attachments)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to save draft")
			return
		}
		if clientToken != "" {
			if _, err := a.db.ExecContext(r.Context(), `UPDATE messages SET draft_token=? WHERE id=?`, clientToken, draftID); err != nil {
				// 并发重试：另一个请求先占了这个 token，删掉本次副本并返回已有草稿。
				a.deleteMessage(r.Context(), draftID)
				var existingID string
				if queryErr := a.db.QueryRowContext(r.Context(), `SELECT id FROM messages WHERE mailbox_id=? AND draft_token=? LIMIT 1`, mb.ID, clientToken).Scan(&existingID); queryErr == nil {
					msg, err := a.messageByID(r.Context(), existingID, true)
					if err != nil {
						a.log.Warn("failed to reload existing draft", "draft", existingID, "error", err)
						respondError(w, http.StatusInternalServerError, "failed to load saved draft")
						return
					}
					respondJSON(w, http.StatusOK, msg)
					return
				}
				respondError(w, http.StatusInternalServerError, "failed to save draft")
				return
			}
		}
		if err := a.writeStoredMessageToMaildir(r.Context(), draftID, stored, attachments); err != nil {
			a.deleteMessage(r.Context(), draftID)
			respondError(w, http.StatusInternalServerError, "failed to save draft")
			return
		}
		msg, err := a.messageByID(r.Context(), draftID, true)
		if err != nil {
			// 草稿已经落库，读回失败不能让 201 带 null 响应；500 让客户端重试，
			// 带 clientToken 的重试会落到更新分支，不会产生第二份草稿。
			a.log.Warn("failed to reload saved draft", "draft", draftID, "error", err)
			respondError(w, http.StatusInternalServerError, "failed to load saved draft")
			return
		}
		respondJSON(w, http.StatusCreated, msg)
		return
	}

	existing, err := a.loadMessageForRequest(r, draftID, false)
	if err != nil || !strings.EqualFold(existing.Folder, "Drafts") || existing.MailboxID != mb.ID {
		respondError(w, http.StatusNotFound, "draft not found")
		return
	}
	size := int64(len(compose.Text) + len(compose.HTML))
	hasAttachments := existing.HasAttachments
	var replacedAttachments []attachmentFileRef
	var attachmentBytes int64
	var attachmentHeaderBytes int64
	attachmentCount := 0
	if req.Attachments != nil {
		// 先记住旧附件，不要立刻删：新附件或正文任何一步失败，旧附件都还在，
		// 用户不会因为一次保存失败丢掉整份草稿的附件。
		rows, queryErr := a.db.QueryContext(r.Context(), `SELECT id,storage_path FROM attachments WHERE message_id=?`, draftID)
		if queryErr != nil {
			respondError(w, http.StatusInternalServerError, "failed to replace draft attachments")
			return
		}
		for rows.Next() {
			var ref attachmentFileRef
			if scanErr := rows.Scan(&ref.ID, &ref.Path); scanErr == nil {
				replacedAttachments = append(replacedAttachments, ref)
			}
		}
		if scanErr := rows.Err(); scanErr != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to replace draft attachments")
			return
		}
		rows.Close()
		hasAttachments = len(*req.Attachments) > 0
		attachmentCount = len(*req.Attachments)
		attachmentHeaderBytes = draftAttachmentHeaderBytes(*req.Attachments)
		for _, att := range *req.Attachments {
			if decoded, err := base64.StdEncoding.DecodeString(att.ContentBase64); err == nil {
				size += int64(len(decoded))
				attachmentBytes += int64(len(decoded))
			}
		}
	} else {
		var storedAttachmentBytes int64
		var storedAttachmentCount int
		if err := a.db.QueryRowContext(r.Context(), `SELECT COALESCE(SUM(size_bytes),0), COUNT(*), COALESCE(SUM(length(CAST(COALESCE(content_type,'') AS BLOB)) + length(CAST(COALESCE(content_id,'') AS BLOB))),0) FROM attachments WHERE message_id=?`, draftID).Scan(&storedAttachmentBytes, &storedAttachmentCount, &attachmentHeaderBytes); err != nil {
			// 统计失败时不能按 0 字节放行大小/数量校验（BUG-040，fail-closed）。
			a.log.Warn("failed to load draft attachment totals", "draft", draftID, "error", err)
			respondError(w, http.StatusInternalServerError, "failed to load draft attachments")
			return
		}
		attachmentBytes = storedAttachmentBytes
		attachmentCount = storedAttachmentCount
		size += attachmentBytes
	}
	// 草稿存得下不等于发得出去。旧版本已经存下的超限草稿（附件在库里、没动附件
	// 只改正文）不能因为这次预检就再也保存不了，所以「不增长」时放行；一旦要
	// 继续变大就必须先删附件，避免又生成一份永远发不出的草稿。
	if err := validateDraftMIMESizeWithAttachmentHeaders(*a.config(), compose.InReplyTo, compose.References, subject, compose.To, compose.CC, compose.BCC, compose.Text, compose.HTML, attachmentBytes, attachmentCount, attachmentHeaderBytes); err != nil {
		if !errors.Is(err, errMessageTooLarge) || size > existing.SizeBytes {
			respondError(w, http.StatusRequestEntityTooLarge, err.Error())
			return
		}
	}
	// 草稿也能把邮箱撑爆：加附件后要按新旧差值做一次配额检查，
	// 否则之后正常来信会被拒收。
	if size > existing.SizeBytes {
		if err := a.ensureMailboxQuotaAvailable(r.Context(), a.db, mb.ID, size-existing.SizeBytes); err != nil {
			if errors.Is(err, errMailboxQuotaExceeded) {
				respondError(w, http.StatusInsufficientStorage, err.Error())
				return
			}
			respondError(w, http.StatusInternalServerError, "failed to check mailbox quota")
			return
		}
	}
	// 本次请求写下的附件路径（成功与失败都收集），冲突回滚只删这些。
	var written []string
	if req.Attachments != nil {
		// 新附件先写；失败就只清掉本次新写的，旧附件与正文都保持原样。
		written = make([]string, 0, len(*req.Attachments))
		for _, att := range *req.Attachments {
			// storeAttachmentWithDB 失败时也会返回已经落盘的路径：DB 行插入失败的
			// 文件没有任何行引用，deleteAttachmentsExcept 看不到它，必须自己收集。
			path, err := a.storeAttachmentWithDB(r.Context(), a.db, draftID, att)
			if path != "" {
				written = append(written, path)
			}
			if err != nil {
				a.deleteWrittenDraftAttachments(r.Context(), draftID, written)
				respondError(w, http.StatusInternalServerError, "failed to store draft attachment")
				return
			}
		}
	}
	// 一次 UPDATE 同时做两件事：写正文/附件元数据，并按客户端带来的
	// imap_modseq 做 CAS。以前先 updateMessageModSeq 再无条件 UPDATE，
	// 两个标签页各拿旧快照保存时后写会整封覆盖先写且都返回 200。
	modSeq, err := a.bumpFolderModSeq(r.Context(), existing.FolderID)
	if err != nil {
		if req.Attachments != nil {
			a.deleteWrittenDraftAttachments(r.Context(), draftID, written)
		}
		respondError(w, http.StatusInternalServerError, "failed to update draft")
		return
	}
	updateSQL := `UPDATE messages SET subject=?,to_addrs=?,cc_addrs=?,bcc_addrs=?,sent_at=?,received_at=?,snippet=?,body_text=?,body_html=?,is_read=1,has_attachments=?,size_bytes=?,in_reply_to=?,msg_references=?,imap_modseq=CASE WHEN ? > 0 THEN ? ELSE imap_modseq END,updated_at=? WHERE id=?`
	updateArgs := []any{
		subject, jsonEncode(compose.To), jsonEncode(compose.CC), jsonEncode(compose.BCC), now.Format(time.RFC3339Nano), messageTimestamp(now), snippetFrom(compose.Text, compose.HTML), compose.Text, compose.HTML, boolInt(hasAttachments), size, compose.InReplyTo, compose.References, modSeq, modSeq, now.Format(time.RFC3339Nano), draftID,
	}
	if req.BaseModseq != nil {
		updateSQL += ` AND imap_modseq=?`
		updateArgs = append(updateArgs, *req.BaseModseq)
	}
	res, err := a.db.ExecContext(r.Context(), updateSQL, updateArgs...)
	if err != nil {
		if req.Attachments != nil {
			a.deleteWrittenDraftAttachments(r.Context(), draftID, written)
		}
		respondError(w, http.StatusInternalServerError, "failed to update draft")
		return
	}
	if req.BaseModseq != nil {
		affected, affErr := res.RowsAffected()
		if affErr != nil {
			if req.Attachments != nil {
				a.deleteAttachmentsExcept(r.Context(), draftID, replacedAttachments)
			}
			respondError(w, http.StatusInternalServerError, "failed to update draft")
			return
		}
		if affected == 0 {
			// 另一个标签页/客户端已经保存过。只清掉本次写下的附件行与文件：
			// 胜者刚写的附件不在我们的旧快照里，按补集删会把它们一起删掉。
			if req.Attachments != nil {
				a.deleteWrittenDraftAttachments(r.Context(), draftID, written)
			}
			respondError(w, http.StatusConflict, "草稿已在其他窗口修改，请刷新后重新保存")
			return
		}
	}
	if req.Attachments != nil {
		// 先删旧附件行、保留磁盘文件，rewrite 成功后再删文件：如果 rewrite 失败，
		// 客户端收到 500 但正文已经落库，旧文件也还在，不会出现「报错但保存了、附件却没了」。
		for _, ref := range replacedAttachments {
			if _, delErr := a.db.ExecContext(r.Context(), `DELETE FROM attachments WHERE id=?`, ref.ID); delErr != nil {
				a.log.Warn("failed to remove replaced draft attachment row", "attachment", ref.ID, "error", delErr)
			}
		}
	}
	if err := a.rewriteMessageMaildir(r.Context(), draftID); err != nil {
		if req.Attachments != nil {
			// 旧附件行在上一步已经删除；rewrite 失败后这些文件不再被任何行引用。
			// 只删确认无引用且在附件根内的路径——行删除失败的那种必须留着。
			paths := make([]string, 0, len(replacedAttachments))
			for _, ref := range replacedAttachments {
				paths = append(paths, ref.Path)
			}
			a.removeUnreferencedAttachmentPaths(r.Context(), draftID, paths)
		}
		respondError(w, http.StatusInternalServerError, "failed to update draft")
		return
	}
	if req.Attachments != nil {
		for _, ref := range replacedAttachments {
			if ref.Path == "" {
				continue
			}
			if rmErr := os.Remove(ref.Path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				a.log.Warn("failed to remove replaced draft attachment file", "path", ref.Path, "error", rmErr)
			}
		}
	}
	// 草稿已保存，但如果它有 pending 的定时发送，排期里仍是旧快照；
	// 用户选择「发最新草稿」，这里同步正文/主题/附件，收件人按批次保留。
	if err := a.refreshPendingScheduledSendContent(r.Context(), currentUser(r).ID, draftID, compose, subject, req.Attachments); err != nil {
		a.log.Warn("failed to refresh scheduled send content", "draft", draftID, "error", err)
		respondError(w, http.StatusInternalServerError, "草稿已保存，但定时发送内容刷新失败，请重新保存或取消排期")
		return
	}
	msg, err := a.messageByID(r.Context(), draftID, true)
	if err != nil {
		a.log.Warn("failed to reload saved draft", "draft", draftID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to load saved draft")
		return
	}
	respondJSON(w, http.StatusOK, msg)
}

func (a *App) handleDeleteDraft(w http.ResponseWriter, r *http.Request) {
	msg, err := a.loadMessageForRequest(r, chi.URLParam(r, "id"), false)
	if err != nil || !strings.EqualFold(msg.Folder, "Drafts") {
		respondError(w, http.StatusNotFound, "draft not found")
		return
	}
	// raw_path 只能在行还在时读取：先删行再删文件，DELETE 失败时邮件和附件都还
	// 在，不会再留下「行还在、文件已经没了」的坏邮件。
	var rawPath string
	if err := a.db.QueryRowContext(r.Context(), `SELECT COALESCE(raw_path,'') FROM messages WHERE id=?`, msg.ID).Scan(&rawPath); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load draft")
		return
	}
	// 删除草稿就取消它的定时发送；必须在 DELETE 之前，否则外键先把 draft_id 置空。
	a.cancelScheduledSendsForDeletedDraft(r.Context(), msg.ID)
	if _, err := a.db.ExecContext(r.Context(), `DELETE FROM messages WHERE id=?`, msg.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete draft")
		return
	}
	// 行已经删掉，文件清理不再依赖请求 ctx，也不能因为清理失败回滚成 500。
	cleanupCtx := context.WithoutCancel(r.Context())
	if err := a.removeMaildirPath(cleanupCtx, rawPath); err != nil {
		a.log.Warn("failed to delete draft maildir file", "message_id", msg.ID, "error", err)
	}
	a.deleteMessageFiles(cleanupCtx, msg.ID)
	_, _ = a.bumpFolderModSeq(r.Context(), msg.FolderID)
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleScheduledSends(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	mb, err := a.mailboxForCurrentUser(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	// payload_json 里带着附件 base64，一封就可能是几十 MB。以前 200 行一起
	// 装进内存，一个用户随手排几封大附件就能把进程顶爆。现在先只取元数据，
	// 关掉游标后再逐封点查 payload、解析完立刻释放。
	// 列表上限 200 行，而失败行没有任何清理任务（只有 sent/cancelled 会被清）。
	// 只按 send_at 排序时，失败行的 send_at 永远是过去时间 → 200 条历史失败会
	// 把仍在排期里的任务整段挤出窗口，用户既看不到也取消不了。待发送/发送中的
	// 行必须排在前面，失败行只占尾部。
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,mailbox_id,draft_id,send_at,status,error,created_at,updated_at,sent_at
		FROM scheduled_sends
		WHERE user_id=? AND mailbox_id=? AND status IN ('pending','sending','failed')
		ORDER BY CASE status WHEN 'pending' THEN 0 WHEN 'sending' THEN 0 ELSE 1 END,
			send_at ASC, created_at DESC LIMIT 200`, user.ID, mb.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load scheduled sends")
		return
	}
	pending := make([]ScheduledSend, 0, 16)
	for rows.Next() {
		var item ScheduledSend
		var draftID, errorText, sentAt sql.NullString
		var sendAt, createdAt, updatedAt string
		if err := rows.Scan(&item.ID, &item.MailboxID, &draftID, &sendAt, &item.Status, &errorText, &createdAt, &updatedAt, &sentAt); err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to scan scheduled sends")
			return
		}
		if draftID.Valid {
			item.DraftID = draftID.String
		}
		if errorText.Valid {
			item.Error = errorText.String
		}
		item.SendAt = parseTime(sendAt)
		item.CreatedAt = parseTime(createdAt)
		item.UpdatedAt = parseTime(updatedAt)
		item.SentAt = nullableTime(sentAt)
		pending = append(pending, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		respondError(w, http.StatusInternalServerError, "failed to load scheduled sends")
		return
	}
	rows.Close()
	items := make([]ScheduledSend, 0, len(pending))
	for _, item := range pending {
		var payloadJSON string
		if err := a.db.QueryRowContext(r.Context(), `SELECT payload_json FROM scheduled_sends WHERE id=? AND user_id=?`, item.ID, user.ID).Scan(&payloadJSON); err == nil {
			applyScheduledSendPreview(&item, payloadJSON)
		}
		items = append(items, item)
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleSendQueue(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	mb, err := a.mailboxForCurrentUser(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	cursorCreatedAt, cursorID, offsetCursor, err := parseSendQueueCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		badRequest(w, err)
		return
	}
	limit := 30
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, convErr := strconv.Atoi(raw); convErr == nil && n >= 1 && n <= 100 {
			limit = n
		}
	}
	args := []any{user.ID, mb.ID}
	where := `mb.user_id=? AND sq.mailbox_id=?`
	if status != "" {
		if !validSendQueueStatus(status) {
			badRequest(w, errors.New("invalid send queue status"))
			return
		}
		where += ` AND sq.status=?`
		args = append(args, status)
	}
	if messageID := strings.TrimSpace(r.URL.Query().Get("messageId")); messageID != "" {
		where += ` AND (sq.message_id=? OR sq.sent_message_id=? OR m.message_id=?)`
		args = append(args, messageID, messageID, messageID)
	}
	if recipient := normalizeEmail(r.URL.Query().Get("recipient")); recipient != "" {
		where += ` AND sq.recipients_json LIKE ? ESCAPE '\'`
		args = append(args, "%"+escapeLike(recipient)+"%")
	}
	if from := strings.TrimSpace(r.URL.Query().Get("from")); from != "" {
		t, err := parseTimeQuery(from)
		if err != nil {
			badRequest(w, errors.New("invalid from time"))
			return
		}
		where += ` AND sq.created_at>=?`
		args = append(args, t.UTC().Format(time.RFC3339Nano))
	}
	if to := strings.TrimSpace(r.URL.Query().Get("to")); to != "" {
		t, err := parseTimeQuery(to)
		if err != nil {
			badRequest(w, errors.New("invalid to time"))
			return
		}
		where += ` AND sq.created_at<=?`
		args = append(args, t.UTC().Format(time.RFC3339Nano))
	}
	if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
		like := "%" + escapeLike(q) + "%"
		where += ` AND (COALESCE(m.subject,'') LIKE ? ESCAPE '\' OR sq.recipients_json LIKE ? ESCAPE '\' OR COALESCE(sq.message_id,'') LIKE ? ESCAPE '\')`
		args = append(args, like, like, like)
	}
	// 计数只带筛选条件：游标与 limit 一旦进总数，「已加载 / 总数」就永远是 30 / 30。
	filterWhere, filterArgs := where, args
	var total int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM send_queue sq JOIN mailboxes mb ON mb.id=sq.mailbox_id LEFT JOIN messages m ON m.id=sq.sent_message_id WHERE `+filterWhere, filterArgs...).Scan(&total); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to count send queue")
		return
	}
	if cursorCreatedAt != "" && cursorID != "" {
		where += ` AND (sq.created_at < ? OR (sq.created_at = ? AND sq.id < ?))`
		args = append(args, cursorCreatedAt, cursorCreatedAt, cursorID)
	}
	args = append(args, limit+1)
	query := `SELECT sq.id,sq.mailbox_id,COALESCE(mb.address,''),sq.sent_message_id,sq.message_id,COALESCE(m.subject,''),sq.source,sq.mail_from,sq.header_from,sq.recipients_json,sq.status,sq.attempt_count,sq.max_attempts,sq.next_attempt_at,sq.last_error,sq.created_at,sq.updated_at,sq.delivered_at,` + sendQueuePayloadAvailableColumn + `
		FROM send_queue sq JOIN mailboxes mb ON mb.id=sq.mailbox_id LEFT JOIN messages m ON m.id=sq.sent_message_id WHERE ` + where + ` ORDER BY sq.created_at DESC, sq.id DESC LIMIT ?`
	if offsetCursor > 0 {
		args = append(args, offsetCursor)
		query += ` OFFSET ?`
	}
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send queue")
		return
	}
	defer rows.Close()
	items := []SendQueueEntry{}
	for rows.Next() {
		item, err := scanSendQueueEntry(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan send queue")
			return
		}
		a.applySendQueueRetryState(&item)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send queue")
		return
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next = encodeSendQueueCursor(last.CreatedAt, last.ID)
	}
	if err := a.attachSendQueueRejections(r.Context(), items); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send queue receipts")
		return
	}
	// 侧边栏角标要的是「整个队列里还有多少条在排队/失败」，不能拿当前页
	// （最多 30 条，还带筛选）去数。
	var activeCount int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM send_queue WHERE mailbox_id=? AND status IN (?,?,?)`,
		mb.ID, sendQueueStatusQueued, sendQueueStatusFailed, sendQueueStatusSending).Scan(&activeCount); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to count send queue")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next, "activeCount": activeCount, "total": total})
}

func (a *App) handleSendQueueAudit(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if !a.sendQueueBelongsToUser(r.Context(), id, user.ID) {
		respondError(w, http.StatusNotFound, "send queue item not found")
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,queue_id,mailbox_id,sent_message_id,source,event,status,mail_from,header_from,recipients_json,error,created_at
		FROM send_audit_events WHERE queue_id=? ORDER BY created_at ASC, id ASC`, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send audit")
		return
	}
	defer rows.Close()
	items := []SendAuditEvent{}
	for rows.Next() {
		var item SendAuditEvent
		var recipientsJSON, createdAt string
		if err := rows.Scan(&item.ID, &item.QueueID, &item.MailboxID, &item.SentMessageID, &item.Source, &item.Event, &item.Status, &item.MailFrom, &item.HeaderFrom, &recipientsJSON, &item.Error, &createdAt); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan send audit")
			return
		}
		item.Recipients = jsonDecodeSlice(recipientsJSON)
		item.CreatedAt = parseTime(createdAt)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send audit")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleRetrySendQueue(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	item, err := a.loadSendQueueEntryForUser(r.Context(), id, user.ID)
	if err != nil {
		respondError(w, http.StatusNotFound, "send queue item not found")
		return
	}
	if item.Status != sendQueueStatusFailed {
		badRequest(w, errors.New("send queue item is not failed"))
		return
	}
	// 「结果未知」= 正文已发完、只是没读到最终 250：服务器很可能已收下。
	// 这里直接重发就是重复邮件，必须让用户先确认。
	if sendQueueFailureOutcomeUnknown(item.LastError) {
		respondError(w, http.StatusConflict, "上次投递结果未知（服务器可能已收下），重试可能造成重复投递；请先向收件人确认")
		return
	}
	var payloadLen int
	if err := a.db.QueryRowContext(r.Context(), `SELECT LENGTH(COALESCE(mime_base64,'')) FROM send_queue WHERE id=?`, id).Scan(&payloadLen); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send queue item")
		return
	}
	if payloadLen == 0 {
		respondError(w, http.StatusConflict, "原始报文已清理，无法重试；请重新发送这封邮件")
		return
	}
	now := queueTimestamp(a.now().UTC())
	res, err := a.db.ExecContext(r.Context(), `UPDATE send_queue SET status=?,attempt_count=0,next_attempt_at=?,last_error='',updated_at=?,delivered_at=NULL WHERE id=? AND status=? AND EXISTS (SELECT 1 FROM mailboxes mb WHERE mb.id=send_queue.mailbox_id AND mb.user_id=? AND mb.status='active' AND EXISTS (SELECT 1 FROM domains d WHERE d.id=mb.domain_id AND d.status='active'))`,
		sendQueueStatusQueued, now, now, id, sendQueueStatusFailed, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to retry send queue item")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// 记录仍在说明是并发请求先改了状态，应回 409 而不是 404（BUG-005）。
		if _, lerr := a.loadSendQueueEntryForUser(r.Context(), id, user.ID); lerr == nil {
			respondError(w, http.StatusConflict, "send queue item changed concurrently; refresh and try again")
			return
		}
		respondError(w, http.StatusNotFound, "send queue item not found")
		return
	}
	_ = a.deleteSendQueueDeliveredMarker(id)
	a.recordSendAudit(r.Context(), sendAuditRetry, sendQueueStatusQueued, sendAuditInput{
		QueueID:       item.ID,
		UserID:        user.ID,
		MailboxID:     item.MailboxID,
		SentMessageID: item.SentMessageID,
		Source:        item.Source,
		MailFrom:      item.MailFrom,
		HeaderFrom:    item.HeaderFrom,
		Recipients:    item.Recipients,
	})
	updated, err := a.loadSendQueueEntryForUser(r.Context(), id, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send queue item")
		return
	}
	respondJSON(w, http.StatusOK, updated)
}

func (a *App) handleCancelSendQueue(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	item, err := a.loadSendQueueEntryForUser(r.Context(), id, user.ID)
	if err != nil {
		respondError(w, http.StatusNotFound, "send queue item not found")
		return
	}
	if item.Status != sendQueueStatusQueued && item.Status != sendQueueStatusFailed {
		badRequest(w, errors.New("send queue item cannot be canceled"))
		return
	}
	now := queueTimestamp(a.now().UTC())
	// 取消后这封信不会再投递：把 mime_base64 一起清掉。以前只改状态，带 30 MB
	// 附件的整封 base64 会躺到 30 天清理窗口，既占库也进备份。
	res, err := a.db.ExecContext(r.Context(), `UPDATE send_queue SET status=?,last_error='',mime_base64='',lease_owner='',lease_token='',lease_until=NULL,updated_at=? WHERE id=? AND status IN (?,?) AND EXISTS (SELECT 1 FROM mailboxes mb WHERE mb.id=send_queue.mailbox_id AND mb.user_id=?)`,
		sendQueueStatusCanceled, now, id, sendQueueStatusQueued, sendQueueStatusFailed, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to cancel send queue item")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, lerr := a.loadSendQueueEntryForUser(r.Context(), id, user.ID); lerr == nil {
			respondError(w, http.StatusConflict, "send queue item changed concurrently; refresh and try again")
			return
		}
		respondError(w, http.StatusNotFound, "send queue item not found")
		return
	}
	_ = a.deleteSendQueueDeliveredMarker(id)
	a.recordSendAudit(r.Context(), sendAuditCanceled, sendQueueStatusCanceled, sendAuditInput{
		QueueID:       item.ID,
		UserID:        user.ID,
		MailboxID:     item.MailboxID,
		SentMessageID: item.SentMessageID,
		Source:        item.Source,
		MailFrom:      item.MailFrom,
		HeaderFrom:    item.HeaderFrom,
		Recipients:    item.Recipients,
	})
	updated, err := a.loadSendQueueEntryForUser(r.Context(), id, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send queue item")
		return
	}
	respondJSON(w, http.StatusOK, updated)
}

func (a *App) handleClearSendQueue(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	mb, err := a.mailboxForCurrentUser(r)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	// 只清排队中和失败的任务；正在发送（worker 已持锁）和已投递的历史记录不碰。
	rows, err := a.db.QueryContext(r.Context(), `SELECT sq.id,COALESCE(sq.sent_message_id,''),sq.source,sq.mail_from,sq.header_from,sq.recipients_json
		FROM send_queue sq
		WHERE sq.mailbox_id=? AND sq.status IN (?,?)
		  AND EXISTS (SELECT 1 FROM mailboxes mb WHERE mb.id=sq.mailbox_id AND mb.user_id=?)`,
		mb.ID, sendQueueStatusQueued, sendQueueStatusFailed, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load send queue")
		return
	}
	items := []sendAuditInput{}
	for rows.Next() {
		item := sendAuditInput{UserID: user.ID, MailboxID: mb.ID}
		var recipientsJSON string
		if err := rows.Scan(&item.QueueID, &item.SentMessageID, &item.Source, &item.MailFrom, &item.HeaderFrom, &recipientsJSON); err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to scan send queue")
			return
		}
		item.Recipients = jsonDecodeSlice(recipientsJSON)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		respondError(w, http.StatusInternalServerError, "failed to load send queue")
		return
	}
	rows.Close()
	now := queueTimestamp(a.now().UTC())
	canceled := 0
	for _, item := range items {
		res, err := a.db.ExecContext(r.Context(), `UPDATE send_queue SET status=?,last_error='',mime_base64='',lease_owner='',lease_token='',lease_until=NULL,updated_at=?
			WHERE id=? AND mailbox_id=? AND status IN (?,?)
			  AND EXISTS (SELECT 1 FROM mailboxes mb WHERE mb.id=send_queue.mailbox_id AND mb.user_id=?)`,
			sendQueueStatusCanceled, now, item.QueueID, mb.ID, sendQueueStatusQueued, sendQueueStatusFailed, user.ID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to clear send queue")
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		canceled++
		a.recordSendAudit(r.Context(), sendAuditCanceled, sendQueueStatusCanceled, item)
	}
	// 历史记录（已投递/已取消，以及刚取消的失败项）一起移除，否则队列页仍留着
	// 一堆已完成的条目，用户点「清空」看起来没反应。审计表保留完整事件。
	delRes, err := a.db.ExecContext(r.Context(), `DELETE FROM send_queue
		WHERE mailbox_id=? AND status IN (?,?)
		  AND EXISTS (SELECT 1 FROM mailboxes mb WHERE mb.id=send_queue.mailbox_id AND mb.user_id=?)`,
		mb.ID, sendQueueStatusDelivered, sendQueueStatusCanceled, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to clear send queue history")
		return
	}
	cleared, _ := delRes.RowsAffected()
	var sending int
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM send_queue sq JOIN mailboxes mb ON mb.id=sq.mailbox_id
		WHERE sq.mailbox_id=? AND mb.user_id=? AND sq.status=?`, mb.ID, user.ID, sendQueueStatusSending).Scan(&sending)
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "canceled": canceled, "cleared": cleared, "sending": sending})
}

type sendQueueEntryScanner interface{ Scan(dest ...any) error }

func scanSendQueueEntry(row sendQueueEntryScanner) (SendQueueEntry, error) {
	var item SendQueueEntry
	var recipientsJSON, nextAttemptAt, createdAt, updatedAt string
	var deliveredAt sql.NullString
	var payloadAvailable int
	err := row.Scan(&item.ID, &item.MailboxID, &item.MailboxAddress, &item.SentMessageID, &item.MessageID, &item.Subject, &item.Source, &item.MailFrom, &item.HeaderFrom, &recipientsJSON, &item.Status, &item.AttemptCount, &item.MaxAttempts, &nextAttemptAt, &item.LastError, &createdAt, &updatedAt, &deliveredAt, &payloadAvailable)
	if err != nil {
		return item, err
	}
	item.Recipients = jsonDecodeSlice(recipientsJSON)
	item.NextAttemptAt = parseTime(nextAttemptAt)
	item.CreatedAt = parseTime(createdAt)
	item.UpdatedAt = parseTime(updatedAt)
	item.DeliveredAt = nullableTime(deliveredAt)
	item.PayloadAvailable = payloadAvailable != 0
	return item, nil
}

// sendQueuePayloadAvailableColumn 只算报文在不在，不把 base64 读出来。
const sendQueuePayloadAvailableColumn = "CASE WHEN LENGTH(COALESCE(sq.mime_base64,''))>0 THEN 1 ELSE 0 END"

// applySendQueueRetryState 把「还会不会自动重试」「现在能不能手动重试」算进返回值。
// 以前前端只看 status='failed'：退避重试中的行被显示成「已停止自动重试」，
// 而报文已被清理的行仍渲染可点的「重试」按钮（点了必然 409）。
func (a *App) applySendQueueRetryState(item *SendQueueEntry) {
	now := a.now().UTC()
	item.RetryState = sendQueueRetryState(item.Status, item.AttemptCount, item.MaxAttempts, item.NextAttemptAt, now)
	item.Retryable = item.Status == sendQueueStatusFailed && item.PayloadAvailable && !sendQueueFailureOutcomeUnknown(item.LastError)
}

func (a *App) loadSendQueueEntryForUser(ctx context.Context, id, userID string) (SendQueueEntry, error) {
	row := a.db.QueryRowContext(ctx, `SELECT sq.id,sq.mailbox_id,COALESCE(mb.address,''),sq.sent_message_id,sq.message_id,COALESCE(m.subject,''),sq.source,sq.mail_from,sq.header_from,sq.recipients_json,sq.status,sq.attempt_count,sq.max_attempts,sq.next_attempt_at,sq.last_error,sq.created_at,sq.updated_at,sq.delivered_at,`+sendQueuePayloadAvailableColumn+`
		FROM send_queue sq JOIN mailboxes mb ON mb.id=sq.mailbox_id LEFT JOIN messages m ON m.id=sq.sent_message_id WHERE sq.id=? AND mb.user_id=?`, id, userID)
	item, err := scanSendQueueEntry(row)
	if err != nil {
		return item, err
	}
	a.applySendQueueRetryState(&item)
	items := []SendQueueEntry{item}
	if err := a.attachSendQueueRejections(ctx, items); err != nil {
		return item, err
	}
	return items[0], nil
}

// attachSendQueueRejections fills RejectedRecipients for a page of queue rows in
// one query. Keyed by queue_id (not sent_message_id): rule-forward rows have no
// Sent copy, and empty sent_message_id must never match everything.
func (a *App) attachSendQueueRejections(ctx context.Context, items []SendQueueEntry) error {
	if len(items) == 0 {
		return nil
	}
	placeholders := make([]string, len(items))
	args := make([]any, len(items))
	index := make(map[string]int, len(items))
	for i, item := range items {
		placeholders[i] = "?"
		args[i] = item.ID
		index[item.ID] = i
	}
	rows, err := a.db.QueryContext(ctx, `SELECT queue_id,recipient,reason,occurred_at FROM delivery_events
		WHERE status='rejected' AND queue_id IN (`+strings.Join(placeholders, ",")+`) ORDER BY occurred_at`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var queueID, recipient, reason, occurredAt string
		if err := rows.Scan(&queueID, &recipient, &reason, &occurredAt); err != nil {
			return err
		}
		if i, ok := index[queueID]; ok {
			items[i].RejectedRecipients = append(items[i].RejectedRecipients, SendQueueRejection{Recipient: recipient, Reason: reason, OccurredAt: parseTime(occurredAt)})
		}
	}
	return rows.Err()
}

type sendQueueCursor struct {
	CreatedAt string `json:"createdAt"`
	ID        string `json:"id"`
}

func encodeSendQueueCursor(createdAt time.Time, id string) string {
	payload, _ := json.Marshal(sendQueueCursor{CreatedAt: createdAt.UTC().Format(time.RFC3339Nano), ID: id})
	return base64.RawURLEncoding.EncodeToString(payload)
}

func parseSendQueueCursor(raw string) (createdAt string, id string, offset int, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", 0, nil
	}
	if n, convErr := strconv.Atoi(raw); convErr == nil {
		if n < 0 {
			return "", "", 0, errors.New("invalid cursor")
		}
		return "", "", n, nil
	}
	data, decodeErr := base64.RawURLEncoding.DecodeString(raw)
	if decodeErr != nil {
		return "", "", 0, errors.New("invalid cursor")
	}
	var cursor sendQueueCursor
	if err := json.Unmarshal(data, &cursor); err != nil {
		return "", "", 0, errors.New("invalid cursor")
	}
	t, err := parseTimeQuery(cursor.CreatedAt)
	if err != nil || strings.TrimSpace(cursor.ID) == "" {
		return "", "", 0, errors.New("invalid cursor")
	}
	return t.UTC().Format(time.RFC3339Nano), strings.TrimSpace(cursor.ID), 0, nil
}

func (a *App) sendQueueBelongsToUser(ctx context.Context, id, userID string) bool {
	var count int
	_ = a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM send_queue sq JOIN mailboxes mb ON mb.id=sq.mailbox_id WHERE sq.id=? AND mb.user_id=?`, id, userID).Scan(&count)
	return count > 0
}

func parseTimeQuery(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, errors.New("time is required")
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t, nil
	}
	return time.Time{}, errors.New("invalid time")
}

func validSendQueueStatus(status string) bool {
	switch status {
	case sendQueueStatusQueued, sendQueueStatusSending, sendQueueStatusDelivered, sendQueueStatusFailed, sendQueueStatusCanceled:
		return true
	default:
		return false
	}
}

func (a *App) refreshPendingScheduledSendContent(ctx context.Context, userID, draftID string, compose mailComposeInput, subject string, attachments *[]AttachmentInput) error {
	if strings.TrimSpace(draftID) == "" {
		return nil
	}
	// 两段式：先只取 id（很小），再逐条读 payload、改、写回。旧实现一次把整批
	// payload_json 全读进内存；「分别发送 + 定时」每行都带一份完整附件 base64，
	// 收件人一多，一次自动保存就能把几十 MB 常驻下来（单容器可能 OOM）。
	// 也不能一边开 rows 游标一边 UPDATE：SQLite 只有一个连接，会死锁。
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM scheduled_sends
		WHERE user_id=? AND status='pending' AND (draft_id=? OR (batch_id<>'' AND batch_id IN (SELECT batch_id FROM scheduled_sends WHERE draft_id=? AND batch_id<>'')))`, userID, draftID, draftID)
	if err != nil {
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(ids) == 0 {
		return nil
	}
	now := queueTimestamp(a.now())
	for _, id := range ids {
		var raw string
		if err := a.db.QueryRowContext(ctx, `SELECT payload_json FROM scheduled_sends WHERE id=? AND status='pending'`, id).Scan(&raw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				// 排队期间被取消/发出：跳过，不要用旧内容把它写回 pending。
				continue
			}
			return err
		}
		var payload scheduledSendPayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return fmt.Errorf("scheduled payload %s: %w", id, err)
		}
		nextSubject, nextText, nextHTML := subject, compose.Text, compose.HTML
		nextInReplyTo, nextReferences := compose.InReplyTo, compose.References
		nextTo, nextCC, nextBCC := payload.To, payload.CC, payload.BCC
		if payload.BatchID == "" {
			// 单条排期跟随草稿收件人；分别发送的批次每条有自己的收件人，
			// 不能把当前草稿的全部 To 写进每一条，否则会重复投递。
			nextTo, nextCC, nextBCC = compose.To, compose.CC, compose.BCC
		}
		unchanged := payload.Subject == nextSubject && payload.Text == nextText &&
			payload.HTML == nextHTML && payload.InReplyTo == nextInReplyTo &&
			payload.References == nextReferences &&
			strings.Join(payload.To, ",") == strings.Join(nextTo, ",") &&
			strings.Join(payload.CC, ",") == strings.Join(nextCC, ",") &&
			strings.Join(payload.BCC, ",") == strings.Join(nextBCC, ",")
		if attachments != nil || !unchanged {
			payload.Subject, payload.Text, payload.HTML = nextSubject, nextText, nextHTML
			payload.InReplyTo, payload.References = nextInReplyTo, nextReferences
			payload.To, payload.CC, payload.BCC = nextTo, nextCC, nextBCC
			if attachments != nil {
				payload.Attachments = *attachments
			}
			if _, err := a.db.ExecContext(ctx, `UPDATE scheduled_sends SET payload_json=?,updated_at=? WHERE id=? AND status='pending'`, jsonEncode(payload), now, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) handleScheduleSend(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MailboxID   string            `json:"mailboxId"`
		From        string            `json:"from"`
		FromName    string            `json:"fromName"`
		To          []string          `json:"to"`
		CC          []string          `json:"cc"`
		BCC         []string          `json:"bcc"`
		Subject     string            `json:"subject"`
		Text        string            `json:"text"`
		HTML        string            `json:"html"`
		InReplyTo   string            `json:"inReplyTo"`
		References  string            `json:"references"`
		Attachments []AttachmentInput `json:"attachments"`
		DraftID     string            `json:"draftId"`
		SendAt      string            `json:"sendAt"`
		// 前端写信窗口的 SendPayload 始终带 clientToken（/mail/send 的幂等键）。
		// 排程接口按 (邮箱, sendAt, payload) 去重，不消费这个键，但必须显式接住：
		// decodeComposeJSON 用 DisallowUnknownFields，少一个字段就是每次定时发送
		// 都 400（「定时发送失败 / 请检查输入内容」），用户完全无法定时。
		ClientToken string `json:"clientToken"`
		// 分别发送 + 定时：同一批排期共享一个批次号。前端不传时按单条处理，
		// 与旧行为一致。
		BatchID string `json:"batchId"`
	}
	if err := a.decodeComposeJSON(r, &req); err != nil {
		respondComposeDecodeError(w, err)
		return
	}
	batchID := strings.TrimSpace(req.BatchID)
	if len([]rune(batchID)) > 128 {
		badRequest(w, errors.New("batchId is too long"))
		return
	}
	mb, err := a.mailboxForCurrentUserWithID(r, req.MailboxID)
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	sendAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(req.SendAt))
	if err != nil {
		badRequest(w, errors.New("sendAt is required"))
		return
	}
	if !sendAt.After(a.now().Add(30 * time.Second)) {
		badRequest(w, errors.New("sendAt must be in the future"))
		return
	}
	// 上限一年，避免 9999 年这类永久 pending 的任务（BUG-014）。
	if sendAt.After(a.now().AddDate(1, 0, 0)) {
		badRequest(w, errors.New("sendAt must be within one year"))
		return
	}
	// R7 BUG-005：定时发送也接住 from/fromName，显示名同样过滤控制字符。
	compose := mailComposeInput{MailboxID: req.MailboxID, From: strings.TrimSpace(req.From), FromName: strings.TrimSpace(normalizeMailSubject(req.FromName)), To: req.To, CC: req.CC, BCC: req.BCC, Subject: normalizeMailSubject(req.Subject), Text: req.Text, HTML: req.HTML, InReplyTo: req.InReplyTo, References: req.References, Attachments: req.Attachments}
	// 入库前预校验发件地址（到点 sendMailWithSource 会再校验一次），与 /mail/send 一样未授权返回 403。
	previewFrom, previewFromName, err := a.authorizedSender(r.Context(), mb, compose.From)
	if err != nil {
		if errors.Is(err, errSenderNotAuthorized) {
			respondError(w, http.StatusForbidden, err.Error())
			return
		}
		a.log.Error("request failed", "handler", "schedule send", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to schedule send")
		return
	}
	if compose.FromName != "" && normalizeEmail(compose.From) == normalizeEmail(mb.Address) {
		previewFromName = compose.FromName
	}
	if err := validateAttachmentLimit(compose.Attachments, userLimits(currentUser(r))); err != nil {
		if errors.Is(err, errAttachmentTooLarge) || errors.Is(err, errTooManyAttachments) || errors.Is(err, errInvalidMIME) {
			a.respondComposeInputError(w, err)
			return
		}
		a.log.Error("request failed", "handler", "schedule send", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to schedule send")
		return
	}
	to, err := dedupeRecipientAddressesStrict(compose.To)
	if err != nil {
		badRequest(w, err)
		return
	}
	cc, err := dedupeRecipientAddressesStrict(compose.CC)
	if err != nil {
		badRequest(w, err)
		return
	}
	bcc, err := dedupeRecipientAddressesStrict(compose.BCC)
	if err != nil {
		badRequest(w, err)
		return
	}
	compose.To, compose.CC, compose.BCC = to, cc, bcc
	compose.InReplyTo = formatMessageIDHeader(compose.InReplyTo)
	compose.References = normalizeReferencesHeader(compose.References)
	recipientCount := len(append(append([]string{}, compose.To...), append(compose.CC, compose.BCC...)...))
	if recipientCount == 0 {
		badRequest(w, errNoRecipients)
		return
	}
	// 排程同样受单封收件人上限约束：worker 到点直接调 sendMailNow，
	// 这里不挡的话会先成功排上、到点才失败，而且失败前已经扣了排程名额。
	if recipientCount > maxRecipientsPerMessage {
		badRequest(w, fmt.Errorf("%w: max %d", errTooManyRecipients, maxRecipientsPerMessage))
		return
	}
	compose.HTML = a.policy.Sanitize(compose.HTML)
	if strings.TrimSpace(compose.Text) == "" {
		compose.Text = stripTags(compose.HTML)
	}
	if strings.TrimSpace(compose.HTML) == "" {
		compose.HTML = "<p>" + htmlEscape(compose.Text) + "</p>"
	}
	if strings.TrimSpace(compose.Subject) == "" {
		compose.Subject = "(no subject)"
	}
	// Preflight the actual wire representation before creating a scheduled row.
	// Match sendMailWithSource's generated header lengths and normalization.
	preview, err := BuildMIME(MIMEMessage{From: previewFrom, FromName: previewFromName,
		To: compose.To, CC: compose.CC, BCC: compose.BCC, Subject: compose.Subject,
		Text: compose.Text, HTML: compose.HTML, Attachments: compose.Attachments,
		InReplyTo: compose.InReplyTo, References: compose.References,
		MessageID: fmt.Sprintf("<%s@%s>", newID("msg"), strings.Split(mb.Address, "@")[1]), Date: a.now().UTC()})
	if err != nil {
		a.respondComposeInputError(w, fmt.Errorf("%w: %v", errInvalidMIME, err))
		return
	}
	if err := validateOutboundMessageSize(*a.config(), int64(len(preview))); err != nil {
		respondError(w, http.StatusRequestEntityTooLarge, err.Error())
		return
	}
	draftID := strings.TrimSpace(req.DraftID)
	if draftID != "" {
		msg, err := a.loadMessageForRequest(r, draftID, false)
		if err != nil || !strings.EqualFold(msg.Folder, "Drafts") || msg.MailboxID != mb.ID {
			respondError(w, http.StatusNotFound, "draft not found")
			return
		}
	}
	// 「分别发送 + 定时」是一行一个收件人，每行都存一份完整 payload（含附件
	// base64）。没有批次上限时，N 个收件人就是 N 份附件常驻库里，草稿每次自动
	// 保存还要把整批读进内存重写。给单批一个明确上限，超了让用户改用普通群发。
	if batchID != "" {
		var batchRows int
		if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM scheduled_sends WHERE user_id=? AND batch_id=? AND status IN ('pending','sending')`, currentUser(r).ID, batchID).Scan(&batchRows); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to schedule send")
			return
		}
		if batchRows >= maxScheduledBatchRows {
			badRequest(w, fmt.Errorf("分别定时发送单批最多 %d 个收件人，请改用普通群发", maxScheduledBatchRows))
			return
		}
	}
	now := queueTimestamp(a.now())
	payload := scheduledSendPayload{MailboxID: compose.MailboxID, From: compose.From, FromName: compose.FromName, To: compose.To, CC: compose.CC, BCC: compose.BCC, Subject: compose.Subject, Text: compose.Text, HTML: compose.HTML, InReplyTo: compose.InReplyTo, References: compose.References, Attachments: compose.Attachments, DraftID: draftID, BatchID: batchID}
	item := ScheduledSend{ID: newID("sched"), MailboxID: mb.ID, DraftID: draftID, Subject: payload.Subject, To: payload.To, Snippet: snippetFrom(payload.Text, payload.HTML), SendAt: sendAt.UTC(), Status: "pending", CreatedAt: parseTime(now), UpdatedAt: parseTime(now)}
	payloadJSON := jsonEncode(payload)
	// 排程请求没有幂等键：响应丢失后前端重试（或用户连点两次）会插出两条
	// 一模一样的排期，到点各发一封。主键由「用户 + 邮箱 + 发送时刻 + payload」
	// 算出来，靠唯一约束挡第二条——原来的 SELECT-then-INSERT 在并发下两条都能插进去。
	digest := sha256.Sum256([]byte(strings.Join([]string{currentUser(r).ID, mb.ID, item.SendAt.Format(time.RFC3339Nano), payloadJSON}, "\x00")))
	item.ID = "sched_" + hex.EncodeToString(digest[:12])
	scheduleAt := queueTimestamp(item.SendAt)
	result, err := a.db.ExecContext(r.Context(), insertIgnoreSQL(databaseDriverSQLite, `INSERT INTO scheduled_sends(id,user_id,mailbox_id,draft_id,batch_id,payload_json,send_at,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, `(id)`), item.ID, currentUser(r).ID, mb.ID, nullableString(draftID), batchID, payloadJSON, scheduleAt, item.Status, now, now)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to schedule send")
		return
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		// 已存在同一份排期：把库里那条原样回给前端（原来的行可能是 pending
		// 或已经发完，发完的不能再假装新建成功）。
		var status string
		if err := a.db.QueryRowContext(r.Context(), `SELECT status FROM scheduled_sends WHERE id=?`, item.ID).Scan(&status); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to schedule send")
			return
		}
		if status != "pending" && status != "sending" {
			respondError(w, http.StatusConflict, "该邮件已有相同时间的排期："+status)
			return
		}
		item.Status = status
		respondJSON(w, http.StatusOK, item)
		return
	}
	respondJSON(w, http.StatusCreated, item)
}

func applyScheduledSendPreview(item *ScheduledSend, payloadJSON string) {
	// 只解预览需要的字段：完整 payload 会顺带把每个附件的 base64 都解成字符串。
	var payload struct {
		Subject string   `json:"subject"`
		To      []string `json:"to"`
		Text    string   `json:"text"`
		HTML    string   `json:"html"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		item.Subject = "(no subject)"
		return
	}
	item.Subject = strings.TrimSpace(payload.Subject)
	if item.Subject == "" {
		item.Subject = "(no subject)"
	}
	item.To = payload.To
	item.Snippet = snippetFrom(payload.Text, payload.HTML)
}

func (a *App) handleCancelScheduledSend(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	var status string
	if err := a.db.QueryRowContext(r.Context(), `SELECT status FROM scheduled_sends WHERE id=? AND user_id=?`, id, user.ID).Scan(&status); err != nil {
		respondError(w, http.StatusNotFound, "scheduled send not found")
		return
	}
	if status != "pending" && status != "failed" {
		badRequest(w, errors.New("scheduled send is not pending"))
		return
	}
	// 带上状态条件：SELECT 之后、UPDATE 之前，发送循环可能已经把它推进到
	// sending/sent，无条件覆盖会把已发出的信改成「已取消」。
	// 取消后这份 payload 永远不会再被用到，里面还压着完整附件；立刻清掉。
	res, err := a.db.ExecContext(r.Context(), `UPDATE scheduled_sends SET status='canceled',payload_json='{}',updated_at=? WHERE id=? AND user_id=? AND status IN ('pending','failed')`, queueTimestamp(a.now()), id, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to cancel scheduled send")
		return
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		respondError(w, http.StatusConflict, "scheduled send is already being sent")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) scheduledSendWorker(ctx context.Context) {
	a.log.Info("scheduled send worker started")
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		if err := a.processDueScheduledSends(ctx); err != nil {
			a.log.Warn("scheduled send worker failed", "error", err)
		}
		select {
		case <-ctx.Done():
			a.log.Info("scheduled send worker stopped")
			return
		case <-ticker.C:
		}
	}
}

func (a *App) smtpEventsCleanupWorker(ctx context.Context) {
	a.log.Info("smtp events cleanup worker started")
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			a.log.Info("smtp events cleanup worker stopped")
			return
		case <-ticker.C:
			a.cleanupStaleEvents(ctx)
		}
	}
}

func (a *App) cleanupStaleEvents(ctx context.Context) {
	cutoff := a.now().UTC().Add(-24 * time.Hour).Format(time.RFC3339Nano)
	for _, table := range []string{"smtp_send_events", "imap_events", "pop3_events"} {
		result, err := a.db.ExecContext(ctx, "DELETE FROM "+table+" WHERE created_at<?", cutoff)
		if err != nil {
			a.log.Warn("event cleanup failed", "table", table, "error", err)
		} else if n, _ := result.RowsAffected(); n > 0 {
			a.log.Debug("event cleanup deleted rows", "table", table, "count", n)
		}
	}
	// 已发送/已取消/失败的定时信没有任何界面入口，payload 里却还有完整的附件 base64
	// （失败行是剥掉附件后的正文/收件人预览）。取消状态历史上有 canceled / cancelled
	// 两种写法（发送循环写前一种、手动取消与管理端换主人写后一种），清理必须两种都
	// 认，否则另一种永远留库。failed 行以前不在清理范围内，会永久累积。
	if _, err := a.db.ExecContext(ctx, `DELETE FROM scheduled_sends WHERE status IN ('sent','canceled','cancelled','failed') AND updated_at<?`,
		queueTimestamp(a.now().UTC().Add(-30*24*time.Hour))); err != nil {
		a.log.Warn("scheduled send cleanup failed", "error", err)
	}
}

// staleScheduledSendGrace 是「sending」允许停留的时长。发送本身有几秒到几十秒
// 的 SMTP 往返，超过这个时长还没落 sent/failed，说明进程在发送途中被杀了。
const staleScheduledSendGrace = 10 * time.Minute

// recoverStaleScheduledSends 把崩溃时卡在 sending 的定时信收尾。
// 它们既不会重发（发送循环只看 pending），用户也取消不了（取消只收 pending/failed），
// 不处理就是永久静默丢失。这里统一标 failed 并写清原因，让用户在列表里看得见；
// 不自动重投，是因为无法确认上一次 SMTP 到底发出去了没有，重投可能重复发信。
func (a *App) recoverStaleScheduledSends(ctx context.Context) {
	cutoff := queueTimestamp(a.now().UTC().Add(-staleScheduledSendGrace))
	// 先取 id 并关掉游标：SQLite 单连接下边读边写会自锁，而且下面要逐行
	// 读回 payload 才能剥掉附件。旧实现一条 UPDATE 把 sending 改成 failed，
	// payload 里几百 KB 到几十 MB 的附件 base64 原样留在库里，失败行又不在
	// 清理任务的删除范围内，等于永久占用。
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM scheduled_sends WHERE status='sending' AND updated_at<?`, cutoff)
	if err != nil {
		a.log.Warn("failed to read stale scheduled sends", "error", err)
		return
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && id != "" {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("failed to scan stale scheduled sends", "error", err)
	}
	rows.Close()
	for _, id := range ids {
		a.markScheduledSendFailed(ctx, id, "发送过程被中断，请到「已发送」确认后重发")
	}
	if len(ids) > 0 {
		a.log.Warn("recovered stale scheduled sends", "count", len(ids))
	}
}

func (a *App) processDueScheduledSends(ctx context.Context) error {
	a.recoverStaleScheduledSends(ctx)
	rows, err := a.db.QueryContext(ctx, `SELECT id,mailbox_id,draft_id FROM scheduled_sends WHERE status='pending' AND send_at<=? ORDER BY send_at LIMIT 20`, queueTimestamp(a.now()))
	if err != nil {
		return err
	}
	type dueItem struct {
		id, mailboxID, draftID string
	}
	items := []dueItem{}
	for rows.Next() {
		var item dueItem
		var draftID sql.NullString
		if err := rows.Scan(&item.id, &item.mailboxID, &draftID); err != nil {
			rows.Close()
			return err
		}
		if draftID.Valid {
			item.draftID = draftID.String
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, item := range items {
		var payloadJSON string
		if err := a.db.QueryRowContext(ctx, `SELECT payload_json FROM scheduled_sends WHERE id=?`, item.id).Scan(&payloadJSON); err != nil {
			a.log.Warn("failed to load scheduled send payload", "id", item.id, "error", err)
			_, _ = a.db.ExecContext(ctx, `UPDATE scheduled_sends SET status='failed',error=?,updated_at=? WHERE id=? AND status='pending'`, "定时内容读取失败，请重发", queueTimestamp(a.now()), item.id)
			continue
		}
		a.processScheduledSend(ctx, item.id, item.mailboxID, item.draftID, payloadJSON)
	}
	return nil
}

func (a *App) processScheduledSend(ctx context.Context, id, mailboxID, draftID, payloadJSON string) {
	now := queueTimestamp(a.now())
	res, err := a.db.ExecContext(ctx, `UPDATE scheduled_sends SET status='sending',updated_at=? WHERE id=? AND status='pending'`, now, id)
	if err != nil {
		a.log.Warn("failed to claim scheduled send", "id", id, "error", err)
		return
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return
	}
	var payload scheduledSendPayload
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		a.markScheduledSendFailed(ctx, id, "invalid scheduled payload")
		return
	}
	mb, err := a.mailboxByID(ctx, mailboxID)
	if err != nil || mb.Status != "active" {
		a.markScheduledSendFailed(ctx, id, "mailbox not found")
		return
	}
	// 域名停用后 Webmail 立即发送已被拒绝，到点的排期也不能外发。
	if active, derr := a.domainActive(ctx, mb.DomainID); derr != nil || !active {
		a.markScheduledSendFailed(ctx, id, "domain disabled")
		return
	}
	user, err := a.userByID(ctx, mb.UserID)
	if err != nil || user.Disabled || !userHasPermission(user, PermissionMailSchedule) || !userHasPermission(user, PermissionMailSend) {
		// 停用账号的排期不能在封禁后继续外发。SMTP 提交与规则转发都查
		// user.Disabled，只有这里漏了。
		a.markScheduledSendFailed(ctx, id, "mail send permission revoked")
		return
	}
	// 草稿被删除/移出草稿箱后，排期行里的 payload 仍是一份完整快照，
	// 到点照样会发。用户删草稿的意图是取消，不是把它排进队列后再发一封。
	// 分别定时发送时只有第一条排期带 draftID，其余收件人的行靠 batchID 找回
	// 同一个草稿状态，否则删掉草稿后其余收件人照常收到。
	draftToCheck := draftID
	if draftToCheck == "" && payload.BatchID != "" {
		draftToCheck = a.scheduledSendBatchDraftID(ctx, payload.BatchID)
	}
	if draftToCheck != "" {
		editable, draftErr := a.scheduledDraftStillEditable(ctx, draftToCheck)
		if draftErr != nil {
			a.markScheduledSendFailed(ctx, id, "draft state unavailable")
			return
		}
		if !editable {
			a.markScheduledSendCanceled(ctx, id, "草稿已删除或移出草稿箱，定时发送已取消")
			return
		}
	}
	compose := mailComposeInput{MailboxID: payload.MailboxID, From: payload.From, FromName: payload.FromName, To: payload.To, CC: payload.CC, BCC: payload.BCC, Subject: payload.Subject, Text: payload.Text, HTML: payload.HTML, InReplyTo: payload.InReplyTo, References: payload.References, Attachments: payload.Attachments}
	if _, err := a.sendMailNow(ctx, user, mb, compose); err != nil {
		// 限流是临时性的：改回 pending 并顺延 60 秒，而不是直接终态失败（BUG-015）。
		if errors.Is(err, errSMTPRateLimited) {
			retryAt := queueTimestamp(a.now().Add(time.Minute))
			if _, uerr := a.db.ExecContext(ctx, `UPDATE scheduled_sends SET status='pending',send_at=?,error=?,updated_at=? WHERE id=? AND status='sending'`, retryAt, "发送限流，已顺延重试："+err.Error(), queueTimestamp(a.now()), id); uerr == nil {
				return
			}
		}
		a.markScheduledSendFailed(ctx, id, err.Error())
		return
	}
	if draftID != "" {
		// 这封已经发出，草稿留在 Drafts 里反而会让用户以为没发；清理它。
		// 必须走「不触发删草稿取消排期」的删除：同一批次的其它收件人排期还没到点，
		// 用普通 deleteMessage 会把它们一起取消。
		if err := a.deleteMessageAfterScheduledSend(ctx, draftID); err != nil {
			a.log.Warn("failed to remove draft after scheduled send", "draft_id", draftID, "error", err)
		}
	}
	sentAt := queueTimestamp(a.now())
	// 发完就把 payload 清掉：附件 base64 一封几十 MB，sent 行不会再被重发，
	// 留着只是把邮件正文和附件在库里再存一份。
	if _, err := a.db.ExecContext(ctx, `UPDATE scheduled_sends SET status='sent',sent_at=?,updated_at=?,error='',payload_json='' WHERE id=?`, sentAt, sentAt, id); err != nil {
		a.log.Warn("failed to mark scheduled send sent", "id", id, "error", err)
	}
}

func (a *App) markScheduledSendFailed(ctx context.Context, id, message string) {
	// 失败行要在「定时发送」列表里还能看出是哪封邮件：主题、收件人和摘要都来自
	// payload，整份清空后界面只剩「(no subject)」，用户根本不知道哪封失败。
	// 附件 base64 是唯一的体积来源，失败时只剥掉附件，其余预览字段保留。
	payload := a.scheduledSendFailurePayload(ctx, id)
	// 带 status 条件：发送成功的分支会写 status='sent'，无条件 UPDATE 会把
	// 一封已经发出去的信改回 failed（并发重试或收尾顺序颠倒时就会发生）。
	// 但 worker 领取时会把行标成 'sending'，失败路径必须还能改它，否则会卡在
	// 'sending' 上永不回收。
	result, err := a.db.ExecContext(ctx, `UPDATE scheduled_sends SET status='failed',error=?,payload_json=?,updated_at=? WHERE id=? AND status IN ('pending','sending')`, message, payload, queueTimestamp(a.now()), id)
	if err != nil {
		a.log.Warn("failed to mark scheduled send failed", "id", id, "error", err)
		return
	}
	if affected, _ := result.RowsAffected(); affected == 0 {
		a.log.Warn("scheduled send was no longer pending; kept its current status", "id", id, "error", message)
	}
}

// scheduledSendFailurePayload 读取当前 payload 并去掉附件；读不到就返回空串
// （与旧行为一致，不让失败路径再失败一次）。
func (a *App) scheduledSendFailurePayload(ctx context.Context, id string) string {
	var raw string
	if err := a.db.QueryRowContext(ctx, `SELECT payload_json FROM scheduled_sends WHERE id=?`, id).Scan(&raw); err != nil {
		return ""
	}
	var payload scheduledSendPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return ""
	}
	payload.Attachments = nil
	return jsonEncode(payload)
}

func (a *App) markScheduledSendCanceled(ctx context.Context, id, message string) {
	if _, err := a.db.ExecContext(ctx, `UPDATE scheduled_sends SET status='canceled',error=?,payload_json='',updated_at=? WHERE id=? AND status IN ('pending','sending')`, message, queueTimestamp(a.now()), id); err != nil {
		a.log.Warn("failed to mark scheduled send canceled", "id", id, "error", err)
	}
}

// scheduledSendBatchDraftID 找批次里仍挂着的草稿。分别定时发送只有第一条排期
// 带 draft_id；其余收件人的行在到点时靠它判断「草稿是否还在草稿箱」。
func (a *App) scheduledSendBatchDraftID(ctx context.Context, batchID string) string {
	if strings.TrimSpace(batchID) == "" {
		return ""
	}
	var draftID sql.NullString
	err := a.db.QueryRowContext(ctx, `SELECT draft_id FROM scheduled_sends WHERE batch_id=? AND draft_id IS NOT NULL LIMIT 1`, batchID).Scan(&draftID)
	if err != nil || !draftID.Valid {
		return ""
	}
	return draftID.String
}

// cancelScheduledSendsForDeletedDraft must run before the messages row is
// deleted: the FK scheduled_sends.draft_id references messages ON DELETE SET
// NULL, so after the delete there is nothing left to match.
//
// 分别定时发送时只有第一条排期挂 draft_id，其余收件人的行靠 batch_id 关联；
// 只按 draft_id 取消会让「删草稿」只撤掉第一个收件人，其余照常发出。
func (a *App) cancelScheduledSendsForDeletedDraft(ctx context.Context, draftID string) {
	if draftID == "" {
		return
	}
	now := queueTimestamp(a.now())
	const message = "草稿已删除，定时发送已取消"
	// 先取出该草稿所属的批次并关闭游标：SQLite 单连接下边读边写会自锁。
	batchIDs := []string{}
	// batch_id 由客户端提供，不同用户的批次可能撞名。取消动作必须限定在草稿
	// 所属用户内：否则删自己的草稿会连带取消别人的排期（UPDATE 只按 batch_id）。
	var ownerID string
	if err := a.db.QueryRowContext(ctx, `SELECT mb.user_id FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id WHERE m.id=?`, draftID).Scan(&ownerID); err != nil || ownerID == "" {
		if err != nil {
			a.log.Warn("failed to resolve draft owner for scheduled send cancel", "draft_id", draftID, "error", err)
		}
		return
	}
	rows, err := a.db.QueryContext(ctx, `SELECT DISTINCT batch_id FROM scheduled_sends WHERE user_id=? AND draft_id=? AND batch_id<>''`, ownerID, draftID)
	if err != nil {
		a.log.Warn("failed to read scheduled send batches for deleted draft", "draft_id", draftID, "error", err)
	} else {
		for rows.Next() {
			var batchID string
			if rows.Scan(&batchID) == nil && batchID != "" {
				batchIDs = append(batchIDs, batchID)
			}
		}
		if err := rows.Err(); err != nil {
			a.log.Warn("failed to scan scheduled send batches for deleted draft", "draft_id", draftID, "error", err)
		}
		rows.Close()
	}
	for _, batchID := range batchIDs {
		if _, err := a.db.ExecContext(ctx, `UPDATE scheduled_sends SET status='canceled',error=?,payload_json='',updated_at=? WHERE user_id=? AND batch_id=? AND status='pending'`, message, now, ownerID, batchID); err != nil {
			a.log.Warn("failed to cancel scheduled send batch for deleted draft", "draft_id", draftID, "batch_id", batchID, "error", err)
		}
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE scheduled_sends SET status='canceled',error=?,payload_json='',updated_at=? WHERE user_id=? AND draft_id=? AND status='pending'`, message, now, ownerID, draftID); err != nil {
		a.log.Warn("failed to cancel scheduled sends for deleted draft", "draft_id", draftID, "error", err)
	}
}

// scheduledDraftStillEditable reports whether the draft is still in a drafts
// folder. Moving it to Trash is the normal "delete" path in the message list,
// so a missing draft_id (row deleted) or a non-drafts folder both mean the
// snapshot must not be sent.
func (a *App) scheduledDraftStillEditable(ctx context.Context, draftID string) (bool, error) {
	var role, name string
	err := a.db.QueryRowContext(ctx, `SELECT COALESCE(f.role,''),COALESCE(f.name,'') FROM messages m JOIN folders f ON f.id=m.folder_id WHERE m.id=?`, draftID).Scan(&role, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return strings.EqualFold(role, "drafts") || strings.EqualFold(name, "Drafts"), nil
}

// pendingScheduledSendIDsForDraft is the maildir-cleanup variant: the caller
// may delete the row only if raw_path still matches, so it must capture the
// schedule ids first and cancel them after a confirmed delete.
func (a *App) pendingScheduledSendIDsForDraft(ctx context.Context, draftID string) []string {
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM scheduled_sends WHERE status='pending' AND (draft_id=? OR (batch_id<>'' AND batch_id IN (SELECT batch_id FROM scheduled_sends WHERE draft_id=? AND batch_id<>'')))`, draftID, draftID)
	if err != nil {
		a.log.Warn("failed to read scheduled sends for deleted draft", "draft_id", draftID, "error", err)
		return nil
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && id != "" {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("scheduled sends for deleted draft read incompletely", "draft_id", draftID, "error", err)
	}
	return ids
}

func (a *App) cancelScheduledSendIDs(ctx context.Context, ids []string, message string) {
	for _, id := range ids {
		a.markScheduledSendCanceled(ctx, id, message)
	}
}

// localDomainIsActive is isLocalDomainAddress with the query error propagated.
// SMTP submission must not turn a database blip into "relay not configured",
// which is a permanent 550 for the client.
func (a *App) localDomainIsActive(ctx context.Context, address string) (bool, error) {
	parts := strings.Split(normalizeEmail(address), "@")
	if len(parts) != 2 || parts[1] == "" {
		return false, nil
	}
	var count int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM domains WHERE name=? AND status='active'`, parts[1]).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

func (a *App) handleMarkRead(w http.ResponseWriter, r *http.Request) {
	msg, err := a.loadMessageForRequest(r, chi.URLParam(r, "id"), false)
	if err != nil {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	var req struct {
		Read *bool `json:"read"`
	}
	_ = decodeJSON(r, &req)
	read := true
	if req.Read != nil {
		read = *req.Read
	}
	if err := a.applyMessageRead(r.Context(), msg, read); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update message")
		return
	}
	// 外部导入件在本地列表里打开时走的就是这个接口；账号开了「同步已读状态」
	// 就把 \Seen 推到远端，否则网页读了、手机上还是未读。
	a.externalIMAPSyncReadStateOnServer(r.Context(), []string{msg.ID}, read)
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "read": read})
}

func (a *App) handleStar(w http.ResponseWriter, r *http.Request) {
	msg, err := a.loadMessageForRequest(r, chi.URLParam(r, "id"), false)
	if err != nil {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	var req struct {
		Starred *bool `json:"starred"`
	}
	_ = decodeJSON(r, &req)
	starred := !msg.IsStarred
	if req.Starred != nil {
		starred = *req.Starred
	}
	if err := a.applyMessageStar(r.Context(), msg, starred); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update message")
		return
	}
	// 外部导入件：星标同样要落到原邮箱，否则手机上看到的还是没有星。
	a.externalIMAPSyncStarStateOnServer(r.Context(), []string{msg.ID}, starred)
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "starred": starred})
}

func (a *App) handleMove(w http.ResponseWriter, r *http.Request) {
	msg, err := a.loadMessageForRequest(r, chi.URLParam(r, "id"), false)
	if err != nil {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	var req struct {
		Folder            string `json:"folder"`
		ExternalAccountID string `json:"externalAccountId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	normalizedFolder, err := normalizeFolderNameForUser(req.Folder)
	if err != nil {
		badRequest(w, err)
		return
	}
	// 不归一化就往下走时，前端传 "inbox"/" sent " 会让「已在该文件夹」的 409
	// 守卫查不到行，接口回 200 而邮件原地不动。
	req.Folder = normalizedFolder
	// 外部账号视图里「移入垃圾邮件/回收站」要落到镜像文件夹，不能新建同名系统
	// 文件夹：外部列表只认镜像文件夹，落到别处等于邮件消失。调用方带上
	// externalAccountId 才走这条路径，普通视图行为不变。
	if strings.TrimSpace(req.ExternalAccountID) != "" {
		var mappedAccount string
		_ = a.db.QueryRowContext(r.Context(), `SELECT account_id FROM external_imap_messages WHERE local_message_id=? LIMIT 1`, msg.ID).Scan(&mappedAccount)
		if mappedAccount == req.ExternalAccountID {
			if mirror, ok := a.externalIMAPMirrorFolderNameForRole(r.Context(), mappedAccount, req.Folder); ok {
				req.Folder = mirror
			}
		}
	}
	// 外部导入件落到非镜像文件夹后，外部视图按 folder_id 过滤会看不到它，
	// 映射还在、同步也不会重新导入。宁可拒绝，也不要让邮件静默消失。
	if mappings, mapErr := a.externalIMAPMappingsForMessage(r.Context(), msg.ID); mapErr == nil && len(mappings) > 0 {
		if !a.externalIMAPFolderIsMirror(r.Context(), msg.MailboxID, mappings[0].AccountID, req.Folder) {
			badRequest(w, errors.New("外部邮箱邮件只能移到该账号的镜像文件夹"))
			return
		}
	}
	// 目标就是当前文件夹时不能再往下走：ensureFolder 命中已有行、远端 MOVE 与
	// maildir rename 都按「已在目标」早退，整条链返回成功、界面弹「已移动」，
	// 邮件却原地不动。外部镜像按角色解析后尤其容易撞上（在 Gmail 收件箱里选
	// 「移动到 → 收件箱」），这里明确告诉调用方没有发生移动。
	var targetFolderID string
	if err := a.db.QueryRowContext(r.Context(), `SELECT id FROM folders WHERE mailbox_id=? AND name=?`, msg.MailboxID, req.Folder).Scan(&targetFolderID); err == nil && targetFolderID == msg.FolderID {
		respondError(w, http.StatusConflict, "邮件已在该文件夹中")
		return
	}
	if err := a.applyMessageMove(r.Context(), msg, req.Folder); err != nil {
		if isExternalIMAPRemoteMutationError(err) {
			// R7 BUG-002：底层 net/IMAP/DB 错误只写日志，响应只给固定文案。
			a.log.Warn("external imap remote mutation failed", "message", msg.ID, "error", err)
			respondError(w, http.StatusBadGateway, "外部邮箱远端操作失败，请稍后重试")
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to move message")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) folderByID(ctx context.Context, folderID, mailboxID string) (*MailFolder, error) {
	row := a.db.QueryRowContext(ctx, `SELECT f.id,f.name,f.role,
		COALESCE(SUM(CASE WHEN m.is_read=0 THEN 1 ELSE 0 END),0) AS unread,
		COUNT(m.id) AS total,
		f.sort_order,f.uid_validity,f.uid_next,f.highest_modseq
		FROM folders f LEFT JOIN messages m ON m.folder_id=f.id
		WHERE f.id=? AND f.mailbox_id=? GROUP BY f.id,f.name,f.role,f.sort_order,f.uid_validity,f.uid_next,f.highest_modseq`, folderID, mailboxID)
	var f MailFolder
	if err := row.Scan(&f.ID, &f.Name, &f.Role, &f.UnreadCount, &f.TotalCount, &f.SortOrder, &f.UIDValidity, &f.UIDNext, &f.HighestModSeq); err != nil {
		return nil, err
	}
	return &f, nil
}

func normalizeCustomFolderName(raw string) (string, error) {
	name := strings.Join(strings.Fields(raw), " ")
	if name == "" {
		return "", errors.New("folder name is required")
	}
	if len([]rune(name)) > 48 {
		return "", errors.New("folder name is too long")
	}
	if strings.ContainsAny(name, `/\:`) || strings.Contains(name, "..") {
		return "", errors.New("folder name contains invalid characters")
	}
	// maildir++ 里子文件夹就是「.名字」目录：允许自定义名以点开头的话，
	// "." 会直接指到 Inbox 目录、".Sent" 会和系统 Sent 共用同一个目录，
	// 邮件在两边反复搬迁。
	if strings.HasPrefix(name, ".") {
		return "", errors.New("folder name must not start with a dot")
	}
	for _, r := range name {
		if r < 32 || r == 127 {
			return "", errors.New("folder name contains invalid characters")
		}
	}
	// 系统文件夹与它们的常见显示别名不能给自定义文件夹用：侧栏会出现两个
	// 「已删除」、移动目标与回收站/垃圾邮件/归档语义全部按名字判断，历史上
	// 自建「已删除」文件夹里的删除会直接跳过 Trash 永久删信。
	if reservedSystemFolderName(name) {
		return "", errors.New("文件夹名称与系统文件夹冲突")
	}
	return name, nil
}

// reservedSystemFolderName 是系统文件夹的规范名及其中英文显示别名。只用于
// 新建自定义文件夹（含规则/移动目标经 normalizeCustomFolderName 落库的路径）；
// 读取历史文件夹时不据此改名，避免动既有数据。
func reservedSystemFolderName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "inbox", "收件箱",
		"sent", "sent items", "sent messages", "已发送", "已发邮件", "已发送邮件",
		"drafts", "draft", "草稿", "草稿箱",
		"archive", "archives", "归档", "存档", "已归档",
		"spam", "junk", "junk email", "垃圾邮件", "垃圾箱", "广告邮件",
		"trash", "deleted", "deleted items", "deleted messages", "bin", "已删除", "已删除邮件", "回收站":
		return true
	}
	return false
}

func normalizeFolderNameForUser(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if isSystemFolderName(name) {
		switch strings.ToLower(name) {
		case "inbox":
			return "Inbox", nil
		case "sent":
			return "Sent", nil
		case "drafts":
			return "Drafts", nil
		case "archive":
			return "Archive", nil
		case "spam":
			return "Spam", nil
		case "trash":
			return "Trash", nil
		}
	}
	return normalizeCustomFolderName(raw)
}

func isSystemFolderName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "inbox", "sent", "drafts", "archive", "spam", "trash":
		return true
	default:
		return false
	}
}

func (a *App) handleDeleteMessage(w http.ResponseWriter, r *http.Request) {
	msg, err := a.loadMessageForRequest(r, chi.URLParam(r, "id"), false)
	if err != nil {
		respondError(w, http.StatusNotFound, "message not found")
		return
	}
	if err := a.applyMessageDelete(r.Context(), msg); err != nil {
		if isExternalIMAPRemoteMutationError(err) {
			// R7 BUG-002：底层 net/IMAP/DB 错误只写日志，响应只给固定文案。
			a.log.Warn("external imap remote mutation failed", "message", msg.ID, "error", err)
			respondError(w, http.StatusBadGateway, "外部邮箱远端操作失败，请稍后重试")
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to delete message")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleAttachment(w http.ResponseWriter, r *http.Request) {
	attID := chi.URLParam(r, "id")
	inline := r.URL.Query().Get("inline") == "1"
	// 一条查询同时拿到附件、所属邮箱和「是不是外部账号导入件」。以前是
	// SELECT 附件 → loadMessageForReadRequest → 再 COUNT 一次外部映射，
	// 打开一个附件要跑 3~4 次库。
	row := a.db.QueryRowContext(r.Context(), `SELECT a.filename,a.content_type,a.size_bytes,a.storage_path,m.mailbox_id,m.id,
		EXISTS(SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=a.message_id)
		FROM attachments a JOIN messages m ON m.id=a.message_id WHERE a.id=?`, attID)
	var filename, contentType, path, mailboxID, messageID string
	var size int64
	var external int
	if err := row.Scan(&filename, &contentType, &size, &path, &mailboxID, &messageID, &external); err != nil {
		respondError(w, http.StatusNotFound, "attachment not found")
		return
	}
	if external > 0 {
		respondError(w, http.StatusNotFound, "attachment not found")
		return
	}
	access, err := a.mailboxReadAccessWithID(r, mailboxID)
	if err != nil || (!access.Owner && !access.AllowAttachments) {
		respondError(w, http.StatusNotFound, "attachment not found")
		return
	}
	// 附件必须和正文同一可见性：scope=custom 只共享了某些文件夹/标签时，
	// 不能凭附件 id 下载未共享邮件里的文件。
	if !a.mailboxShareCanReadMessage(r.Context(), access, messageID) {
		respondError(w, http.StatusNotFound, "attachment not found")
		return
	}
	if ok, err := pathIsUnderRoot(filepath.Join(a.config().DataDir, "attachments"), path); err != nil || !ok {
		respondError(w, http.StatusNotFound, "attachment not found")
		return
	}
	f, err := openAttachmentUnderRoot(filepath.Join(a.config().DataDir, "attachments"), path)
	if err != nil {
		respondError(w, http.StatusNotFound, "attachment file missing")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		respondError(w, http.StatusNotFound, "attachment file missing")
		return
	}
	serveAttachmentFile(w, r, f, info, filename, contentType, inline)
}

// serveAttachmentFile centralises the download/inline response contract shared
// by webmail, admin and external-mailbox attachment endpoints.
func serveAttachmentFile(w http.ResponseWriter, r *http.Request, f *os.File, info os.FileInfo, filename, contentType string, inline bool) {
	if inline {
		mediaType, ok := inlineImageFileType(f, contentType)
		if !ok {
			respondError(w, http.StatusNotFound, "attachment not found")
			return
		}
		writeInlineImageHeaders(w, mediaType, filename)
		http.ServeContent(w, r, filename, info.ModTime(), f)
		return
	}
	w.Header().Set("Content-Type", downloadAttachmentContentType(contentType))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", attachmentDownloadCSP)
	w.Header().Set("Content-Disposition", attachmentDisposition(filename))
	w.Header().Set("Cache-Control", "private, no-store")
	// ServeContent 负责 Content-Length / Range / If-Modified-Since：大附件可以断点续传、
	// 音视频能拖动进度，失败重下不必从头再来。不要自己先写 Content-Length——206
	// 响应的长度会与实际字节数不符。
	http.ServeContent(w, r, filename, info.ModTime(), f)
}

func (a *App) handleAdminAttachment(w http.ResponseWriter, r *http.Request) {
	attID := chi.URLParam(r, "id")
	inline := r.URL.Query().Get("inline") == "1"
	row := a.db.QueryRowContext(r.Context(), `SELECT filename,content_type,size_bytes,storage_path FROM attachments WHERE id=?`, attID)
	var filename, contentType, path string
	var size int64
	if err := row.Scan(&filename, &contentType, &size, &path); err != nil {
		respondError(w, http.StatusNotFound, "attachment not found")
		return
	}
	if ok, err := pathIsUnderRoot(filepath.Join(a.config().DataDir, "attachments"), path); err != nil || !ok {
		respondError(w, http.StatusNotFound, "attachment not found")
		return
	}
	f, err := openAttachmentUnderRoot(filepath.Join(a.config().DataDir, "attachments"), path)
	if err != nil {
		respondError(w, http.StatusNotFound, "attachment file missing")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		respondError(w, http.StatusNotFound, "attachment file missing")
		return
	}
	serveAttachmentFile(w, r, f, info, filename, contentType, inline)
}

// maxSSEConnectionsPerUser bounds how many event streams one account may hold.
//
// Each stream costs a goroutine and a ticker for as long as it stays open, so without
// a cap a single account could pin an unbounded number of them.
const maxSSEConnectionsPerUser = 8

func (a *App) handleEvents(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	if user == nil {
		respondError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if !a.acquireSSESlot(user.ID) {
		respondError(w, http.StatusTooManyRequests, "打开的实时连接过多，请关闭其他标签页后重试")
		return
	}
	defer a.releaseSSESlot(user.ID)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// 事件流会持续到客户端关闭，server 级的 WriteTimeout 不能套在它身上；
	// 只清除当前连接的写截止时间，其他请求仍受超时保护。
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	flusher, _ := w.(http.Flusher)
	if _, err := fmt.Fprintf(w, "event: sync\ndata: {\"status\":\"connected\"}\n\n"); err != nil {
		return
	}
	if flusher != nil {
		flusher.Flush()
	}
	syncEvents, unsubscribe := a.subscribeSyncEvents(user.ID)
	defer unsubscribe()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-syncEvents:
			// 写截止时间已清空，写错误是发现客户端失联的唯一信号：写失败必须退出，
			// 否则心跳会一直往死连接里写，白占一个 SSE 槽位和 goroutine。
			if _, err := fmt.Fprint(w, "event: sync\ndata: {\"status\":\"updated\"}\n\n"); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		case t := <-ticker.C:
			if _, err := fmt.Fprintf(w, "event: heartbeat\ndata: {\"time\":\"%s\"}\n\n", t.UTC().Format(time.RFC3339)); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func (a *App) acquireSSESlot(userID string) bool {
	a.syncEventsMu.Lock()
	defer a.syncEventsMu.Unlock()
	if a.sseConnections == nil {
		a.sseConnections = make(map[string]int)
	}
	if a.sseConnections[userID] >= maxSSEConnectionsPerUser {
		return false
	}
	a.sseConnections[userID]++
	return true
}

func (a *App) releaseSSESlot(userID string) {
	a.syncEventsMu.Lock()
	defer a.syncEventsMu.Unlock()
	if a.sseConnections[userID] <= 1 {
		delete(a.sseConnections, userID)
		return
	}
	a.sseConnections[userID]--
}

func (a *App) subscribeSyncEvents(userID string) (<-chan struct{}, func()) {
	client := make(chan struct{}, 1)
	a.syncEventsMu.Lock()
	if a.syncEventClients == nil {
		a.syncEventClients = make(map[chan struct{}]string)
	}
	a.syncEventClients[client] = userID
	a.syncEventsMu.Unlock()
	return client, func() {
		a.syncEventsMu.Lock()
		delete(a.syncEventClients, client)
		a.syncEventsMu.Unlock()
	}
}

// publishSyncEventToAll wakes every open stream. Used when a change cannot be
// attributed to a mailbox, and as the fallback when the audience lookup fails.
func (a *App) publishSyncEventToAll() {
	a.syncEventsMu.Lock()
	defer a.syncEventsMu.Unlock()
	for client := range a.syncEventClients {
		select {
		case client <- struct{}{}:
		default:
		}
	}
}

func (a *App) publishSyncEventToUsers(userIDs map[string]struct{}) {
	if len(userIDs) == 0 {
		return
	}
	a.syncEventsMu.Lock()
	defer a.syncEventsMu.Unlock()
	for client, owner := range a.syncEventClients {
		if _, ok := userIDs[owner]; !ok {
			continue
		}
		select {
		case client <- struct{}{}:
		default:
		}
	}
}

// publishSyncEventForCounts delivers one maildir run's event to the clients that can
// see what changed.
//
// Before this, every sync woke every open stream: one user receiving mail refreshed
// every other logged-in browser, which is both a thundering herd and a timing signal
// that somebody on the server just got mail.
func (a *App) publishSyncEventForCounts(ctx context.Context, counts maildirSyncCounts) {
	if counts.broadcast || len(counts.affectedMailboxIDs) == 0 {
		a.publishSyncEventToAll()
		return
	}
	mailboxIDs := make([]string, 0, len(counts.affectedMailboxIDs))
	for id := range counts.affectedMailboxIDs {
		mailboxIDs = append(mailboxIDs, id)
	}
	a.publishSyncEventForMailboxes(ctx, mailboxIDs)
}

// publishSyncEventForMailboxes notifies the owner of each mailbox plus anyone holding a
// live share of it.
//
// The audience is resolved at publish time rather than at subscribe time on purpose: a
// mailbox created or shared during a long-lived stream still reaches that stream.
func (a *App) publishSyncEventForMailboxes(ctx context.Context, mailboxIDs []string) {
	users, err := a.usersForMailboxes(ctx, mailboxIDs)
	if err != nil {
		// A failed lookup must not cost anyone their live refresh.
		a.log.Warn("failed to resolve sync event audience", "error", err)
		a.publishSyncEventToAll()
		return
	}
	a.publishSyncEventToUsers(users)
}

func (a *App) usersForMailboxes(ctx context.Context, mailboxIDs []string) (map[string]struct{}, error) {
	users := map[string]struct{}{}
	now := queueTimestamp(a.now())
	for _, mailboxID := range mailboxIDs {
		var owner string
		if err := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&owner); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, err
		}
		if strings.TrimSpace(owner) != "" {
			users[owner] = struct{}{}
		}
		rows, err := a.db.QueryContext(ctx, `SELECT shared_with_user_id FROM mailbox_shares
			WHERE mailbox_id=? AND revoked_at IS NULL AND left_at IS NULL AND (expires_at IS NULL OR expires_at>?)`, mailboxID, now)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var sharedWith string
			if err := rows.Scan(&sharedWith); err != nil {
				rows.Close()
				return nil, err
			}
			if strings.TrimSpace(sharedWith) != "" {
				users[sharedWith] = struct{}{}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return users, nil
}

func (a *App) mailboxForCurrentUser(r *http.Request) (*Mailbox, error) {
	return a.mailboxForCurrentUserWithID(r, r.URL.Query().Get("mailboxId"))
}

func (a *App) mailboxForCurrentUserWithID(r *http.Request, mailboxID string) (*Mailbox, error) {
	user := currentUser(r)
	if user == nil {
		return nil, errors.New("no user")
	}
	mailboxID = strings.TrimSpace(mailboxID)
	if mailboxID != "" {
		row := a.db.QueryRowContext(r.Context(), `SELECT id,user_id,domain_id,local_part,address,display_name,quota_mb,status,created_at
			FROM mailboxes WHERE id=? AND user_id=? AND status='active' AND EXISTS (SELECT 1 FROM domains d WHERE d.id=mailboxes.domain_id AND d.status='active')`, mailboxID, user.ID)
		var m Mailbox
		var created string
		if err := row.Scan(&m.ID, &m.UserID, &m.DomainID, &m.LocalPart, &m.Address, &m.DisplayName, &m.QuotaMB, &m.Status, &created); err != nil {
			return nil, err
		}
		m.UserEmail = user.Email
		m.CreatedAt = parseTime(created)
		return &m, nil
	}
	return a.mailboxForUser(r.Context(), user.ID)
}

func (a *App) mailboxByAddress(ctx context.Context, address string) (*Mailbox, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,domain_id,local_part,address,display_name,quota_mb,status,created_at FROM mailboxes WHERE address=? AND status='active'`, normalizeEmail(address))
	var m Mailbox
	var created string
	if err := row.Scan(&m.ID, &m.UserID, &m.DomainID, &m.LocalPart, &m.Address, &m.DisplayName, &m.QuotaMB, &m.Status, &created); err != nil {
		return nil, err
	}
	m.CreatedAt = parseTime(created)
	return &m, nil
}

func (a *App) loadMessageForRequest(r *http.Request, id string, includeBody bool) (*MailMessage, error) {
	user := currentUser(r)
	// 列表和正文读取都要求邮箱/域名 active；这里以前只校验归属，停用邮箱里
	// 的邮件仍可按 id 标已读、星标、移动、删除，OpenAPI 单封读取也走这条路径。
	row := a.db.QueryRowContext(r.Context(), `SELECT m.id FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id JOIN domains d ON d.id=mb.domain_id
		WHERE m.id=? AND mb.user_id=? AND mb.status='active' AND d.status='active'`, id, user.ID)
	var messageID string
	if err := row.Scan(&messageID); err != nil {
		return nil, err
	}
	return a.messageByID(r.Context(), messageID, includeBody)
}

func (a *App) messageByID(ctx context.Context, id string, includeBody bool) (*MailMessage, error) {
	row := a.db.QueryRowContext(ctx, `SELECT m.id,COALESCE(m.mailbox_id,''),COALESCE(m.recipient_addr,''),COALESCE(m.folder_id,''),COALESCE(f.name,'Unregistered'),m.message_uid,m.imap_uid,m.imap_modseq,m.message_id,COALESCE(m.thread_id,''),m.subject,m.from_addr,COALESCE(m.from_name,''),m.to_addrs,m.cc_addrs,m.bcc_addrs,m.sent_at,m.received_at,m.snippet,m.body_text,m.body_html,m.is_read,m.is_starred,m.has_attachments,m.size_bytes,COALESCE(m.auth_results,''),COALESCE(m.auth_spf,'unknown'),COALESCE(m.auth_dkim,'unknown'),COALESCE(m.auth_dmarc,'unknown'),COALESCE(m.received_spf,''),COALESCE(m.reply_to,''),COALESCE(m.in_reply_to,''),COALESCE(m.msg_references,''),COALESCE(mb.address,'')
		FROM messages m LEFT JOIN folders f ON f.id=m.folder_id LEFT JOIN mailboxes mb ON mb.id=m.mailbox_id WHERE m.id=?`, id)
	msg, err := scanMessageFull(row, includeBody)
	if err != nil {
		return nil, err
	}
	if includeBody {
		atts, err := a.attachmentsForMessage(ctx, id)
		if err != nil {
			return nil, err
		}
		msg.Attachments = atts
	}
	labels, err := a.labelsForMessage(ctx, id)
	if err != nil {
		return nil, err
	}
	msg.Labels = labels
	if includeBody {
		_ = a.db.QueryRowContext(ctx, `SELECT id,status FROM send_queue WHERE sent_message_id=? ORDER BY created_at DESC,id DESC LIMIT 1`, id).Scan(&msg.SendQueueID, &msg.SendQueueStatus)
	}
	return &msg, nil
}

func (a *App) insertMessage(ctx context.Context, msg storedMessage, attachments []AttachmentInput) (string, error) {
	return a.insertMessageWithDB(ctx, a.db, msg, attachments)
}

type dbExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type dbQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (a *App) insertMessageWithDB(ctx context.Context, db dbExecutor, msg storedMessage, attachments []AttachmentInput) (string, error) {
	id := newID("mail")
	now := a.now().UTC().Format(time.RFC3339Nano)
	hasAttachments := len(attachments) > 0
	size := int64(len(msg.BodyText) + len(msg.BodyHTML))
	for i := range attachments {
		decoded, err := attachments[i].contentBytes()
		if err != nil {
			return "", err
		}
		size += int64(len(decoded))
	}
	if err := a.ensureMailboxQuotaAvailable(ctx, db, msg.MailboxID, size); err != nil {
		return "", err
	}
	var mailboxID, folderID any
	if strings.TrimSpace(msg.MailboxID) != "" {
		mailboxID = msg.MailboxID
	}
	if strings.TrimSpace(msg.FolderID) != "" {
		folderID = msg.FolderID
	}
	imapUID, imapModSeq := int64(0), int64(1)
	if strings.TrimSpace(msg.FolderID) != "" {
		meta, err := a.nextIMAPMetadata(ctx, db, msg.FolderID)
		if err != nil {
			return "", err
		}
		imapUID, imapModSeq = meta.UID, meta.ModSeq
	}
	recipientAddr := normalizeEmail(msg.RecipientAddr)
	auth := normalizeMailAuthentication(msg.Authentication)
	threadID := msg.ThreadID
	if threadID == "" {
		resolvedThreadID, err := a.resolveThreadIDWithDB(ctx, db, msg.MailboxID, msg.MessageID, msg.InReplyTo, msg.References)
		if err != nil {
			return "", err
		}
		threadID = resolvedThreadID
	}
	// 未知 charset 的邮件会原样带出非 UTF-8 字节。SQLite 无所谓，但
	// Postgres/MySQL 的 TEXT 会直接拒绝，导致这封信每一轮同步都导入失败。
	// 在唯一的写入口统一兜一层，比在每条解析路径上分别处理可靠。
	_, err := db.ExecContext(ctx, `INSERT INTO messages(id,mailbox_id,folder_id,recipient_addr,message_uid,message_id,thread_id,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,sent_at,received_at,snippet,body_text,body_html,is_read,is_starred,has_attachments,size_bytes,auth_results,auth_spf,auth_dkim,auth_dmarc,received_spf,raw_path,imap_uid,imap_modseq,created_at,updated_at,reply_to,in_reply_to,msg_references)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, mailboxID, folderID, recipientAddr, msg.MessageUID, msg.MessageID, threadID, validUTF8(msg.Subject), validUTF8(msg.From), validUTF8(msg.FromName), jsonEncode(msg.To), jsonEncode(msg.CC), jsonEncode(msg.BCC), msg.SentAt.UTC().Format(time.RFC3339Nano), messageTimestamp(msg.ReceivedAt), validUTF8(msg.Snippet), validUTF8(msg.BodyText), validUTF8(msg.BodyHTML), boolInt(msg.IsRead), boolInt(msg.IsStarred), boolInt(hasAttachments), size, auth.AuthenticationResults, auth.SPF, auth.DKIM, auth.DMARC, auth.ReceivedSPF, msg.RawPath, imapUID, imapModSeq, now, now, validUTF8(msg.ReplyTo), validUTF8(msg.InReplyTo), validUTF8(msg.References))
	if err != nil {
		return "", err
	}
	writtenFiles := make([]string, 0, len(attachments))
	for _, att := range attachments {
		path, err := a.storeAttachmentWithDB(ctx, db, id, att)
		if path != "" {
			writtenFiles = append(writtenFiles, path)
		}
		if err != nil {
			// 附件没写成就不能把 messages 行留下：否则会有一条
			// has_attachments=1 却没有附件的半截邮件，删除/重试都很难对齐。
			//
			// 注意：这里只能用本函数已经写下的文件路径去删，绝不能调
			// a.deleteMessageFiles —— 它要查 a.db，而 db 可能是一个已经持有
			// 唯一 SQLite 连接的事务，再取连接会一直等到超时，整个进程的
			// 数据库操作都卡死。
			for _, written := range writtenFiles {
				if rmErr := os.Remove(written); rmErr != nil && !os.IsNotExist(rmErr) {
					a.log.Warn("failed to remove attachment file during rollback", "message", id, "error", rmErr)
				}
			}
			_ = os.Remove(filepath.Join(a.config().DataDir, "attachments", id))
			if _, delErr := db.ExecContext(ctx, `DELETE FROM messages WHERE id=?`, id); delErr != nil {
				a.log.Warn("failed to roll back message after attachment failure", "message", id, "error", delErr)
			}
			return "", err
		}
	}
	return id, nil
}

func (a *App) ensureMailboxQuotaAvailable(ctx context.Context, db dbExecutor, mailboxID string, addBytes int64) error {
	mailboxID = strings.TrimSpace(mailboxID)
	if mailboxID == "" || addBytes <= 0 {
		return nil
	}
	rowDB, ok := db.(dbQueryer)
	if !ok {
		return nil
	}
	var quotaMB int64
	if err := rowDB.QueryRowContext(ctx, `SELECT quota_mb FROM mailboxes WHERE id=? AND status='active'`, mailboxID).Scan(&quotaMB); err != nil {
		return err
	}
	if quotaMB <= 0 {
		return nil
	}
	var used int64
	if err := rowDB.QueryRowContext(ctx, `SELECT COALESCE(SUM(size_bytes),0) FROM messages WHERE mailbox_id=?`, mailboxID).Scan(&used); err != nil {
		return err
	}
	quotaBytes := quotaMB * 1024 * 1024
	if used+addBytes > quotaBytes {
		return fmt.Errorf("%w: used %d bytes, adding %d bytes exceeds %d bytes", errMailboxQuotaExceeded, used, addBytes, quotaBytes)
	}
	return nil
}

func (a *App) storeAttachmentWithDB(ctx context.Context, db dbExecutor, messageID string, input AttachmentInput) (string, error) {
	data, err := input.contentBytes()
	if err != nil {
		return "", err
	}
	return a.storeAttachmentBytesWithDB(ctx, db, messageID, input, data)
}

// storeAttachmentBytesWithDB 接收已经解码好的内容：本地投递会先把整封邮件的
// 附件解码一次算配额，再逐个落盘，避免同一份 base64 解两遍。
// 返回已落盘的文件路径（失败时也返回，供调用方回滚删除）。
func (a *App) storeAttachmentBytesWithDB(ctx context.Context, db dbExecutor, messageID string, input AttachmentInput, data []byte) (string, error) {
	filename := sanitizeAttachmentFilename(input.Filename)
	// 入库前规范化：含 CR/LF 等控制字符或无法解析的类型回落 application/octet-stream，
	// 不依赖每个出口各自净化（r08 BUG-003）。
	contentType := safeOutboundAttachmentContentType(input.ContentType)
	dir := filepath.Join(a.config().DataDir, "attachments", messageID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	id := newID("att")
	path := filepath.Join(dir, id+"_"+filename)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", err
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO attachments(id,message_id,filename,content_type,size_bytes,storage_path,content_id,created_at) VALUES(?,?,?,?,?,?,?,?)`, id, messageID, filename, contentType, len(data), path, input.ContentID, a.now().UTC().Format(time.RFC3339Nano)); err != nil {
		return path, err
	}
	return path, nil
}

func (a *App) attachmentsForMessage(ctx context.Context, messageID string) ([]Attachment, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT id,message_id,filename,content_type,size_bytes,created_at,COALESCE(content_id,'') FROM attachments WHERE message_id=? ORDER BY filename`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Attachment{}
	for rows.Next() {
		var item Attachment
		var created string
		if err := rows.Scan(&item.ID, &item.MessageID, &item.Filename, &item.ContentType, &item.SizeBytes, &created, &item.ContentID); err != nil {
			return nil, err
		}
		item.CreatedAt = parseTime(created)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func (a *App) labelsForMailbox(ctx context.Context, mailboxID string) ([]MailLabel, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT l.id,l.mailbox_id,l.name,l.color,l.sort_order,COUNT(ml.message_id)
		FROM mail_labels l LEFT JOIN message_labels ml ON ml.label_id=l.id
		WHERE l.mailbox_id=?
		GROUP BY l.id,l.mailbox_id,l.name,l.color,l.sort_order
		ORDER BY l.sort_order,l.created_at,l.id`, mailboxID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []MailLabel{}
	for rows.Next() {
		var item MailLabel
		if err := rows.Scan(&item.ID, &item.MailboxID, &item.Name, &item.Color, &item.SortOrder, &item.MessageCount); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (a *App) labelsForMessage(ctx context.Context, messageID string) ([]MailLabel, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT l.id,l.mailbox_id,l.name,l.color,l.sort_order
		FROM mail_labels l JOIN message_labels ml ON ml.label_id=l.id
		WHERE ml.message_id=?
		ORDER BY l.sort_order,l.created_at,l.id`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []MailLabel{}
	for rows.Next() {
		var item MailLabel
		if err := rows.Scan(&item.ID, &item.MailboxID, &item.Name, &item.Color, &item.SortOrder); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (a *App) attachLabelsToMessages(ctx context.Context, items []MailMessage) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]string, 0, len(items))
	index := make(map[string]int, len(items))
	args := make([]any, 0, len(items))
	for i := range items {
		ids = append(ids, "?")
		index[items[i].ID] = i
		args = append(args, items[i].ID)
	}
	rows, err := a.db.QueryContext(ctx, `SELECT ml.message_id,l.id,l.mailbox_id,l.name,l.color,l.sort_order
		FROM message_labels ml JOIN mail_labels l ON l.id=ml.label_id
		WHERE ml.message_id IN (`+strings.Join(ids, ",")+`)
		ORDER BY l.sort_order,l.created_at,l.id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var messageID string
		var label MailLabel
		if err := rows.Scan(&messageID, &label.ID, &label.MailboxID, &label.Name, &label.Color, &label.SortOrder); err != nil {
			return err
		}
		if itemIndex, ok := index[messageID]; ok {
			items[itemIndex].Labels = append(items[itemIndex].Labels, label)
		}
	}
	return rows.Err()
}

func (a *App) ensureLabel(ctx context.Context, mailboxID, name, color string) (MailLabel, error) {
	name = normalizeLabelName(name)
	if name == "" {
		return MailLabel{}, errors.New("label name is required")
	}
	color = normalizeLabelColor(color)
	now := a.now().UTC().Format(time.RFC3339Nano)
	var existing MailLabel
	row := a.db.QueryRowContext(ctx, `SELECT id,mailbox_id,name,color,sort_order FROM mail_labels WHERE mailbox_id=? AND lower(name)=lower(?)`, mailboxID, name)
	if err := row.Scan(&existing.ID, &existing.MailboxID, &existing.Name, &existing.Color, &existing.SortOrder); err == nil {
		// 同名标签直接返回已有行，不拿请求里的颜色覆盖它：给邮件加标签时前端会
		// 顺手回传缓存里的颜色，缓存稍旧就会把全局标签颜色改掉。改色需要显式
		// 的更新接口（当前没有 UI），不能由「加标签/新建同名」隐式触发。
		return existing, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return MailLabel{}, err
	}
	id := newID("lbl")
	if color == "" {
		// 按黄金角分配色相，保证同一邮箱里新建的标签颜色彼此拉得开；
		// 优先挑还没用过的色相，删掉标签后也不会马上撞色。
		nextColor, err := a.nextLabelColor(ctx, mailboxID)
		if err != nil {
			return MailLabel{}, err
		}
		color = nextColor
	}
	// 新标签排在当前末尾；顺序之后由拖拽接口维护。
	var nextOrder int
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(sort_order),0)+1 FROM mail_labels WHERE mailbox_id=?`, mailboxID).Scan(&nextOrder); err != nil {
		return MailLabel{}, err
	}
	// 两个请求同时提交同名标签时，唯一约束会让其中一个 INSERT 失败。
	// 用 OR IGNORE 后再读一次，让重复提交也按幂等成功返回已有标签。
	if _, err := a.db.ExecContext(ctx, `INSERT OR IGNORE INTO mail_labels(id,mailbox_id,name,color,sort_order,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`, id, mailboxID, name, color, nextOrder, now, now); err != nil {
		return MailLabel{}, err
	}
	row = a.db.QueryRowContext(ctx, `SELECT id,mailbox_id,name,color,sort_order FROM mail_labels WHERE mailbox_id=? AND lower(name)=lower(?)`, mailboxID, name)
	if err := row.Scan(&existing.ID, &existing.MailboxID, &existing.Name, &existing.Color, &existing.SortOrder); err != nil {
		return MailLabel{}, err
	}
	return existing, nil
}

func (a *App) labelBelongsToMailbox(ctx context.Context, labelID, mailboxID string) bool {
	var count int
	_ = a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM mail_labels WHERE id=? AND mailbox_id=?`, labelID, mailboxID).Scan(&count)
	return count > 0
}

func normalizeLabelName(name string) string {
	name = strings.Join(strings.Fields(strings.TrimSpace(name)), " ")
	if len([]rune(name)) > 32 {
		name = string([]rune(name)[:32])
	}
	return name
}

// labelPalette 取日本传统色（NIPPON COLORS）中低饱和、彼此区分度足够的一组，
// 避免黄金角 HSL 那种荧光感。颜色只用于标签圆点，不承担正文可读性。
var labelPalette = []string{
	"#8E354A", // 蘇芳
	"#CA7A2C", // 琥珀
	"#42602D", // 松葉
	"#0D5661", // 藍
	"#66327C", // 菫
	"#B5495B", // 苺
	"#BA9132", // 黄橡
	"#1B813E", // 常磐
	"#33A6B8", // 浅葱
	"#C1328E", // 牡丹
	"#6C6A2D", // 鶯
	"#8B81C3", // 藤
}

// labelColorForIndex 按创建顺序从传统色板取色；前端 createLabel 的乐观
// 颜色用同一张色板，服务端返回后不会跳色。
func labelColorForIndex(index int) string {
	if index < 0 {
		index = -index
	}
	return labelPalette[index%len(labelPalette)]
}

func (a *App) nextLabelColor(ctx context.Context, mailboxID string) (string, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT color FROM mail_labels WHERE mailbox_id=?`, mailboxID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	used := make(map[string]bool)
	count := 0
	for rows.Next() {
		var color string
		if err := rows.Scan(&color); err != nil {
			return "", err
		}
		used[color] = true
		count++
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	for index := 0; index < 360; index++ {
		color := labelColorForIndex(index)
		if !used[color] {
			return color, nil
		}
	}
	return labelColorForIndex(count), nil
}

func normalizeLabelColor(color string) string {
	color = strings.TrimSpace(color)
	if len(color) != 7 || !strings.HasPrefix(color, "#") {
		return ""
	}
	for _, r := range color[1:] {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return ""
		}
	}
	return strings.ToLower(color)
}

func (a *App) deleteMessageFiles(ctx context.Context, messageID string) {
	rows, err := a.db.QueryContext(ctx, `SELECT storage_path FROM attachments WHERE message_id=?`, messageID)
	if err != nil {
		a.log.Warn("failed to list attachment files for deletion", "error", err, "message_id", messageID)
		return
	}
	defer rows.Close()
	attachmentsRoot := filepath.Join(a.config().DataDir, "attachments")
	for rows.Next() {
		var p string
		if rows.Scan(&p) == nil {
			ok, err := pathIsUnderRoot(attachmentsRoot, p)
			if err != nil || !ok {
				a.log.Warn("refusing to delete attachment outside data dir", "path", p, "message_id", messageID)
				continue
			}
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				a.log.Warn("failed to delete attachment file", "error", err, "message_id", messageID)
			}
		}
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("attachment file list read incompletely", "error", err, "message_id", messageID)
	}
	// A failure here leaves files on disk with no database row pointing at them.
	// Nothing retries, so the warning is the only trace an operator gets.
	if err := os.RemoveAll(filepath.Join(a.config().DataDir, "attachments", messageID)); err != nil {
		a.log.Warn("failed to remove attachment directory", "error", err, "message_id", messageID)
	}
}

func (a *App) deleteMessage(ctx context.Context, messageID string) error {
	return a.deleteMessageWithScheduledCancel(ctx, messageID, true)
}

// deleteMessageAfterScheduledSend 是定时发送成功后的草稿清理：它不能触发
// 「删草稿就取消同批排期」，否则第一封发出就会把其余收件人的排期一起取消。
func (a *App) deleteMessageAfterScheduledSend(ctx context.Context, messageID string) error {
	return a.deleteMessageWithScheduledCancel(ctx, messageID, false)
}

func (a *App) deleteMessageWithScheduledCancel(ctx context.Context, messageID string, cancelScheduled bool) error {
	var folderID, rawPath sql.NullString
	_ = a.db.QueryRowContext(ctx, `SELECT folder_id,raw_path FROM messages WHERE id=?`, messageID).Scan(&folderID, &rawPath)
	// 外部导入件：先记远端 UID 墓碑并摘掉映射，防止同步把删掉的信拉回来。
	a.recordExternalIMAPDeletion(ctx, messageID)
	if cancelScheduled {
		a.cancelScheduledSendsForDeletedDraft(ctx, messageID)
	}
	// 行删除成功后才删文件：反过来的话 DELETE 失败会留下 raw_path 指向已删文件
	// 的坏邮件和孤儿附件行，调用方只收到 500 且不会重试。
	if _, err := a.db.ExecContext(ctx, `DELETE FROM messages WHERE id=?`, messageID); err != nil {
		return err
	}
	cleanupCtx := context.WithoutCancel(ctx)
	if rawPath.Valid {
		if err := a.removeMaildirPath(cleanupCtx, rawPath.String); err != nil {
			a.log.Warn("failed to delete message maildir file", "message_id", messageID, "error", err)
		}
	}
	a.deleteMessageFiles(cleanupCtx, messageID)
	if folderID.Valid && folderID.String != "" {
		_, _ = a.bumpFolderModSeq(ctx, folderID.String)
	}
	return nil
}

type messageSummaryScanner interface{ Scan(dest ...any) error }

func scanAdminMessageSummary(row messageSummaryScanner) (MailMessage, error) {
	var msg MailMessage
	var toJSON, ccJSON, bccJSON, sent, received string
	var read, starred, hasAtt int
	err := row.Scan(&msg.ID, &msg.MailboxID, &msg.MailboxAddress, &msg.OwnerEmail, &msg.RecipientAddr, &msg.FolderID, &msg.Folder, &msg.MessageUID, &msg.IMAPUID, &msg.IMAPModSeq, &msg.MessageID, &msg.Subject, &msg.From, &msg.FromName, &toJSON, &ccJSON, &bccJSON, &sent, &received, &msg.Snippet, &read, &starred, &hasAtt, &msg.SizeBytes)
	if err != nil {
		return msg, err
	}
	// Decode legacy subjects at read time without rewriting stored mail.
	msg.Subject = decodeMIMEHeader(msg.Subject)
	msg.To, msg.CC, msg.BCC = jsonDecodeSlice(toJSON), jsonDecodeSlice(ccJSON), jsonDecodeSlice(bccJSON)
	msg.SentAt, msg.ReceivedAt = parseTime(sent), parseTime(received)
	msg.IsRead, msg.IsStarred, msg.HasAttachments = intBool(read), intBool(starred), intBool(hasAtt)
	return msg, nil
}

func scanMessageSummary(row messageSummaryScanner) (MailMessage, error) {
	var msg MailMessage
	var toJSON, ccJSON, bccJSON, sent, received string
	var read, starred, hasAtt int
	var bodyText string
	err := row.Scan(&msg.ID, &msg.MailboxID, &msg.FolderID, &msg.Folder, &msg.MessageUID, &msg.IMAPUID, &msg.IMAPModSeq, &msg.MessageID, &msg.ThreadID, &msg.Subject, &msg.From, &msg.FromName, &toJSON, &ccJSON, &bccJSON, &sent, &received, &msg.Snippet, &read, &starred, &hasAtt, &msg.SizeBytes, &bodyText, &msg.ThreadCount)
	if err != nil {
		return msg, err
	}
	msg.Subject = decodeMIMEHeader(msg.Subject)
	msg.To, msg.CC, msg.BCC = jsonDecodeSlice(toJSON), jsonDecodeSlice(ccJSON), jsonDecodeSlice(bccJSON)
	msg.SentAt, msg.ReceivedAt = parseTime(sent), parseTime(received)
	msg.IsRead, msg.IsStarred, msg.HasAttachments = intBool(read), intBool(starred), intBool(hasAtt)
	if bodyText == "" {
		bodyText = msg.Snippet
	}
	msg.VerificationCode = extractVerificationCode(msg.Subject, bodyText)
	return msg, nil
}

func scanMessageFull(row messageSummaryScanner, includeBody bool) (MailMessage, error) {
	var msg MailMessage
	var toJSON, ccJSON, bccJSON, sent, received string
	var auth MailAuthentication
	var read, starred, hasAtt int
	var bodyText, bodyHTML string
	err := row.Scan(&msg.ID, &msg.MailboxID, &msg.RecipientAddr, &msg.FolderID, &msg.Folder, &msg.MessageUID, &msg.IMAPUID, &msg.IMAPModSeq, &msg.MessageID, &msg.ThreadID, &msg.Subject, &msg.From, &msg.FromName, &toJSON, &ccJSON, &bccJSON, &sent, &received, &msg.Snippet, &bodyText, &bodyHTML, &read, &starred, &hasAtt, &msg.SizeBytes, &auth.AuthenticationResults, &auth.SPF, &auth.DKIM, &auth.DMARC, &auth.ReceivedSPF, &msg.ReplyTo, &msg.InReplyTo, &msg.References, &msg.MailboxAddress)
	if err != nil {
		return msg, err
	}
	msg.Subject = decodeMIMEHeader(msg.Subject)
	msg.To, msg.CC, msg.BCC = jsonDecodeSlice(toJSON), jsonDecodeSlice(ccJSON), jsonDecodeSlice(bccJSON)
	msg.SentAt, msg.ReceivedAt = parseTime(sent), parseTime(received)
	msg.IsRead, msg.IsStarred, msg.HasAttachments = intBool(read), intBool(starred), intBool(hasAtt)
	msg.Authentication = normalizeMailAuthentication(auth)
	if includeBody {
		msg.BodyText, msg.BodyHTML = bodyText, bodyHTML
	}
	return msg, nil
}

func parseMailAuthentication(header textproto.MIMEHeader) MailAuthentication {
	authResults := strings.Join(header.Values("Authentication-Results"), "\n")
	receivedSPF := strings.Join(header.Values("Received-SPF"), "\n")
	auth := MailAuthentication{
		AuthenticationResults: strings.TrimSpace(authResults),
		ReceivedSPF:           strings.TrimSpace(receivedSPF),
		SPF:                   "unknown",
		DKIM:                  "unknown",
		DMARC:                 "unknown",
	}
	for _, value := range header.Values("Authentication-Results") {
		for _, field := range strings.FieldsFunc(value, func(r rune) bool {
			return r == ';' || r == '\r' || r == '\n'
		}) {
			key, result, ok := authMethodResult(field)
			if !ok {
				continue
			}
			switch key {
			case "spf":
				auth.SPF = result
			case "dkim":
				auth.DKIM = result
			case "dmarc":
				auth.DMARC = result
			}
		}
	}
	if auth.SPF == "unknown" {
		for _, value := range header.Values("Received-SPF") {
			if result := firstAuthStatus(value); result != "unknown" {
				auth.SPF = result
				break
			}
		}
	}
	return normalizeMailAuthentication(auth)
}

func authMethodResult(value string) (string, string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", "", false
	}
	parts := strings.SplitN(value, "=", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	method := strings.ToLower(strings.TrimSpace(parts[0]))
	if method != "spf" && method != "dkim" && method != "dmarc" {
		return "", "", false
	}
	return method, firstAuthStatus(parts[1]), true
}

func firstAuthStatus(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unknown"
	}
	value = strings.ToLower(strings.Fields(value)[0])
	if idx := strings.IndexAny(value, "();,"); idx >= 0 {
		value = value[:idx]
	}
	switch value {
	case "pass", "fail", "softfail", "neutral", "temperror", "permerror", "none":
		return value
	default:
		return "unknown"
	}
}

func normalizeMailAuthentication(auth MailAuthentication) MailAuthentication {
	auth.AuthenticationResults = strings.TrimSpace(auth.AuthenticationResults)
	auth.ReceivedSPF = strings.TrimSpace(auth.ReceivedSPF)
	auth.SPF = normalizeAuthStatus(auth.SPF)
	auth.DKIM = normalizeAuthStatus(auth.DKIM)
	auth.DMARC = normalizeAuthStatus(auth.DMARC)
	return auth
}

func normalizeAuthStatus(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "pass", "fail", "softfail", "neutral", "temperror", "permerror", "none":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "unknown"
	}
}

// validUTF8 把无法解码的字节替换成 U+FFFD，避免写进 Postgres/MySQL 的 TEXT 时报错。
func validUTF8(value string) string {
	if utf8.ValidString(value) {
		return value
	}
	return strings.ToValidUTF8(value, "\uFFFD")
}

type attachmentFileRef struct {
	ID   string
	Path string
}

// removeUnreferencedAttachmentPaths 清理已经落盘但没有任何 attachments 行引用的
// 文件。用于「附件写了一半 / 草稿 maildir 重写失败」：调用方先把行删掉，再把
// 候选路径交过来，这里重新核对一次引用，避免把行删除失败、仍能下载的附件删掉。
func (a *App) removeUnreferencedAttachmentPaths(ctx context.Context, messageID string, paths []string) {
	if len(paths) == 0 {
		return
	}
	rows, err := a.db.QueryContext(ctx, `SELECT storage_path FROM attachments WHERE message_id=?`, messageID)
	if err != nil {
		a.log.Warn("failed to list attachment references for cleanup", "message", messageID, "error", err)
		return
	}
	referenced := map[string]bool{}
	for rows.Next() {
		var path string
		if scanErr := rows.Scan(&path); scanErr == nil && path != "" {
			referenced[filepath.Clean(path)] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		a.log.Warn("failed to read attachment references for cleanup", "message", messageID, "error", err)
		return
	}
	rows.Close()
	root := filepath.Join(a.config().DataDir, "attachments")
	for _, path := range paths {
		if path == "" || referenced[filepath.Clean(path)] {
			continue
		}
		ok, pathErr := pathIsUnderRoot(root, path)
		if pathErr != nil || !ok {
			a.log.Warn("skipping unreferenced attachment file outside attachments root", "path", path, "error", pathErr)
			continue
		}
		if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			a.log.Warn("failed to remove unreferenced attachment file", "path", path, "error", rmErr)
		}
	}
}

// deleteAttachmentsExcept 删除某邮件下不在 keep 里的附件（行 + 文件）。
// 用于「新附件写到一半失败」时只回滚本次写入，旧附件原样保留。
// deleteWrittenDraftAttachments 只回滚本次请求写下的附件行与文件。
// 不能用「旧快照的补集」做回滚集合：CAS 冲突时另一个标签页刚写入的附件不在旧
// 快照里，会被失败方当成「本次残留」删掉，胜者的草稿于是 has_attachments=1 但
// 附件列表为空。
func (a *App) deleteWrittenDraftAttachments(ctx context.Context, messageID string, written []string) {
	if len(written) == 0 {
		return
	}
	for _, path := range written {
		var id string
		if err := a.db.QueryRowContext(ctx, `SELECT id FROM attachments WHERE message_id=? AND storage_path=? LIMIT 1`, messageID, path).Scan(&id); err == nil && id != "" {
			if _, delErr := a.db.ExecContext(ctx, `DELETE FROM attachments WHERE id=? AND message_id=?`, id, messageID); delErr != nil {
				a.log.Warn("failed to remove written draft attachment row", "attachment", id, "error", delErr)
			}
		}
	}
	// 行已删除的路径不再被引用；行删除失败的那种会被这里跳过并保留文件。
	a.removeUnreferencedAttachmentPaths(ctx, messageID, written)
}

func (a *App) deleteAttachmentsExcept(ctx context.Context, messageID string, keep []attachmentFileRef) {
	keepIDs := make(map[string]bool, len(keep))
	for _, ref := range keep {
		keepIDs[ref.ID] = true
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id,storage_path FROM attachments WHERE message_id=?`, messageID)
	if err != nil {
		a.log.Warn("failed to list attachments for rollback", "message", messageID, "error", err)
		return
	}
	var stale []attachmentFileRef
	for rows.Next() {
		var ref attachmentFileRef
		if scanErr := rows.Scan(&ref.ID, &ref.Path); scanErr == nil && !keepIDs[ref.ID] {
			stale = append(stale, ref)
		}
	}
	if iterErr := rows.Err(); iterErr != nil {
		rows.Close()
		a.log.Warn("failed to list attachments for rollback", "message", messageID, "error", iterErr)
		return
	}
	rows.Close()
	for _, ref := range stale {
		if ref.Path != "" {
			// 与其它删除路径一致：DB 里的路径先确认在附件根下再 unlink，
			// 否则一条写脏的行就是任意文件删除。
			ok, pathErr := pathIsUnderRoot(filepath.Join(a.config().DataDir, "attachments"), ref.Path)
			if pathErr != nil || !ok {
				a.log.Warn("skipping orphan attachment file outside attachments root", "path", ref.Path, "error", pathErr)
			} else if rmErr := os.Remove(ref.Path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				a.log.Warn("failed to remove orphan attachment file", "path", ref.Path, "error", rmErr)
			}
		}
		if _, delErr := a.db.ExecContext(ctx, `DELETE FROM attachments WHERE id=?`, ref.ID); delErr != nil {
			a.log.Warn("failed to remove orphan attachment row", "attachment", ref.ID, "error", delErr)
		}
	}
}
