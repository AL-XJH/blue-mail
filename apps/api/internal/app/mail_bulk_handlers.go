package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	bulkMessageMaxIDs = 200
	flagBatchSize     = 32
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
	return a.updateMessageMaildirFlags(ctx, msg.ID, &read, nil)
}

func (a *App) applyMessageStar(ctx context.Context, msg *MailMessage, starred bool) error {
	return a.updateMessageMaildirFlags(ctx, msg.ID, nil, &starred)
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
	return a.moveMessageMaildirChecked(ctx, msg.ID, folderID, msg, maildirMoveScope{localMessage: true, localTarget: true})
}

func (a *App) moveMessageToFolderID(ctx context.Context, msg *MailMessage, folderID, name string) error {
	// 外部账号导入件：先把远端也移过去，成功才动本地。远端失败就整体失败，
	// 避免本地显示已移动、邮箱那边还在原地。
	if err := a.externalIMAPMoveOnServer(ctx, msg, folderID, name); err != nil {
		return err
	}
	return a.moveMessageMaildirFrom(ctx, msg.ID, folderID, msg)
}

// 已经在 Trash 里的再删就是彻底删除，否则先移进 Trash —— 与单封删除一致。
func (a *App) applyMessageDelete(ctx context.Context, msg *MailMessage) error {
	// 远端操作可能摘掉映射。清理副本只能使用操作前的唯一账号快照。
	ownAccounts, err := a.externalIMAPAccountIDsForMessage(ctx, msg.ID)
	if err != nil {
		return err
	}
	if len(ownAccounts) > 1 {
		return errExternalMessageAmbiguousAccount
	}
	if err := a.applyMessageDeleteOne(ctx, msg, ownAccounts); err != nil {
		return err
	}
	if len(ownAccounts) == 1 {
		a.applyMessageDeleteTwins(ctx, msg, ownAccounts)
	}
	return nil
}

// applyMessageDeleteTwins 处理同 mailbox、同 Message-ID 的其它本地副本。
// 单封删除和批量删除（远端已在批处理里删掉、本地只删一行）都要调用，
// 否则批量删了回收站里的那份，收件箱里的旧副本还留着，看起来像没删掉。
// 副本处理失败只记日志，不影响主删除结果。
func (a *App) applyMessageDeleteTwins(ctx context.Context, msg *MailMessage, ownAccounts map[string]bool) {
	a.deleteUnselectedTwins(ctx, msg, ownAccounts, nil)
}

func (a *App) deleteUnselectedTwins(ctx context.Context, msg *MailMessage, ownAccounts, selected map[string]bool) {
	// 不能凭重复的占位符、残缺头或多值头对未选中的邮件执行删除。
	if normalizeMessageID(msg.MessageID) == "" {
		return
	}
	if len(ownAccounts) == 0 {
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
		// 已勾选的邮件由各自的批量结果决定，不能重试失败项或对刚移入回收站的行
		// 再删一次。永久删除必须由用户明确选中回收站里的那一封。
		if selected[twin.ID] || isTrashFolderName(twin.Folder) {
			continue
		}
		if !a.messageCopyBelongsToSameSource(ctx, twin, ownAccounts) {
			continue
		}
		if twinErr := a.applyMessageDeleteOne(ctx, twin, ownAccounts); twinErr != nil {
			a.log.Warn("failed to delete duplicate external message copy", "message", twin.ID, "message_id", msg.MessageID, "error", twinErr)
		}
	}
}

