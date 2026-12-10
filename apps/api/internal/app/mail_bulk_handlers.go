package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	bulkMessageMaxIDs = 200
)

// errExternalMirrorFolderRequired：外部导入件只能在该账号的镜像文件夹之间移动。
// 搬到普通文件夹后外部视图按 folder_id 过滤会立刻看不到这封信，而同步又不会
// 重导（映射还在），等于静默丢信。
var errExternalMirrorFolderRequired = errors.New("外部邮箱邮件只能移到该账号的镜像文件夹")

// errExternalMessageAmbiguousAccount：同一封本地邮件被多个外部账号引用，
// 批量路径只能挑一个账号操作，挑哪个都会让另一个账号的视图丢信。
var errExternalMessageAmbiguousAccount = errors.New("该邮件同时属于多个外部账号，请在对应账号的视图里单独操作")

// errMessageAlreadyInFolder：移动目标解析后就是邮件当前所在文件夹。旧代码在
// 批量路径返回 200 并计入 updated，界面弹「已处理 N 封」但邮件没动。
var errMessageAlreadyInFolder = errors.New("邮件已在该文件夹中")

// isTrashFolderName 判断文件夹是不是回收站。本地系统文件夹叫 Trash，外部账号
// 的镜像文件夹叫「外部 · Gmail · 已删除邮件」/「外部 · QQ邮箱 · Deleted Messages」。
// 「再删一次即彻底删除」依赖这个判断；以前只跟字面量 Trash 比，在外部回收站里
// 点删除会落到「移进回收站」分支 —— 目标就是当前文件夹，整条链变成无声空操作。
//
// 只认系统回收站的字面名与镜像名的最后一段。「已删除」「Deleted」这类裸名字
// 可能是用户自建文件夹（历史版本允许创建），不能据此永久删除里面的邮件：
// 那会让一个普通自定义文件夹里的删除跳过 Trash，文件与数据库行一起消失。
func isTrashFolderName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	if strings.EqualFold(name, "Trash") {
		return true
	}
	// 镜像名固定是「外部 · <账号> · <显示名>」，只认最后一段，避免把用户自建的
	// 「已删除的账单」这类自定义文件夹误判成回收站。
	leaf, ok := externalIMAPMirrorFolderLeaf(name)
	if !ok {
		return false
	}
	switch strings.ToLower(leaf) {
	case "trash", "deleted", "deleted messages", "deleted items", "bin", "已删除", "已删除邮件", "回收站":
		return true
	}
	return false
}

// isSpamFolderName 与 isTrashFolderName 同一口径：系统名 Spam/Junk，
// 或者镜像名「外部 · Gmail · 垃圾邮件」的最后一段。裸的「垃圾邮件」同样可能是
// 用户自建文件夹，不能当成系统垃圾箱（会影响「所有邮件」排除与批量菜单）。
func isSpamFolderName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	switch strings.ToLower(name) {
	case "spam", "junk":
		return true
	}
	leaf, ok := externalIMAPMirrorFolderLeaf(name)
	if !ok {
		return false
	}
	return normalizeExternalIMAPFolderName(leaf) == "Spam"
}

// externalIMAPMirrorFolderLeaf 取「外部 · <账号> · <显示名>」的最后一段。
// 没有镜像前缀时返回 false，调用方不能把普通自定义文件夹当成系统文件夹。
func externalIMAPMirrorFolderLeaf(name string) (string, bool) {
	name = strings.TrimSpace(name)
	// 必须是本产品命名的镜像文件夹（「外部 · 账号 · 名字」或 .134 之前的
	// 「External …」）。只判断「含 ❯ · ❯」会把用户自建的「账单 · 已删除」
	// 当成镜像，进而被 isTrashFolderName 判成回收站走永久删除。
	if !maildirFolderIsExternalMirror(name) {
		return "", false
	}
	idx := strings.LastIndex(name, "·")
	if idx < 0 {
		return "", false
	}
	leaf := strings.TrimSpace(name[idx+len("·"):])
	if leaf == "" || leaf == name {
		return "", false
	}
	return leaf, true
}

// 单封与批量操作共用同一套动作实现，避免两处逻辑走偏。
func (a *App) applyMessageRead(ctx context.Context, msg *MailMessage, read bool) error {
	if err := a.updateMessageMaildirFlags(ctx, msg.ID, &read, nil); err != nil {
		return err
	}
	modSeq, err := a.updateMessageModSeq(ctx, msg.ID, msg.FolderID)
	if err != nil {
		return err
	}
	_, err = a.db.ExecContext(ctx, `UPDATE messages SET is_read=?, imap_modseq=CASE WHEN ? > 0 THEN ? ELSE imap_modseq END, updated_at=? WHERE id=?`, boolInt(read), modSeq, modSeq, a.now().UTC().Format(time.RFC3339Nano), msg.ID)
	return err
}

func (a *App) applyMessageStar(ctx context.Context, msg *MailMessage, starred bool) error {
	if err := a.updateMessageMaildirFlags(ctx, msg.ID, nil, &starred); err != nil {
		return err
	}
	modSeq, err := a.updateMessageModSeq(ctx, msg.ID, msg.FolderID)
	if err != nil {
		return err
	}
	_, err = a.db.ExecContext(ctx, `UPDATE messages SET is_starred=?, imap_modseq=CASE WHEN ? > 0 THEN ? ELSE imap_modseq END, updated_at=? WHERE id=?`, boolInt(starred), modSeq, modSeq, a.now().UTC().Format(time.RFC3339Nano), msg.ID)
	return err
}

func (a *App) applyMessageMove(ctx context.Context, msg *MailMessage, folder string) error {
	name, err := normalizeFolderNameForUser(folder)
	if err != nil {
		return err
	}
	folderID, err := a.ensureFolder(ctx, msg.MailboxID, name)
	if err != nil {
		return err
	}
	// 外部账号导入件：先把远端也移过去，成功才动本地。远端失败就整体失败，
	// 避免本地显示已移动、邮箱那边还在原地。
	if err := a.externalIMAPMoveOnServer(ctx, msg, folderID, name); err != nil {
		return err
	}
	return a.moveMessageMaildir(ctx, msg.ID, folderID)
}

// 已经在 Trash 里的再删就是彻底删除，否则先移进 Trash —— 与单封删除一致。
func (a *App) applyMessageDelete(ctx context.Context, msg *MailMessage) error {
	// 外部导入件在修复去重之前可能留下同一封邮件的多份本地副本（不同文件夹各
	// 一行）。删除时只处理一行会让另一份继续留在收件箱里，看起来像没删掉。
	// 这里把同 mailbox、同 Message-ID 的其它副本一起处理。
	external, externalErr := a.messageHasExternalMapping(ctx, msg.ID)
	if externalErr != nil {
		// 查不到映射就不能按「纯本地邮件」处理：那会跳过删除前的账号快照和
		// twins 清理，留下重复副本；下面还会走错单封删除路径。
		return externalErr
	}
	// twin 判定必须用「删除前」的账号快照：applyMessageDeleteOne 会摘掉这条
	// 邮件的 external_imap_messages 映射，删完再查就是空集，messageCopyBelongsToSameSource
	// 会把同 Message-ID 的其它账号副本当成「本地邮件」，连带远端 MOVE/EXPUNGE
	// （不可逆）。
	var ownAccounts map[string]bool
	if external {
		snapshot, err := a.externalIMAPAccountIDsForMessage(ctx, msg.ID)
		if err != nil {
			// 查不到归属就不做 twin 清理：宁可有残留副本，也不能误删别的账号。
			a.log.Warn("failed to snapshot external accounts before delete", "message", msg.ID, "error", err)
			return a.applyMessageDeleteOne(ctx, msg)
		}
		ownAccounts = snapshot
	}
	if err := a.applyMessageDeleteOne(ctx, msg); err != nil {
		return err
	}
	if external {
		a.applyMessageDeleteTwins(ctx, msg, ownAccounts)
	}
	return nil
}

// applyMessageDeleteTwins 处理同 mailbox、同 Message-ID 的其它本地副本。
// 单封删除和批量删除（远端已在批处理里删掉、本地只删一行）都要调用，
// 否则批量删了回收站里的那份，收件箱里的旧副本还留着，看起来像没删掉。
// 副本处理失败只记日志，不影响主删除结果。
func (a *App) applyMessageDeleteTwins(ctx context.Context, msg *MailMessage, ownAccounts map[string]bool) {
	if strings.TrimSpace(msg.MessageID) == "" {
		return
	}
	if ownAccounts == nil {
		// 调用方没能拿到删除前的归属快照：不做 twin 清理（fail-closed）。
		return
	}
	twins, err := a.otherMessageCopies(ctx, msg.MailboxID, msg.MessageID, msg.ID)
	if err != nil {
		// 找同 Message-ID 副本失败不该阻断主删除，但得留下痕迹：否则「所有邮件删了
		// 收件箱还在」这类问题会再次无声复发。
		a.log.Warn("failed to find duplicate message copies", "message", msg.ID, "error", err)
		return
	}
	for _, twin := range twins {
		if !a.messageCopyBelongsToSameSource(ctx, twin, msg.FolderID, ownAccounts) {
			continue
		}
		if twinErr := a.applyMessageDeleteOne(ctx, twin); twinErr != nil {
			a.log.Warn("failed to delete duplicate external message copy", "message", twin.ID, "message_id", msg.MessageID, "error", twinErr)
		}
	}
}