// messageCopyBelongsToSameSource 判断同 Message-ID 的另一行是不是「同一封邮件的
// 重复副本」：被删除邮件所属外部账号的镜像副本，或旧去重
// 缺陷留下的普通本地副本。
//
// 同 Message-ID 不等于同一份数据：同一封信发给两个外部地址时，两个账号各导入
// 一行；本地 Sent 也可能有一份（自己发出、只是恰好同 ID）。删 A 账号的邮件
// 不能连带把 B 账号的远端信 MOVE/EXPUNGE 掉（不可逆的远端误删），也不能顺手
// 把用户自己发出的副本搬进回收站——只有那份本来就是「导入件副本」时才清。
func (a *App) messageCopyBelongsToSameSource(ctx context.Context, twin *MailMessage, ownAccounts map[string]bool) bool {
	// 多个账号可共用同一本地文件夹。必须先查完全部映射，不能仅凭文件夹
	// 相同或其中一条映射匹配就删除其它账号也在使用的副本。
	accounts, err := a.externalIMAPAccountIDsForMessage(ctx, twin.ID)
	if err != nil {
		a.log.Warn("failed to load mapping for duplicate copy", "message", twin.ID, "error", err)
		return false
	}
	if len(accounts) > 0 {
		for id := range accounts {
			if !ownAccounts[id] {
				return false
			}
		}
		return true
	}
	// 没有映射时，即便与导入件同文件夹，也要保护用户自己的邮件。
	// 旧去重缺陷留下的普通本地副本照旧清掉，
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

// 批量远端操作已完成。指定镜像时直接移入镜像，否则按选中时的文件夹执行本地删除。
func (a *App) finishBulkDelete(ctx context.Context, msg *MailMessage, mappings []externalIMAPRemoteMapping, mirrorID string, selected map[string]bool) error {
	var accountID string
	if len(mappings) > 0 {
		accountID = mappings[0].AccountID
	}
	var err error
	if mirrorID != "" {
		err = a.moveMessageMaildirFrom(ctx, msg.ID, mirrorID, msg)
	} else if accountID != "" && isTrashFolderName(msg.Folder) {
		// 批量远端删除已成功，沿用删除前的账号快照确认镜像归属。
		err = a.deleteMessageVersion(ctx, msg, nil, mappings)
	} else {
		err = a.finishTrashMove(ctx, msg, accountID == "")
	}
	if err == nil && accountID != "" {
		a.deleteUnselectedTwins(ctx, msg, map[string]bool{accountID: true}, selected)
	}
	return err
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

// 显式排除空 Message-ID，让 SQLite 用 (mailbox_id,message_id) 部分索引定位副本。
const otherMessageCopiesSQL = `SELECT m.id,m.mailbox_id,COALESCE(m.folder_id,''),COALESCE(f.name,''),m.is_read,m.is_starred,m.message_id,m.imap_uid,m.imap_modseq
		FROM messages m LEFT JOIN folders f ON f.id=m.folder_id
		WHERE m.mailbox_id=? AND m.message_id<>'' AND m.message_id=? AND m.id<>?`

// otherMessageCopies 找同邮箱里 Message-ID 相同的其它本地副本。
func (a *App) otherMessageCopies(ctx context.Context, mailboxID, messageID, excludeID string) ([]*MailMessage, error) {
	if messageID == "" {
		return nil, nil
	}
	rows, err := a.db.QueryContext(ctx, otherMessageCopiesSQL, mailboxID, messageID, excludeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*MailMessage{}
	for rows.Next() {
		var item MailMessage
		var read, starred int
		if err := rows.Scan(&item.ID, &item.MailboxID, &item.FolderID, &item.Folder, &read, &starred, &item.MessageID, &item.IMAPUID, &item.IMAPModSeq); err != nil {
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

func (a *App) applyMessageDeleteOne(ctx context.Context, msg *MailMessage, ownAccounts map[string]bool) error {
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
	// 快照之后新增或换绑的账号不能参与本次 MOVE/EXPUNGE，包括同 ID 副本。
	for _, mapping := range mappings {
		if !ownAccounts[mapping.AccountID] {
			return errExternalMessageAmbiguousAccount
		}
	}
	if len(mappings) > 0 {
		accountID := mappings[0].AccountID
		if isTrashFolderName(msg.Folder) {
			if err := a.externalIMAPDeleteOnServer(ctx, msg); err != nil {
				return err
			}
			return a.deleteMessageVersion(ctx, msg, nil, mappings)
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
				return a.moveMessageMaildirFrom(ctx, msg.ID, trashID, msg)
			}
		}
	}
	if len(mappings) == 0 {
		return a.applyMessageDeleteLocal(ctx, msg)
	}
	return a.finishTrashMove(ctx, msg, false)
}

// applyMessageDeleteLocal 只动本地：Trash 里的彻底删文件+记墓碑，否则移进
// 本地 Trash。远端操作由调用方先做（单封逐条、批量按文件夹合并）。
func (a *App) applyMessageDeleteLocal(ctx context.Context, msg *MailMessage) error {
	return a.finishTrashMove(ctx, msg, true)
}

func (a *App) finishTrashMove(ctx context.Context, msg *MailMessage, requireLocal bool) error {
	// 自建文件夹也可能叫「外部 · 工作 · 已删除」。没有远端映射时只认系统名。
	if strings.EqualFold(msg.Folder, "Trash") {
		return a.permanentlyDeleteMessage(ctx, msg)
	}
	trashID, err := a.ensureFolder(ctx, msg.MailboxID, "Trash")
	if err != nil {
		return err
	}
	return a.moveMessageMaildirChecked(ctx, msg.ID, trashID, msg, maildirMoveScope{localMessage: requireLocal})
}

// ids 已去重。固定顺序加锁，避免交叠批次互等。读完并释放数据库连接后，
// 仍在同一组消息锁内复核归属并写回，调用方在解锁后再同步远端。
func (a *App) withLockedFlagStates(ctx context.Context, ids []string, scope *flagWriteScope, apply func(map[string]maildirMessageState) error) error {
	locks := slices.Clone(ids)
	slices.Sort(locks)
	args := make([]any, 0, len(ids))
	for _, id := range locks {
		defer a.lockMaildirMessage(id)()
		args = append(args, id)
	}
	defer a.holdMaildirPaths()()
	query := `SELECT m.id,COALESCE(m.mailbox_id,''),COALESCE(m.folder_id,''),m.raw_path,m.is_read,m.is_starred,m.imap_uid,m.imap_modseq FROM messages m WHERE m.id IN (?` + strings.Repeat(",?", len(ids)-1) + `)`
	// 等锁期间星标、标签、正文或外部映射都可能变化。复用选取候选时的条件与时间边界。
	query, args = scope.guard(query, args)
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	states := make(map[string]maildirMessageState, len(ids))
	for rows.Next() {
		var id string
		var state maildirMessageState
		var read, starred int
		if err := rows.Scan(&id, &state.MailboxID, &state.FolderID, &state.RawPath, &read, &starred, &state.IMAPUID, &state.IMAPModSeq); err != nil {
			return err
		}
		state.IsRead, state.IsStarred = intBool(read), intBool(starred)
		states[id] = state
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return apply(states)
}

// 仅合并连续的无文件邮件。跨文件夹的组由 setFilelessFlagsBatch 分配各自的
// MODSEQ，涉及文件改名时则在请求中的原位置处理，避免后续邮件抢先提交。
func flagUpdateGroups(ids []string, states map[string]maildirMessageState, batchFileless bool) iter.Seq[[]string] {
	return func(yield func([]string) bool) {
		for len(ids) > 0 {
			n := 1
			if batchFileless && states[ids[0]].RawPath == "" {
				for n < len(ids) && states[ids[n]].RawPath == "" {
					n++
				}
			}
			if !yield(ids[:n:n]) {
				return
			}
			ids = ids[n:]
		}
	}
}

const activeFlagOwner = `EXISTS(SELECT 1 FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id
 WHERE mb.id=m.mailbox_id AND mb.user_id=? AND mb.status='active' AND d.status='active')`

// 本地邮件返回空字符串，多账号返回 NULL，单账号的多个目录仍算同一来源。
const flagAccountSQL = `(SELECT CASE WHEN COUNT(*)=0 THEN '' WHEN MIN(em.account_id)=MAX(em.account_id) THEN MIN(em.account_id) END
 FROM external_imap_messages em WHERE em.local_message_id=m.id)`

// 复用选中时的账号。一个账号可有多个目录；换绑、解绑、新增第二账号
// 都不能让旧请求改动邮件。纯本地批次只需按 local_message_id 查一次索引。
func bulkFlagScope(userID string, ids []string, owned map[string]*MailMessage) flagWriteScope {
	scope := flagWriteScope{where: activeFlagOwner, args: []any{userID}}
	var cases strings.Builder
	for _, id := range ids {
		if account := owned[id].ExternalAccountID; account != "" {
			cases.WriteString(" WHEN ? THEN ?")
			scope.args = append(scope.args, id, account)
		}
	}
	if cases.Len() == 0 {
		scope.where += " AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)"
	} else {
		scope.where += ` AND ` + flagAccountSQL + `=CASE m.id` + cases.String() + " ELSE '' END"
	}
	return scope
}

func (a *App) applyBulkFlags(ctx context.Context, userID string, ids []string, action string, owned map[string]*MailMessage) (map[string]bool, error) {
	updated := make(map[string]bool, len(ids))
	scope := bulkFlagScope(userID, ids, owned)
	err := a.withLockedFlagStates(ctx, ids, &scope, func(states map[string]maildirMessageState) error {
		pending := make([]string, 0, len(ids))
		star := action == "star" || action == "unstar"
		value := action == "read" || action == "star"
		for _, id := range ids {
			state, ok := states[id]
			if !ok || state.MailboxID != owned[id].MailboxID {
				continue
			}
			current := state.IsRead
			if star {
				current = state.IsStarred
			}
			if state.RawPath == "" && current == value {
				updated[id] = true
				continue
			}
			pending = append(pending, id)
		}
		for group := range flagUpdateGroups(pending, states, a.config().DBDriver == databaseDriverSQLite) {
			if len(group) > 1 {
				committed, _ := a.setFilelessFlagsBatch(ctx, states, group, star, value, &scope)
				if committed {
					for _, id := range group {
						updated[id] = true
					}
					continue
				}
			}
			for _, id := range group {
				state := states[id]
				read, starred := state.IsRead, state.IsStarred
				if star {
					starred = value
				} else {
					read = value
				}
				updated[id] = a.persistScopedFlagsLocked(ctx, id, state, read, starred, &scope) == nil
			}
		}
		return nil
	})
	return updated, err
}

// 只返回固定提示，不能把文件路径、数据库错误或远端响应发给客户端。
type bulkFailureDetail struct {
	ID      string `json:"id"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func bulkFailureSummary(details []bulkFailureDetail) string {
	if len(details) == 0 {
		return ""
	}
	counts := make(map[string]int)
	var reasons []string
	for _, detail := range details {
		if counts[detail.Message] == 0 {
			reasons = append(reasons, detail.Message)
		}
		counts[detail.Message]++
	}
	// 单一原因保留原提示。混合失败按原因首次出现的顺序汇总。
	if len(reasons) == 1 {
		return reasons[0]
	}
	for i, reason := range reasons {
		reasons[i] = fmt.Sprintf("%s（%d 封）", reason, counts[reason])
	}
	return strings.Join(reasons, "；")
}

var errLocalMessageMirrorTarget = errors.New("本地邮件不能移入外部邮箱镜像文件夹")

type messageMoveTarget struct {
	id, name string
	err      error
}

// 显式移动只查已有文件夹。聚合视图下不同邮箱可能没有同名目标，
// 也不能把本地邮件移进镜像，或把导入件移到另一账号的镜像。
func (a *App) resolveBulkMoveTarget(ctx context.Context, mailboxID, accountID, name string, existingOnly bool) messageMoveTarget {
	if accountID != "" && isSystemFolderName(name) {
		mirror, ok := a.externalIMAPMirrorFolderNameForRole(ctx, accountID, name)
		if !ok {
			return messageMoveTarget{err: errExternalMirrorFolderRequired}
		}
		name = mirror
	}
	if !existingOnly && accountID == "" {
		id, err := a.ensureFolder(ctx, mailboxID, name)
		return messageMoveTarget{id: id, name: name, err: err}
	}
	return a.lookupMoveTarget(ctx, mailboxID, accountID, name)
}

func (a *App) lookupMoveTarget(ctx context.Context, mailboxID, accountID, name string) messageMoveTarget {
	var target messageMoveTarget
	var mirror, sameAccount bool
	target.err = a.db.QueryRowContext(ctx, `SELECT f.id,f.name,
		EXISTS(SELECT 1 FROM external_imap_folder_states fs WHERE fs.local_folder_id=f.id),
		EXISTS(SELECT 1 FROM external_imap_folder_states fs WHERE fs.local_folder_id=f.id AND fs.account_id=?)
		FROM folders f WHERE f.mailbox_id=? AND lower(f.name)=lower(?)`, accountID, mailboxID, name).Scan(&target.id, &target.name, &mirror, &sameAccount)
	if target.err == nil {
		if accountID != "" && !sameAccount {
			target.err = errExternalMirrorFolderRequired
		} else if accountID == "" && (mirror || maildirFolderIsExternalMirror(target.name)) {
			target.err = errLocalMessageMirrorTarget
		}
	}
	return target
}

// applyBulkLabel resolves existing labels in each active owned mailbox. Missing
// messages and external imports stay absent from the map. A false entry means
// that the message is visible but its mailbox has no unique matching label.
func (a *App) applyBulkLabel(ctx context.Context, userID string, ids []string, labelID string, add bool) (map[string]bool, error) {
	match := "l.id=?"
	if name, aggregate := strings.CutPrefix(labelID, "all:"); aggregate {
		match = "lower(l.name)=lower(?)"
		labelID = strings.TrimSpace(name)
	}
	args := []any{labelID, userID}
	for _, id := range ids {
		args = append(args, id)
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT m.id,COALESCE(MIN(l.id),''),COUNT(l.id),COUNT(ml.label_id)
 FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id JOIN domains d ON d.id=mb.domain_id
 LEFT JOIN mail_labels l ON l.mailbox_id=m.mailbox_id AND `+match+`
 LEFT JOIN message_labels ml ON ml.message_id=m.id AND ml.label_id=l.id
 WHERE mb.user_id=? AND mb.status='active' AND d.status='active'
 AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)
 AND m.id IN (?`+strings.Repeat(",?", len(ids)-1)+`) GROUP BY m.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	resolved := make(map[string]bool, len(ids))
	var pairs []any
	for rows.Next() {
		var id, label string
		var matches, linked int
		if err := rows.Scan(&id, &label, &matches, &linked); err != nil {
			return nil, err
		}
		resolved[id] = matches == 1
		if matches == 1 && (linked > 0) != add {
			pairs = append(pairs, id, label)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	// Only write links whose state must change. Retried requests preserve
	// creation dates and count already-satisfied items as successful.
	if count := len(pairs) / 2; count > 0 {
		values := strings.TrimSuffix(strings.Repeat("(?,?),", count), ",")
		query := `WITH targets(mid,lid) AS (VALUES ` + values + `) `
		if add {
			query += `INSERT INTO message_labels(message_id,label_id,created_at) SELECT mid,lid,? FROM targets`
			pairs = append(pairs, a.now().UTC().Format(time.RFC3339Nano))
		} else {
			query += `DELETE FROM message_labels WHERE (message_id,label_id) IN (SELECT mid,lid FROM targets)`
		}
		result, err := tx.ExecContext(ctx, query, pairs...)
		if err != nil {
			return nil, err
		}
		if n, err := result.RowsAffected(); err != nil {
			return nil, err
		} else if n != int64(count) {
			return nil, errors.New("incomplete bulk label update")
		}
	}
	return resolved, tx.Commit()
}

// 必须先读完请求再执行批量写入，避免忽略尾随的预览或筛选条件。
func decodeMailAction(r *http.Request, dst any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxJSONRequestBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return errors.New("invalid mail action request")
	}
	return nil
}

func (a *App) handleBulkMessageAction(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		IDs               mailActionField[[]string] `json:"ids"`
		Action            mailActionField[string]   `json:"action"`
		LabelID           mailActionField[string]   `json:"labelId"`
		Folder            mailActionField[string]   `json:"folder"`
		ExternalAccountID mailActionField[string]   `json:"externalAccountId"`
	}
	if err := decodeMailAction(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action.value))
	var folder string
	switch action {
	case "label", "unlabel":
		// The bulk route already requires mail.messages.organize. Label changes also
		// require the permission checked by the single-message label routes.
		if !userHasPermission(user, PermissionMailLabels) {
			respondError(w, http.StatusForbidden, "permission required")
			return
		}
		req.LabelID.value = strings.TrimSpace(req.LabelID.value)
		if strings.TrimSpace(strings.TrimPrefix(req.LabelID.value, "all:")) == "" {
			badRequest(w, errors.New("label id is required"))
			return
		}
	case "read", "unread", "star", "unstar", "delete":
	case "move":
		folder = req.Folder.value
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
	if action == "move" || folder != "" {
		var err error
		normalizedFolder, err = normalizeFolderNameForUser(folder)
		if err != nil {
			badRequest(w, err)
			return
		}
	}

	seen := make(map[string]bool, len(req.IDs.value))
	ids := make([]string, 0, len(req.IDs.value))
	for _, id := range req.IDs.value {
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

	if action == "label" || action == "unlabel" {
		resolved, err := a.applyBulkLabel(r.Context(), user.ID, ids, req.LabelID.value, action == "label")
		if err != nil {
			a.log.Warn("bulk label update failed", "error", err)
			respondError(w, http.StatusInternalServerError, "failed to update message labels")
			return
		}
		missing, failed := []string{}, []string{}
		details := []bulkFailureDetail{}
		for _, id := range ids {
			if ok, visible := resolved[id]; !visible {
				missing = append(missing, id)
			} else if !ok {
				failed = append(failed, id)
				details = append(details, bulkFailureDetail{ID: id, Code: "label_not_found", Message: "该邮箱中没有可用的目标标签"})
			}
		}
		respondBulkMessageAction(w, len(resolved)-len(failed), missing, failed, details)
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
	// 在同一快照中核对归属和所有账号映射，不能按请求中的账号过滤。
	// 同一账号可映射多个目录，只有出现不同账号才拒绝操作。
	flagAction := action == "read" || action == "unread" || action == "star" || action == "unstar"
	columns, folderJoin := "COALESCE(m.folder_id,''),COALESCE(f.name,''),COALESCE(m.message_id,''),m.imap_uid,m.imap_modseq", " LEFT JOIN folders f ON f.id=m.folder_id"
	bulkTrash := action == "delete" && len(ids) > 1 && a.config().DBDriver == databaseDriverSQLite
	if action == "delete" {
		columns += `,CASE WHEN m.raw_path='' THEN 0 ELSE 1 END,COALESCE(em.remote_folder,''),COALESCE(em.uid_validity,0),COALESCE(em.uid,0)`
	}
	if flagAction {
		// 标记操作在加锁后重读实际状态，这里只判断是否适合合并批次。
		columns, folderJoin = "CASE WHEN m.raw_path='' THEN 0 ELSE 1 END", ""
	}
	query := `SELECT m.id,m.mailbox_id,em.account_id,` + columns + ` FROM messages m
 JOIN mailboxes mb ON mb.id=m.mailbox_id JOIN domains d ON d.id=mb.domain_id` + folderJoin + `
 LEFT JOIN external_imap_messages em ON em.local_message_id=m.id
 WHERE mb.user_id=? AND mb.status='active' AND d.status='active' AND m.id IN (` + strings.Join(marks, ",") + `)`
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load messages")
		return
	}
	owned := make(map[string]*MailMessage, len(ids))
	externalAccounts := map[string]string{}
	ambiguousExternal := map[string]bool{}
	deleteMappings := make(map[string][]externalIMAPRemoteMapping)
	fileless := true
	for rows.Next() {
		var msg MailMessage
		var account sql.NullString
		if flagAction {
			var hasFile int
			err = rows.Scan(&msg.ID, &msg.MailboxID, &account, &hasFile)
			fileless = fileless && hasFile == 0
		} else if action == "delete" {
			var hasFile int
			var mapping externalIMAPRemoteMapping
			err = rows.Scan(&msg.ID, &msg.MailboxID, &account, &msg.FolderID, &msg.Folder, &msg.MessageID, &msg.IMAPUID, &msg.IMAPModSeq, &hasFile, &mapping.RemoteFolder, &mapping.UIDValidity, &mapping.UID)
			if account.Valid {
				mapping.AccountID = account.String
				deleteMappings[msg.ID] = append(deleteMappings[msg.ID], mapping)
			}
			fileless = fileless && hasFile == 0
		} else {
			err = rows.Scan(&msg.ID, &msg.MailboxID, &account, &msg.FolderID, &msg.Folder, &msg.MessageID, &msg.IMAPUID, &msg.IMAPModSeq)
		}
		if err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to load messages")
			return
		}
		owned[msg.ID] = &msg
		if account.Valid {
			if prev, ok := externalAccounts[msg.ID]; ok && prev != account.String {
				ambiguousExternal[msg.ID] = true
			}
			externalAccounts[msg.ID] = account.String
			msg.ExternalAccountID = account.String
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		respondError(w, http.StatusInternalServerError, "failed to load messages")
		return
	}
	rows.Close()
	// 只合并同一本地 Trash 的选中项。先排除所有映射（含多账号），
	// 再由清空文件夹共用的事务复核路径、版本、归属、映射及排期。
	if bulkTrash && fileless && len(externalAccounts) == 0 && len(owned) > 1 && a.deleteSelectedLocalTrash(r.Context(), owned) {
		missing := []string{}
		for _, id := range ids {
			if owned[id] == nil {
				missing = append(missing, id)
			}
		}
		respondBulkMessageAction(w, len(owned), missing, []string{}, []bulkFailureDetail{})
		return
	}
	for id := range ambiguousExternal {
		delete(externalAccounts, id)
	}
	flagged := make(map[string]bool)
	if flagAction {
		targets := make([]string, 0, len(owned))
		for _, id := range ids {
			if owned[id] != nil && !ambiguousExternal[id] {
				targets = append(targets, id)
			}
		}
		// 每封映射邮件额外绑定 ID 和账号，给 SQLite 的 999 个参数上限留足空间。
		// 若文件在预查后创建，锁内仍通过 flagUpdateGroups 逐封改名。
		batchSize := flagBatchSize
		if fileless && a.config().DBDriver == databaseDriverSQLite {
			batchSize = bulkMessageMaxIDs
			if len(externalAccounts) > 0 {
				batchSize = min(batchSize, (999-4)/6)
			}
		}
		for batch := range slices.Chunk(targets, batchSize) {
			updated, err := a.applyBulkFlags(r.Context(), user.ID, batch, action, owned)
			if err != nil {
				a.log.Warn("failed to load bulk flag state", "error", err)
				continue
			}
			for id, ok := range updated {
				flagged[id] = ok
			}
		}
	}
	remoteFailed := map[string]error{}
	noTrash := errors.New(externalIMAPNoTrashMessage)
	// 已完成远端操作的邮件对应的本地目标。空值代表使用默认删除逻辑。
	batchTargets := map[string]string{}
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
					batchTargets[msg.ID] = ""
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
					remoteFailed[msg.ID] = noTrash
				}
				continue
			}
			trashID, _ := a.externalIMAPMirrorFolderIDForRole(r.Context(), accountID, "Trash")
			movedFailed := a.externalIMAPMoveManyOnServer(r.Context(), list, trashID, "Trash")
			for id, itemErr := range movedFailed {
				remoteFailed[id] = itemErr
			}
			for _, msg := range list {
				if movedFailed[msg.ID] == nil {
					batchTargets[msg.ID] = trashID
				}
			}
		}
	}
	// 每个邮箱和外部账号只解析一次目标，远端操作和本地落盘共用同一个 ID。
	type moveSource struct{ mailboxID, accountID string }
	targets := map[moveSource]messageMoveTarget{}
	if normalizedFolder != "" {
		groups := map[moveSource][]*MailMessage{}
		for _, id := range ids {
			msg := owned[id]
			if msg == nil || ambiguousExternal[id] {
				continue
			}
			source := moveSource{msg.MailboxID, externalAccounts[id]}
			target, ok := targets[source]
			if !ok {
				target = a.resolveBulkMoveTarget(r.Context(), source.mailboxID, source.accountID, normalizedFolder, action == "move")
				targets[source] = target
			}
			if source.accountID != "" && target.err == nil && target.id != msg.FolderID {
				groups[source] = append(groups[source], msg)
			}
		}
		for source, list := range groups {
			target := targets[source]
			for id, itemErr := range a.externalIMAPMoveManyOnServer(r.Context(), list, target.id, target.name) {
				remoteFailed[id] = itemErr
			}
		}
	}
	updated := 0
	missing := make([]string, 0)
	failed := make([]string, 0)
	details := make([]bulkFailureDetail, 0)
	fail := func(id, code, message string) {
		failed = append(failed, id)
		details = append(details, bulkFailureDetail{ID: id, Code: code, Message: message})
	}
	for _, id := range ids {
		msg := owned[id]
		if msg == nil {
			missing = append(missing, id)
			continue
		}
		// 每封独立的错误变量：之前复用外层的 err，前面某封建文件夹失败后，
		// 后面命中目标文件夹缓存、根本没尝试移动的邮件也会被算成失败。
		var itemErr error
		if ambiguousExternal[id] {
			fail(id, "ambiguous_account", errExternalMessageAmbiguousAccount.Error())
			continue
		}
		switch action {
		case "read", "unread", "star", "unstar":
			if !flagged[id] {
				fail(id, "local_update_failed", "本地邮件更新失败")
				continue
			}
		case "delete":
			if remoteErr := remoteFailed[msg.ID]; remoteErr != nil {
				// 远端批量删除/移动失败时不能继续删本地：本地删了远端还在，
				// 下一轮同步会把信重新导回来，用户以为删掉了、其实没删。
				itemErr = remoteErr
				break
			}
			if target, ok := batchTargets[msg.ID]; ok {
				itemErr = a.finishBulkDelete(r.Context(), msg, deleteMappings[msg.ID], target, seen)
			} else {
				// 批次快照中没有远端映射。沿用空账号集合做复核，不能像单封
				// 删除那样重新选取账号，否则会对等待期间新增的映射执行远端删除。
				itemErr = a.applyMessageDeleteOne(r.Context(), msg, nil)
			}
		default:
			if err := remoteFailed[msg.ID]; err != nil {
				itemErr = err
				break
			}
			target := targets[moveSource{msg.MailboxID, externalAccounts[id]}]
			switch {
			case action == "move" && (errors.Is(target.err, sql.ErrNoRows) || errors.Is(target.err, errLocalMessageMirrorTarget)):
				fail(id, "folder_not_found", "该邮箱中没有可用的目标文件夹")
				continue
			case target.err != nil:
				itemErr = target.err
			case target.id == msg.FolderID:
				itemErr = errMessageAlreadyInFolder
			default:
				local := externalAccounts[id] == ""
				itemErr = a.moveMessageMaildirChecked(r.Context(), id, target.id, msg, maildirMoveScope{localMessage: local, localTarget: local})
			}
		}
		if itemErr != nil {
			var remote *externalIMAPRemoteMutationError
			switch {
			case errors.Is(itemErr, errMessageAlreadyInFolder):
				fail(id, "already_in_folder", errMessageAlreadyInFolder.Error())
			case errors.Is(itemErr, errExternalMirrorFolderRequired):
				fail(id, "mirror_required", errExternalMirrorFolderRequired.Error())
			case errors.Is(itemErr, noTrash):
				fail(id, "remote_trash_missing", externalIMAPNoTrashMessage)
			case remoteFailed[id] != nil || errors.As(itemErr, &remote):
				fail(id, "remote_update_failed", "外部邮箱操作失败，请刷新后确认邮件状态")
			default:
				fail(id, "local_update_failed", "本地邮件更新失败")
			}
			continue
		}
		updated++
	}
	// 远端同步不占用消息锁。重复请求也要推送，便于修复远端标记。
	if flagAction && len(externalAccounts) > 0 {
		targets := make([]string, 0, len(externalAccounts))
		for _, id := range ids {
			if _, mapped := externalAccounts[id]; mapped && flagged[id] {
				targets = append(targets, id)
			}
		}
		if action == "read" || action == "unread" {
			a.externalIMAPSyncReadStateOnServer(r.Context(), targets, action == "read")
		} else {
			a.externalIMAPSyncStarStateOnServer(r.Context(), targets, action == "star")
		}
	}
	respondBulkMessageAction(w, updated, missing, failed, details)
}

func (a *App) deleteSelectedLocalTrash(ctx context.Context, owned map[string]*MailMessage) bool {
	items := make([]*MailMessage, 0, len(owned))
	for _, id := range slices.Sorted(maps.Keys(owned)) {
		msg := owned[id]
		if !strings.EqualFold(msg.Folder, "Trash") || msg.FolderID == "" {
			return false
		}
		if len(items) > 0 && (items[0].MailboxID != msg.MailboxID || items[0].FolderID != msg.FolderID) {
			return false
		}
		items = append(items, msg)
	}
	return len(items) > 1 && a.clearFilelessLocalBatch(ctx, items[0].MailboxID, items[0].FolderID, items)
}

func respondBulkMessageAction(w http.ResponseWriter, updated int, missing, failed []string, details []bulkFailureDetail) {
	respondJSON(w, http.StatusOK, map[string]any{
		"ok":             len(failed) == 0,
		"updated":        updated,
		"missing":        missing,
		"failed":         failed,
		"failureDetails": details,
		"error":          bulkFailureSummary(details),
	})
}

// readAllFolderBatch 是单次请求最多处理的邮件数。逐封重命名 maildir 文件是
// 磁盘操作，一次几千封会让请求挂住；客户端按返回的 remaining 接着调。
const readAllFolderBatch = 500

// 省略字段时保留整文件夹操作，显式空值（包括 null）不能静默扩大范围。
type mailActionScopeValue string

func (v *mailActionScopeValue) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil || *v != "" || strings.TrimSpace(value) == "" {
		return errors.New("mail action scope fields must be single non-empty strings when supplied")
	}
	*v = mailActionScopeValue(strings.TrimSpace(value))
	return nil
}

// encoding/json 默认让后一个同名字段覆盖前一个，null 还会保留预设值。
// 写操作只允许每个字段出现一次，只有省略字段才使用默认值。
type mailActionField[T any] struct {
	supplied bool
	value    T
}

func (f *mailActionField[T]) UnmarshalJSON(data []byte) error {
	if f.supplied || string(data) == "null" {
		return errors.New("duplicate or null mail action field")
	}
	f.supplied = true
	return json.Unmarshal(data, &f.value)
}

type readAllFolderScope struct {
	targetRead          bool
	localOnly           bool
	fileless            bool // 只用于选择批次大小，锁内重新检查实际路径。
	mailboxID, folderID string
	flagWriteScope
}

type flagWriteScope struct {
	where string
	args  []any
}

// 标签和远端映射的变更不持有消息锁。锁内读取和每次实际 UPDATE
// 都要使用同一筛选条件，否则前一组写入期间失去匹配的邮件也会被修改。
func (s *flagWriteScope) guard(query string, args []any) (string, []any) {
	if s == nil {
		return query, args
	}
	return query + " AND (" + s.where + ")", append(args, s.args...)
}

func mailboxReadScope(mailboxID string, targetRead bool) readAllFolderScope {
	where := "m.mailbox_id=? AND m.is_read=0"
	if !targetRead {
		where = "m.mailbox_id=? AND m.is_read=1"
	}
	return readAllFolderScope{mailboxID: mailboxID, targetRead: targetRead, flagWriteScope: flagWriteScope{where: where, args: []any{mailboxID}}}
}

func (s *readAllFolderScope) restrictToFolder(folderID string) {
	s.folderID = folderID
	s.where += " AND m.folder_id=?"
	s.args = append(s.args, folderID)
}

func unreadFolderScope(mailboxID, folderID string) readAllFolderScope {
	scope := mailboxReadScope(mailboxID, true)
	scope.restrictToFolder(folderID)
	return scope
}

func (a *App) handleReadAllFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MailboxID        mailActionScopeValue  `json:"mailboxId"`
		Folder           mailActionScopeValue  `json:"folder"`
		LabelID          mailActionScopeValue  `json:"labelId"`
		ThreadID         mailActionScopeValue  `json:"threadId"`
		Q                mailActionScopeValue  `json:"q"`
		Filter           mailActionScopeValue  `json:"filter"`
		ReceivedTimeZone mailActionScopeValue  `json:"receivedTimeZone"`
		On               mailActionScopeValue  `json:"on"`
		After            mailActionScopeValue  `json:"after"`
		Before           mailActionScopeValue  `json:"before"`
		Limit            mailActionField[int]  `json:"limit"`
		Read             mailActionField[bool] `json:"read"`
		Preview          mailActionField[bool] `json:"preview"`
	}
	req.Read.value = true
	req.Limit.value = readAllFolderBatch
	if err := decodeMailAction(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if req.Limit.value < 1 || req.Limit.value > readAllFolderBatch {
		badRequest(w, fmt.Errorf("limit must be between 1 and %d", readAllFolderBatch))
		return
	}
	if req.Folder == "" && req.LabelID == "" && req.ThreadID == "" {
		badRequest(w, errors.New("folder, labelId or threadId is required"))
		return
	}
	if req.MailboxID == "" {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	mb, err := a.mailboxForCurrentUserWithID(r, string(req.MailboxID))
	if err != nil {
		respondMailScopeLookupError(w, "mailbox", err)
		return
	}
	// 标回未读只作用于本地列表可见的邮件。原有整文件夹标为已读仍同步远端。
	hasReceivedDate := req.On != "" || req.After != "" || req.Before != ""
	if req.ReceivedTimeZone != "" && !hasReceivedDate && req.Q == "" {
		badRequest(w, errors.New("receivedTimeZone requires a search query or received date filter"))
		return
	}
	localOnly := hasReceivedDate || !req.Read.value || req.Q != "" || req.Filter != "" || req.LabelID != "" || req.ThreadID != ""
	// 路由只要求整理权限，查询结果数量还需要读取权限。
	if (localOnly || req.Preview.value) && !userHasPermission(currentUser(r), PermissionMailRead) {
		respondError(w, http.StatusForbidden, "permission required")
		return
	}
	// 标签和会话可跨文件夹。指定多个条件时取交集。
	scope := mailboxReadScope(mb.ID, req.Read.value)
	scope.where += " AND " + activeFlagOwner
	scope.args = append(scope.args, currentUser(r).ID)
	if req.Folder != "" {
		name, err := normalizeFolderNameForUser(string(req.Folder))
		if err != nil {
			badRequest(w, err)
			return
		}
		var folderID string
		if err := a.db.QueryRowContext(r.Context(), `SELECT id FROM folders WHERE mailbox_id=? AND lower(name)=lower(?)`, mb.ID, name).Scan(&folderID); err != nil {
			respondMailScopeLookupError(w, "folder", err)
			return
		}
		scope.restrictToFolder(folderID)
	}
	if req.LabelID != "" {
		labelID := string(req.LabelID)
		if !a.requireMailboxLabel(w, r.Context(), labelID, mb.ID) {
			return
		}
		// 选取、等待消息锁后的复核和剩余计数都按 ID 检查，避免删除后重建的同名标签被选中。
		scope.where += ` AND m.id IN (SELECT ml.message_id FROM message_labels ml JOIN mail_labels l ON l.id=ml.label_id WHERE l.mailbox_id=? AND l.id=?)`
		scope.args = append(scope.args, mb.ID, labelID)
	}
	if req.ThreadID != "" {
		threadID := string(req.ThreadID)
		if strings.ContainsRune(threadID, 0) {
			badRequest(w, errors.New("invalid threadId"))
			return
		}
		scope.where += " AND m.thread_id=?"
		scope.args = append(scope.args, threadID)
	}
	if localOnly {
		filter := strings.ToLower(string(req.Filter))
		switch filter {
		case "", "all", "read", "unread", "starred", "attachments":
		default:
			badRequest(w, errors.New("invalid read-all filter"))
			return
		}
		// 与本地列表保持相同的可见范围。只解析一次，保证选取和剩余计数
		// 对 newer_than 等相对时间条件使用同一时刻。
		criteria := url.Values{
			"q": {string(req.Q)}, "filter": {filter},
			"on": {string(req.On)}, "after": {string(req.After)}, "before": {string(req.Before)},
		}
		if req.ReceivedTimeZone != "" {
			criteria.Set("receivedTimeZone", string(req.ReceivedTimeZone))
		}
		filters, args, _, err := a.mailListFilters(criteria, nil)
		if err != nil {
			badRequest(w, err)
			return
		}
		scope.localOnly = true
		scope.where += ` AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id)` + filters
		scope.args = append(scope.args, args...)
	}
	// 预览只统计当前仍需变更的总数，不受单次写入上限影响。
	var updated int
	if !req.Preview.value {
		updated, err = a.markFolderReadBatch(r.Context(), scope, req.Limit.value)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update message read state")
			return
		}
	}
	var remaining int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM messages m WHERE `+scope.where, scope.args...).Scan(&remaining); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to count remaining messages")
		return
	}
	result := map[string]any{"updated": updated, "remaining": remaining}
	if req.Preview.value {
		result["preview"] = true
	}
	respondJSON(w, http.StatusOK, result)
}

// markFolderRead 把整个文件夹标为已读，并且同步改 maildir 文件名的 S 标志。
// 只改库不改文件名的话，下一轮 maildir 同步会按 `:2,` 里缺 S 把它们判回未读，
// 「全部已读」等于没点。
func (a *App) markFolderRead(ctx context.Context, mailboxID, folderID string) (int, error) {
	return a.markFolderReadBatch(ctx, unreadFolderScope(mailboxID, folderID), readAllFolderBatch)
}

func (a *App) markFolderReadBatch(ctx context.Context, scope readAllFolderScope, limit int) (int, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT m.id,CASE WHEN m.raw_path='' THEN 0 ELSE 1 END FROM messages m WHERE `+scope.where+` LIMIT ?`, append(scope.args, limit)...)
	if err != nil {
		return 0, err
	}
	var items []string
	scope.fileless = true
	for rows.Next() {
		var id string
		var hasFile int
		if err := rows.Scan(&id, &hasFile); err != nil {
			rows.Close()
			return 0, err
		}
		scope.fileless = scope.fileless && hasFile == 0
		items = append(items, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	updatedIDs, err := a.markFolderMessagesRead(ctx, scope, items)
	// 后续批次失败时也要把已经提交的行推给远端，否则同步会把它们翻回未读。
	// 筛选模式只操作本地邮件。提交后新增的远端映射不属于本次操作。
	if !scope.localOnly && len(updatedIDs) > 0 {
		a.externalIMAPSyncReadStateOnServer(ctx, updatedIDs, scope.targetRead)
	}
	return len(updatedIDs), err
}

func (a *App) markFolderMessagesRead(ctx context.Context, scope readAllFolderScope, ids []string) ([]string, error) {
	updated := make([]string, 0, len(ids))
	// 与批量标记共用 200 封上限，锁内重查还要为筛选条件预留绑定参数。
	batchSize := flagBatchSize
	if scope.fileless && a.config().DBDriver == databaseDriverSQLite && len(scope.args)+4*bulkMessageMaxIDs+3 <= 999 {
		batchSize = bulkMessageMaxIDs
	}
	for batch := range slices.Chunk(ids, batchSize) {
		err := a.withLockedFlagStates(ctx, batch, &scope.flagWriteScope, func(states map[string]maildirMessageState) error {
			pending := make([]string, 0, len(batch))
			for _, id := range batch {
				state, ok := states[id]
				if ok && state.MailboxID == scope.mailboxID && (scope.folderID == "" || state.FolderID == scope.folderID) && state.IsRead != scope.targetRead {
					pending = append(pending, id)
				}
			}
			for group := range flagUpdateGroups(pending, states, a.config().DBDriver == databaseDriverSQLite) {
				if len(group) > 1 {
					committed, err := a.setFilelessFlagsBatch(ctx, states, group, false, scope.targetRead, &scope.flagWriteScope)
					if err != nil {
						return err
					}
					if committed {
						updated = append(updated, group...)
						continue
					}
				}
				for _, id := range group {
					state := states[id]
					err := a.persistScopedFlagsLocked(ctx, id, state, scope.targetRead, state.IsStarred, &scope.flagWriteScope)
					if errors.Is(err, errReadAllScopeChanged) {
						continue
					}
					if errors.Is(err, errMaildirFlagFile) {
						a.log.Warn("failed to rename maildir file for read-all", "message", id, "error", err)
						continue
					}
					if err != nil {
						return err
					}
					updated = append(updated, id)
				}
			}
			return nil
		})
		if err != nil {
			return updated, err
		}
	}
	return updated, nil
}

// 只有整批都无需改名时才合并提交。按原顺序分配各自的 MODSEQ，条件更新
// 落空或触发器拒绝时回滚整批，再逐封处理以保留原有的部分成功语义。
func (a *App) setFilelessFlagsBatch(ctx context.Context, states map[string]maildirMessageState, ids []string, star, value bool, scope *flagWriteScope) (bool, error) {
	if len(ids) < 2 {
		return false, nil
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	type folderKey struct{ mailbox, folder string }
	groups := make(map[folderKey][]string)
	for _, id := range ids {
		state := states[id]
		key := folderKey{state.MailboxID, state.FolderID}
		groups[key] = append(groups[key], id)
	}
	sequences := make(map[string]int64, len(ids))
	for key, group := range groups {
		var last int64
		if err := tx.QueryRowContext(ctx, `UPDATE folders SET highest_modseq=MAX(highest_modseq,0)+? WHERE id=? AND mailbox_id=? RETURNING highest_modseq`, len(group), key.folder, key.mailbox).Scan(&last); err != nil {
			return false, nil
		}
		for i, id := range group {
			sequences[id] = last - int64(len(group)-1-i)
		}
	}
	column := "is_read"
	if star {
		column = "is_starred"
	}
	args := make([]any, 0, 4*len(ids)+3)
	var values strings.Builder
	for _, id := range ids {
		state := states[id]
		if values.Len() > 0 {
			values.WriteByte(',')
		}
		// Only format the two int64 counters. Keep IDs bound and the existing
		// four parameters per row so a 200-message batch still fits SQLite.
		fmt.Fprintf(&values, "(?,?,?,?,%d,%d)", state.IMAPUID, state.IMAPModSeq)
		args = append(args, id, sequences[id], state.MailboxID, state.FolderID)
	}
	args = append(args, boolInt(value), a.now().UTC().Format(time.RFC3339Nano), boolInt(!value))
	// Another writer can change a message and leave the folder and flags
	// unchanged. Reject the stale batch before retrying individual rows.
	query, args := scope.guard(`WITH batch(mid,seq,mailbox,folder,uid,oldseq) AS (VALUES `+values.String()+`)
 UPDATE messages AS m SET `+column+`=?,imap_modseq=batch.seq,updated_at=? FROM batch
	 WHERE m.id=batch.mid AND m.mailbox_id=batch.mailbox AND m.folder_id=batch.folder
	 AND m.imap_uid=batch.uid AND m.imap_modseq=batch.oldseq
	 AND raw_path='' AND `+column+`=?`, args)
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return false, nil
	}
	if n, err := result.RowsAffected(); err != nil || n != int64(len(ids)) {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