// messageCopyBelongsToSameSource 判断同 Message-ID 的另一行是不是「同一封邮件的
// 重复副本」：同文件夹的旧副本，或被删除邮件所属外部账号的镜像副本，或旧去重
// 缺陷留下的普通本地副本。
//
// 同 Message-ID 不等于同一份数据：同一封信发给两个外部地址时，两个账号各导入
// 一行；本地 Sent 也可能有一份（自己发出、只是恰好同 ID）。删 A 账号的邮件
// 不能连带把 B 账号的远端信 MOVE/EXPUNGE 掉（不可逆的远端误删），也不能顺手
// 把用户自己发出的副本搬进回收站——只有那份本来就是「导入件副本」时才清。
func (a *App) messageCopyBelongsToSameSource(ctx context.Context, twin *MailMessage, folderID string, ownAccounts map[string]bool) bool {
	if strings.TrimSpace(twin.FolderID) != "" && twin.FolderID == folderID {
		return true
	}
	if len(ownAccounts) == 0 {
		// 删除的是本地邮件，同 Message-ID 的另一行照旧处理。
		return true
	}
	mapped := false
	rows, err := a.db.QueryContext(ctx, `SELECT DISTINCT account_id FROM external_imap_messages WHERE local_message_id=?`, twin.ID)
	if err != nil {
		a.log.Warn("failed to load mapping for duplicate copy", "message", twin.ID, "error", err)
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var accountID string
		if err := rows.Scan(&accountID); err != nil {
			continue
		}
		mapped = true
		if ownAccounts[accountID] {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		// 映射读不全时无法判断归属，保守地不删除。
		a.log.Warn("failed to load mapping for duplicate copy", "message", twin.ID, "error", err)
		return false
	}
	if mapped {
		// 映射到别的账号：那是另一个邮箱里的同一封信，不能碰。
		return false
	}
	// 没有映射、也不在同一个文件夹：旧去重缺陷留下的副本照旧清掉，
	// 但自己发出的信（已发送/草稿/发件箱）是真数据，不当作重复副本。
	return !userAuthoredFolderName(twin.Folder)
}

// userAuthoredFolderName 识别「用户自己写的信」所在的文件夹。这些文件夹里的
// 同 Message-ID 邮件是另一份真实数据（自己发出的那封），不是导入件副本。
func userAuthoredFolderName(name string) bool {
	name = strings.TrimSpace(name)
	if index := strings.LastIndex(name, "·"); index >= 0 {
		name = strings.TrimSpace(name[index+len("·"):])
	}
	switch strings.ToLower(name) {
	case "sent", "sent items", "sent messages", "sent mail", "sent mail items",
		"drafts", "draft", "outbox",
		"已发送", "已发送邮件", "已寄出", "发件箱", "草稿", "草稿箱":
		return true
	}
	return false
}

// applyMessageDeleteLocalWithTwins 是批量删除里「远端已批量删掉、只剩本地」
// 的收尾：本地删一行后还要处理同 Message-ID 的老副本，保持与单封一致。
func (a *App) applyMessageDeleteLocalWithTwins(ctx context.Context, msg *MailMessage, external bool, ownAccounts map[string]bool) error {
	if err := a.applyMessageDeleteLocal(ctx, msg); err != nil {
		return err
	}
	if external {
		a.applyMessageDeleteTwins(ctx, msg, ownAccounts)
	}
	return nil
}

// externalIMAPAccountIDsForMessage 返回一条消息在删除前映射到的外部账号集合。
func (a *App) externalIMAPAccountIDsForMessage(ctx context.Context, messageID string) (map[string]bool, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT DISTINCT account_id FROM external_imap_messages WHERE local_message_id=?`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id != "" {
			out[id] = true
		}
	}
	return out, rows.Err()
}

func (a *App) messageHasExternalMapping(ctx context.Context, messageID string) (bool, error) {
	var exists int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM external_imap_messages WHERE local_message_id=?`, messageID).Scan(&exists); err != nil {
		return false, err
	}
	return exists > 0, nil
}

// otherMessageCopies 找同邮箱里 Message-ID 相同的其它本地副本。
func (a *App) otherMessageCopies(ctx context.Context, mailboxID, messageID, excludeID string) ([]*MailMessage, error) {
	if messageID == "" {
		return nil, nil
	}
	rows, err := a.db.QueryContext(ctx, `SELECT m.id,m.mailbox_id,COALESCE(m.folder_id,''),COALESCE(f.name,''),m.is_read,m.is_starred,m.message_id
		FROM messages m LEFT JOIN folders f ON f.id=m.folder_id
		WHERE m.mailbox_id=? AND m.message_id=? AND m.id<>?`, mailboxID, messageID, excludeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*MailMessage{}
	for rows.Next() {
		var item MailMessage
		var read, starred int
		if err := rows.Scan(&item.ID, &item.MailboxID, &item.FolderID, &item.Folder, &read, &starred, &item.MessageID); err != nil {
			return nil, err
		}
		item.IsRead, item.IsStarred = intBool(read), intBool(starred)
		out = append(out, &item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (a *App) applyMessageDeleteOne(ctx context.Context, msg *MailMessage) error {
	// 外部导入件要跟着邮箱一起动：第一下移到远端回收站，回收站里再删就是
	// 远端 \Deleted + EXPUNGE。本地也放进镜像回收站，外部视图才看得到。
	mappings, mapErr := a.externalIMAPMappingsForMessage(ctx, msg.ID)
	if mapErr != nil {
		// 读映射失败不能当成「本地邮件」直接删本地：远端那份还在，下一轮同步
		// 会把它重新导回来。交给调用方报错，等同步状态可读后再删。
		// R7 BUG-002：DB 错误只写日志，不回显给客户端。
		a.log.Warn("failed to read external imap mappings before delete", "message", msg.ID, "error", mapErr)
		return externalIMAPRemoteError("读取外部邮件同步状态失败，请稍后重试")
	}
	if len(mappings) > 0 {
		accountID := mappings[0].AccountID
		if isTrashFolderName(msg.Folder) {
			if err := a.externalIMAPDeleteOnServer(ctx, msg); err != nil {
				return err
			}
		} else {
			// 远端没有 Trash 角色时 externalIMAPMoveOnServer 会静默只做本地移动，
			// 用户以为服务器上的信也删了。这里直接拒绝并说明原因。
			if hasRemoteTrash, known := a.externalIMAPRemoteTrashState(ctx, accountID); known && !hasRemoteTrash {
				return externalIMAPRemoteError(externalIMAPNoTrashMessage)
			}
			trashID, hasMirror := a.externalIMAPMirrorFolderIDForRole(ctx, accountID, "Trash")
			if err := a.externalIMAPMoveOnServer(ctx, msg, trashID, "Trash"); err != nil {
				return err
			}
			if hasMirror {
				return a.moveMessageMaildir(ctx, msg.ID, trashID)
			}
		}
	}
	return a.applyMessageDeleteLocal(ctx, msg)
}

// applyMessageDeleteLocal 只动本地：Trash 里的彻底删文件+记墓碑，否则移进
// 本地 Trash。远端操作由调用方先做（单封逐条、批量按文件夹合并）。
func (a *App) applyMessageDeleteLocal(ctx context.Context, msg *MailMessage) error {
	if isTrashFolderName(msg.Folder) {
		// 文件删不掉就不能删库里的行：否则下一轮 maildir 同步会把文件
		// 当成新邮件重新导入，「清空垃圾箱」5 秒后自己撤销。
		if err := a.deleteMessageMaildirFile(ctx, msg.ID); err != nil {
			return fmt.Errorf("failed to remove maildir file: %w", err)
		}
		a.deleteMessageFiles(ctx, msg.ID)
		// 外部导入件要留远端 UID 墓碑并摘掉映射，否则下一轮同步会把删掉的信
		// 当成「没导入过」重新拉回来。
		a.recordExternalIMAPDeletion(ctx, msg.ID)
		a.cancelScheduledSendsForDeletedDraft(ctx, msg.ID)
		if _, err := a.db.ExecContext(ctx, `DELETE FROM messages WHERE id=?`, msg.ID); err != nil {
			return err
		}
		_, _ = a.bumpFolderModSeq(ctx, msg.FolderID)
		return nil
	}
	trashID, err := a.ensureFolder(ctx, msg.MailboxID, "Trash")
	if err != nil {
		return err
	}
	return a.moveMessageMaildir(ctx, msg.ID, trashID)
}

func (a *App) handleBulkMessageAction(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		IDs               []string `json:"ids"`
		Action            string   `json:"action"`
		ExternalAccountID string   `json:"externalAccountId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	var folder string
	switch action {
	case "read", "unread", "star", "unstar", "delete":
	case "archive":
		folder = "Archive"
	case "unarchive":
		// 归档文件夹里的批量「取消归档」：和单封的 toggle 一样回到收件箱。
		folder = "Inbox"
	case "trash":
		folder = "Trash"
	case "spam":
		folder = "Spam"
	case "untrash", "notspam":
		// 批量菜单在回收站/垃圾邮件里显示「移出…」，和单封的 untrash/notspam
		// 落到同一个目标：收件箱（外部账号会解析成镜像收件箱）。
		folder = "Inbox"
	default:
		badRequest(w, errors.New("invalid bulk action"))
		return
	}
	normalizedFolder := ""
	if folder != "" {
		var err error
		normalizedFolder, err = normalizeFolderNameForUser(folder)
		if err != nil {
			badRequest(w, err)
			return
		}
	}

	seen := make(map[string]bool, len(req.IDs))
	ids := make([]string, 0, len(req.IDs))
	for _, id := range req.IDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
		if len(ids) > bulkMessageMaxIDs {
			// 以前超上限直接 break：第 201 封起被静默丢掉，响应还是 ok=true，
			// 调用方按「都处理了」记账。改成明确拒绝，让客户端自己分批。
			badRequest(w, fmt.Errorf("一次最多处理 %d 封邮件，请分批提交", bulkMessageMaxIDs))
			return
		}
	}
	if len(ids) == 0 {
		badRequest(w, errors.New("ids is required"))
		return
	}

	// 只处理属于当前用户的邮件；别人的 id 直接当不存在，不回显存在性。
	args := make([]any, 0, len(ids)+1)
	args = append(args, user.ID)
	marks := make([]string, 0, len(ids))
	for _, id := range ids {
		marks = append(marks, "?")
		args = append(args, id)
	}
	query := `SELECT m.id,m.mailbox_id,COALESCE(m.folder_id,''),COALESCE(f.name,''),m.is_read,m.is_starred,COALESCE(m.message_id,'') FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id LEFT JOIN folders f ON f.id=m.folder_id WHERE mb.user_id=? AND m.id IN (` + strings.Join(marks, ",") + `)`
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load messages")
		return
	}
	owned := map[string]*MailMessage{}
	for rows.Next() {
		var msg MailMessage
		var read, starred int
		if err := rows.Scan(&msg.ID, &msg.MailboxID, &msg.FolderID, &msg.Folder, &read, &starred, &msg.MessageID); err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to load messages")
			return
		}
		msg.IsRead, msg.IsStarred = intBool(read), intBool(starred)
		owned[msg.ID] = &msg
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load messages")
		return
	}

	// 外部映射件的移动/删除先把远端批量做完（每账号/镜像文件夹一条连接），
	// 本地循环里就只挪 maildir，不然 200 封会开 200 次 IMAP。
	// 映射按 local_message_id→account_id 记下来：一封导入件该去哪由它自己所属
	// 账号的镜像文件夹决定，不能拿普通文件夹名兜底（Gmail/QQ 没有 Archive，
	// 搬进普通 Archive 后外部视图按 folder_id 过滤就再也看不到这封信）。
	externalAccounts := map[string]string{}
	// 同一 local_message_id 可能被两个外部账号同时引用（跨账号重复导入）。
	// 批量路径（远端 MOVE、镜像文件夹、twins 清理）只认一个 account_id，
	// 猜哪个都会让另一个账号的视图里这封信消失，所以这类邮件单独拎出来报错。
	ambiguousExternal := map[string]bool{}
	if len(ids) > 0 {
		marks := make([]string, 0, len(ids))
		args := make([]any, 0, len(ids)+1)
		for _, id := range ids {
			marks = append(marks, "?")
			args = append(args, id)
		}
		query := `SELECT DISTINCT local_message_id,account_id FROM external_imap_messages WHERE local_message_id IN (` + strings.Join(marks, ",") + `)`
		// 不按 req.ExternalAccountID 过滤：归属必须以实际映射为准。否则混批次、
		// 或客户端传来的过滤值与真实归属不一致时，导入件不在 map 里，移动会走
		// 默认分支只改本地文件夹，外部视图里这封信就消失了。
		rows, err := a.db.QueryContext(r.Context(), query, args...)
		if err != nil {
			// 以前这里是 `if err == nil { ... }`：查询瞬时失败就当「没有导入件」，
			// 于是导入件被按普通本地邮件搬走/删掉，接口还回 ok=true。
			respondError(w, http.StatusInternalServerError, "failed to load external message mappings")
			return
		}
		for rows.Next() {
			var id, accountID string
			if err := rows.Scan(&id, &accountID); err != nil {
				rows.Close()
				respondError(w, http.StatusInternalServerError, "failed to load external message mappings")
				return
			}
			if prev, ok := externalAccounts[id]; ok && prev != accountID {
				ambiguousExternal[id] = true
				continue
			}
			externalAccounts[id] = accountID
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to load external message mappings")
			return
		}
		rows.Close()
	}
	for id := range ambiguousExternal {
		delete(externalAccounts, id)
	}
	mirrorForAccount := map[string]string{}
	mirrorFolderFor := func(accountID string) string {
		if mirror, ok := mirrorForAccount[accountID]; ok {
			return mirror
		}
		mirror := ""
		if folder != "" {
			if name, ok := a.externalIMAPMirrorFolderNameForRole(r.Context(), accountID, folder); ok {
				mirror = name
			}
		}
		mirrorForAccount[accountID] = mirror
		return mirror
	}
	remoteFailed := map[string]error{}
	batchDeleted := map[string]bool{}
	type deleteBatchTarget struct {
		folderID  string
		hasMirror bool
	}
	batchMoved := map[string]deleteBatchTarget{}
	folderIDs := map[string]string{}
	if action == "delete" && len(externalAccounts) > 0 {
		var trashMessages []*MailMessage
		for id := range externalAccounts {
			if msg := owned[id]; msg != nil && isTrashFolderName(msg.Folder) {
				trashMessages = append(trashMessages, msg)
			}
		}
		if len(trashMessages) > 0 {
			for id, itemErr := range a.externalIMAPDeleteManyOnServer(r.Context(), trashMessages) {
				remoteFailed[id] = itemErr
			}
			for _, msg := range trashMessages {
				if remoteFailed[msg.ID] == nil {
					batchDeleted[msg.ID] = true
				}
			}
		}
		// 不在回收站的外部导入件：按账号一条连接批量 MOVE 到镜像回收站。
		// 以前逐封 applyMessageDeleteOne，每封都 DialTLS+LOGIN；几十封就要几十秒，
		// 前端超时后用户重试，已进回收站的信会被当成「再删一次」直接 EXPUNGE。
		byAccount := map[string][]*MailMessage{}
		for id, accountID := range externalAccounts {
			msg := owned[id]
			if msg == nil || isTrashFolderName(msg.Folder) {
				continue
			}
			byAccount[accountID] = append(byAccount[accountID], msg)
		}
		for accountID, list := range byAccount {
			if hasRemoteTrash, known := a.externalIMAPRemoteTrashState(r.Context(), accountID); known && !hasRemoteTrash {
				for _, msg := range list {
					remoteFailed[msg.ID] = externalIMAPRemoteError(externalIMAPNoTrashMessage)
				}
				continue
			}
			trashID, hasMirror := a.externalIMAPMirrorFolderIDForRole(r.Context(), accountID, "Trash")
			movedFailed := a.externalIMAPMoveManyOnServer(r.Context(), list, trashID, "Trash")
			for id, itemErr := range movedFailed {
				remoteFailed[id] = itemErr
			}
			for _, msg := range list {
				if movedFailed[msg.ID] == nil {
					batchMoved[msg.ID] = deleteBatchTarget{folderID: trashID, hasMirror: hasMirror}
				}
			}
		}
	}
	if folder != "" && action != "delete" && len(externalAccounts) > 0 {
		groups := map[string][]*MailMessage{}
		groupMirror := map[string]string{}
		for id := range externalAccounts {
			msg := owned[id]
			if msg == nil {
				continue
			}
			mirror := mirrorFolderFor(externalAccounts[id])
			if mirror == "" {
				// 解析不到镜像：循环里逐条报错，原位不动。
				continue
			}
			key := msg.MailboxID + "\x00" + mirror
			groups[key] = append(groups[key], msg)
			groupMirror[key] = mirror
		}
		for key, list := range groups {
			mailboxID := strings.SplitN(key, "\x00", 2)[0]
			mirror := groupMirror[key]
			targetID, err := a.ensureFolder(r.Context(), mailboxID, mirror)
			if err != nil {
				for _, msg := range list {
					remoteFailed[msg.ID] = err
				}
				continue
			}
			folderIDs[key] = targetID
			for id, itemErr := range a.externalIMAPMoveManyOnServer(r.Context(), list, targetID, mirror) {
				remoteFailed[id] = itemErr
			}
		}
	}
	updated := 0
	missing := make([]string, 0)
	failed := make([]string, 0)
	mirrorBlocked := 0
	alreadyThere := 0
	for _, id := range ids {
		msg := owned[id]
		if msg == nil {
			missing = append(missing, id)
			continue
		}
		// 每封独立的错误变量：之前复用外层的 err，前面某封建文件夹失败后，
		// 后面命中 folderIDs 缓存、根本没尝试移动的邮件也会被算成失败。
		var itemErr error
		if ambiguousExternal[id] {
			failed = append(failed, id)
			continue
		}
		switch action {
		case "read":
			itemErr = a.applyMessageRead(r.Context(), msg, true)
		case "unread":
			itemErr = a.applyMessageRead(r.Context(), msg, false)
		case "star":
			itemErr = a.applyMessageStar(r.Context(), msg, true)
		case "unstar":
			itemErr = a.applyMessageStar(r.Context(), msg, false)
		case "delete":
			if remoteErr := remoteFailed[msg.ID]; remoteErr != nil {
				// 远端批量删除/移动失败时不能继续删本地：本地删了远端还在，
				// 下一轮同步会把信重新导回来，用户以为删掉了、其实没删。
				itemErr = remoteErr
				break
			}
			if batchDeleted[msg.ID] {
				own := map[string]bool{}
				if acct := externalAccounts[msg.ID]; acct != "" {
					own[acct] = true
				}
				itemErr = a.applyMessageDeleteLocalWithTwins(r.Context(), msg, externalAccounts[msg.ID] != "", own)
			} else if target, moved := batchMoved[msg.ID]; moved {
				// 远端已在批量步骤移进镜像回收站，这里只做本地收尾。
				if target.hasMirror {
					itemErr = a.moveMessageMaildir(r.Context(), msg.ID, target.folderID)
				} else {
					itemErr = a.applyMessageDeleteLocal(r.Context(), msg)
				}
				if itemErr == nil && externalAccounts[msg.ID] != "" {
					a.applyMessageDeleteTwins(r.Context(), msg, map[string]bool{externalAccounts[msg.ID]: true})
				}
			} else {
				itemErr = a.applyMessageDelete(r.Context(), msg)
			}
		default:
			if err := remoteFailed[msg.ID]; err != nil {
				itemErr = err
				break
			}
			targetFolder := normalizedFolder
			if accountID, mapped := externalAccounts[msg.ID]; mapped {
				mirror := mirrorFolderFor(accountID)
				if mirror == "" {
					// 这个账号没有该角色的镜像文件夹（Gmail/QQ 都没有 Archive）：
					// 搬进普通文件夹等于让邮件从外部视图消失，原位不动并报错。
					itemErr = errExternalMirrorFolderRequired
					mirrorBlocked++
					break
				}
				targetFolder = mirror
			}
			folderKey := msg.MailboxID + "\x00" + targetFolder
			folderID, ok := folderIDs[folderKey]
			if !ok {
				folderID, itemErr = a.ensureFolder(r.Context(), msg.MailboxID, targetFolder)
				if itemErr == nil {
					folderIDs[folderKey] = folderID
				}
			}
			if itemErr == nil {
				if folderID == msg.FolderID {
					// 目标就是当前文件夹（外部角色解析回同一个镜像、或 Archive→Archive）：
					// 旧代码返回 200 updated++，用户看到「已处理」但邮件没动。
					itemErr = errMessageAlreadyInFolder
					alreadyThere++
					break
				}
				itemErr = a.moveMessageMaildir(r.Context(), msg.ID, folderID)
			}
		}
		if itemErr != nil {
			failed = append(failed, id)
			continue
		}
		updated++
	}
	reason := ""
	if mirrorBlocked > 0 && mirrorBlocked == len(failed) {
		reason = errExternalMirrorFolderRequired.Error()
	}
	if reason == "" && alreadyThere > 0 && alreadyThere == len(failed) {
		reason = errMessageAlreadyInFolder.Error()
	}
	if reason == "" && len(ambiguousExternal) > 0 && len(ambiguousExternal) == len(failed) {
		reason = errExternalMessageAmbiguousAccount.Error()
	}
	// 批量标记已读同样要推远端：Gmail/QQ 上几十封逐封开连接会超时，这里按
	// 账号+远端文件夹合并成一条 STORE（helper 内部分组）。
	if action == "read" || action == "unread" {
		failedSet := make(map[string]bool, len(failed))
		for _, id := range failed {
			failedSet[id] = true
		}
		targets := make([]string, 0, len(ids))
		for _, id := range ids {
			if owned[id] != nil && !failedSet[id] {
				targets = append(targets, id)
			}
		}
		a.externalIMAPSyncReadStateOnServer(r.Context(), targets, action == "read")
	}
	// 星标同理：一次勾选一批，合并成一条 STORE 推到远端。
	if action == "star" || action == "unstar" {
		failedSet := make(map[string]bool, len(failed))
		for _, id := range failed {
			failedSet[id] = true
		}
		targets := make([]string, 0, len(ids))
		for _, id := range ids {
			if owned[id] != nil && !failedSet[id] {
				targets = append(targets, id)
			}
		}
		a.externalIMAPSyncStarStateOnServer(r.Context(), targets, action == "star")
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"ok":      len(failed) == 0,
		"updated": updated,
		"missing": missing,
		"failed":  failed,
		"error":   reason,
	})
}

// readAllFolderBatch 是单次请求最多处理的邮件数。逐封重命名 maildir 文件是
// 磁盘操作，一次几千封会让请求挂住；客户端按返回的 remaining 接着调。
const readAllFolderBatch = 500

func (a *App) handleReadAllFolder(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		MailboxID string `json:"mailboxId"`
		Folder    string `json:"folder"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	name, err := normalizeFolderNameForUser(req.Folder)
	if err != nil {
		badRequest(w, err)
		return
	}
	mb, err := a.mailboxByID(r.Context(), strings.TrimSpace(req.MailboxID))
	if err != nil || mb.UserID != user.ID || mb.Status != "active" {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	var folderID string
	if err := a.db.QueryRowContext(r.Context(), `SELECT id FROM folders WHERE mailbox_id=? AND lower(name)=lower(?)`, mb.ID, name).Scan(&folderID); err != nil {
		respondError(w, http.StatusNotFound, "folder not found")
		return
	}
	updated, err := a.markFolderRead(r.Context(), mb.ID, folderID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to mark folder read")
		return
	}
	var remaining int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM messages WHERE mailbox_id=? AND folder_id=? AND is_read=0`, mb.ID, folderID).Scan(&remaining); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to count remaining messages")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"updated": updated, "remaining": remaining})
}

// markFolderRead 把整个文件夹标为已读，并且同步改 maildir 文件名的 S 标志。
// 只改库不改文件名的话，下一轮 maildir 同步会按 `:2,` 里缺 S 把它们判回未读，
// 「全部已读」等于没点。
func (a *App) markFolderRead(ctx context.Context, mailboxID, folderID string) (int, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT id,COALESCE(raw_path,''),is_starred FROM messages
		WHERE mailbox_id=? AND folder_id=? AND is_read=0 LIMIT ?`, mailboxID, folderID, readAllFolderBatch)
	if err != nil {
		return 0, err
	}
	type unreadMessage struct {
		id, rawPath string
		starred     bool
	}
	items := []unreadMessage{}
	for rows.Next() {
		var item unreadMessage
		var starred int
		if err := rows.Scan(&item.id, &item.rawPath, &starred); err != nil {
			rows.Close()
			return 0, err
		}
		item.starred = starred != 0
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	if len(items) == 0 {
		return 0, nil
	}
	modSeq, err := a.bumpFolderModSeq(ctx, folderID)
	if err != nil {
		return 0, err
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	updated := 0
	updatedIDs := make([]string, 0, len(items))
	for _, item := range items {
		committed, itemErr := func() (bool, error) {
			// 与单封标记、同步的 rename 共用同一把 per-message 锁：否则并发方
			// 会按旧 raw_path 计算目标，出现 ENOENT 或用旧路径覆盖新 raw_path。
			defer a.lockMaildirMessage(item.id)()
			newPath := item.rawPath
			if item.rawPath != "" {
				ok, pathErr := a.pathIsUnderMaildirRoot(item.rawPath)
				if pathErr != nil {
					// 路径都算不出来时不能碰数据库：否则库已读、文件仍未读，
					// 下一轮同步还会按文件名翻回去。
					a.log.Warn("failed to validate maildir path for read-all", "message", item.id, "error", pathErr)
					return false, nil
				}
				if !ok {
					// raw_path 过期、配置换过 MaildirRoot、或数据被写脏：跳过这条，
					// 让接口如实返回 remaining，而不是假装成功。
					a.log.Warn("maildir path outside root for read-all", "message", item.id, "path", item.rawPath)
					return false, nil
				}
				target := maildirPathWithFlags(item.rawPath, true, item.starred)
				if target != item.rawPath {
					if mkErr := os.MkdirAll(filepath.Dir(target), 0o755); mkErr == nil {
						if renameErr := os.Rename(item.rawPath, target); renameErr == nil {
							_ = applyMaildirOwnership(target)
							newPath = target
						} else {
							// 文件没改成 S 标志就绝不能把库标成已读：下一轮同步
							// 会按缺 S 翻回未读，接口却已经报告成功了。
							a.log.Warn("failed to rename maildir file for read-all", "message", item.id, "error", renameErr)
							return false, nil
						}
					} else {
						a.log.Warn("failed to prepare maildir directory for read-all", "message", item.id, "error", mkErr)
						return false, nil
					}
				}
			}
			if _, err := a.db.ExecContext(ctx, `UPDATE messages SET is_read=1,raw_path=?,imap_modseq=?,updated_at=? WHERE id=?`,
				newPath, modSeq, now, item.id); err != nil {
				return false, err
			}
			return true, nil
		}()
		if itemErr != nil {
			// 每行 UPDATE 都独立提交：失败返回前先把已经标成已读的行推给远端，
			// 否则下一轮 external sync 会把它们按远端未读状态翻回去。
			if len(updatedIDs) > 0 {
				a.externalIMAPSyncReadStateOnServer(ctx, updatedIDs, true)
			}
			return updated, itemErr
		}
		if !committed {
			continue
		}
		updated++
		updatedIDs = append(updatedIDs, item.id)
	}
	if len(updatedIDs) > 0 {
		a.externalIMAPSyncReadStateOnServer(ctx, updatedIDs, true)
	}
	return updated, nil
}
