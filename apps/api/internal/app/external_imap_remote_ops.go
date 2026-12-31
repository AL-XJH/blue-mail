package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// 外部邮箱的「本地操作」以前只改本地库，远端原封不动：在网页面板里把邮件
// 移进垃圾邮件/回收站，Gmail、Outlook、QQ 那边看不到任何变化。这里补齐远端
// 写入，语义跟主流客户端一致：
//   - 移动 = 远端 MOVE（没有 MOVE 时在 COPY 成功后按 UID 清除原件）
//   - 删除第一下 = 远端移到回收站
//   - 在回收站里再删 = 远端加 \Deleted 并 UID EXPUNGE，真正删掉
//
// 远端失败直接返回错误让接口报给前端，不做「本地成功远端静默失败」，否则两边
// 会越走越偏。

type externalIMAPRemoteMutationError struct {
	Err error
}

func (e *externalIMAPRemoteMutationError) Error() string { return e.Err.Error() }
func (e *externalIMAPRemoteMutationError) Unwrap() error { return e.Err }

func externalIMAPRemoteError(format string, args ...any) error {
	return &externalIMAPRemoteMutationError{Err: fmt.Errorf(format, args...)}
}

type externalIMAPRemoteMapping struct {
	AccountID    string
	RemoteFolder string
	UIDValidity  uint32
	UID          uint32
	MessageID    string
	IsRead       bool
	IsStarred    bool
	// 与映射在同一快照读取。0 表示尚无文件夹状态或 UIDVALIDITY 未知。
	currentValidity uint32
}

type externalIMAPFolderSnapshotCacheKey struct{}

type externalIMAPFolderSnapshotCache struct {
	mu    sync.Mutex
	items map[string]externalIMAPFolderSnapshotCacheEntry
}

type externalIMAPFolderSnapshotCacheEntry struct {
	folders   []externalIMAPRemoteFolder
	fetchedAt time.Time
	ok        bool
}

func withExternalIMAPFolderSnapshotCache(ctx context.Context) context.Context {
	if ctx.Value(externalIMAPFolderSnapshotCacheKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, externalIMAPFolderSnapshotCacheKey{}, &externalIMAPFolderSnapshotCache{
		items: map[string]externalIMAPFolderSnapshotCacheEntry{},
	})
}

// externalIMAPFolderSnapshot 在单次移动/删除操作里缓存账号的文件夹快照。
// 批量操作会逐封选主映射，不缓存时几百封邮件会重复查询并反序列化同一份快照。
func (a *App) externalIMAPFolderSnapshot(ctx context.Context, accountID string) ([]externalIMAPRemoteFolder, time.Time, bool) {
	cache, _ := ctx.Value(externalIMAPFolderSnapshotCacheKey{}).(*externalIMAPFolderSnapshotCache)
	if cache == nil {
		return a.loadExternalIMAPFolderSnapshot(ctx, accountID)
	}
	cache.mu.Lock()
	entry, ok := cache.items[accountID]
	cache.mu.Unlock()
	if ok {
		return entry.folders, entry.fetchedAt, entry.ok
	}
	folders, fetchedAt, found := a.loadExternalIMAPFolderSnapshot(ctx, accountID)
	cache.mu.Lock()
	if existing, loaded := cache.items[accountID]; loaded {
		entry = existing
	} else {
		entry = externalIMAPFolderSnapshotCacheEntry{folders: folders, fetchedAt: fetchedAt, ok: found}
		cache.items[accountID] = entry
	}
	cache.mu.Unlock()
	return entry.folders, entry.fetchedAt, entry.ok
}

func (a *App) externalIMAPMappingsForMessage(ctx context.Context, messageID string) ([]externalIMAPRemoteMapping, error) {
	items, err := a.externalIMAPMappingsByID(ctx, []any{messageID})
	return items[messageID], err
}

// 不在 SQL 中排除旧映射。当前文件夹仅剩旧 UID 时必须拒绝 MOVE，
// 否则主映射选择可能退回到 Gmail 的「所有邮件」。
func (a *App) externalIMAPMappingsByID(ctx context.Context, ids []any) (map[string][]externalIMAPRemoteMapping, error) {
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := a.db.QueryContext(ctx, `SELECT em.local_message_id,em.account_id,em.remote_folder,em.uid_validity,em.uid,em.message_id,em.is_read,em.is_starred,COALESCE(fs.uid_validity,0)
 FROM external_imap_messages em LEFT JOIN external_imap_folder_states fs ON fs.account_id=em.account_id AND fs.remote_folder=em.remote_folder
 WHERE em.local_message_id IN (`+marks+`)`, ids...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make(map[string][]externalIMAPRemoteMapping, len(ids))
	for rows.Next() {
		var id string
		var item externalIMAPRemoteMapping
		var read, starred int
		if err := rows.Scan(&id, &item.AccountID, &item.RemoteFolder, &item.UIDValidity, &item.UID, &item.MessageID, &read, &starred, &item.currentValidity); err != nil {
			return nil, err
		}
		item.IsRead = intBool(read)
		item.IsStarred = intBool(starred)
		items[id] = append(items[id], item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// 每批共用一次映射查询。游标完全关闭后再查文件夹，兼容 SQLite 单连接。
func (a *App) externalIMAPBulkMappings(ctx context.Context, messages []*MailMessage, failed map[string]error) map[string][]externalIMAPRemoteMapping {
	all := make(map[string][]externalIMAPRemoteMapping, len(messages))
	for start := 0; start < len(messages); start += 200 {
		chunk := messages[start:min(start+200, len(messages))]
		ids := make([]any, len(chunk))
		for i, msg := range chunk {
			ids[i] = msg.ID
		}
		items, err := a.externalIMAPMappingsByID(ctx, ids)
		if err != nil {
			a.log.Warn("failed to read external imap mappings for batch", "count", len(chunk), "error", err)
			for _, msg := range chunk {
				failed[msg.ID] = externalIMAPRemoteError("读取外部邮件同步状态失败，请稍后重试")
			}
			continue
		}
		for id, mappings := range items {
			all[id] = mappings
		}
	}
	return all
}

// 两端都来自远端快照或 UID 映射。只有 INBOX 可忽略大小写，其他
// 同名异大小写的邮箱可以同时存在，各自拥有独立的 UID 空间。
func sameExternalIMAPMailbox(left, right string) bool {
	return left == right || strings.EqualFold(left, "INBOX") && strings.EqualFold(right, "INBOX")
}

// externalIMAPRemoteFolderForLocal 把本地文件夹换成该账号的远端文件夹名。
// 先按 folder_states 的 local_folder_id 精确匹配（镜像文件夹），再按系统
// 角色（Inbox/Spam/Trash/Archive/Drafts/Sent）在文件夹快照里找。都找不到就
// 说明这是纯本地文件夹，调用方不做远端操作。
func (a *App) externalIMAPRemoteFolderForLocal(ctx context.Context, accountID, localFolderID, localFolderName string) (string, bool) {
	if strings.TrimSpace(accountID) == "" {
		return "", false
	}
	if strings.TrimSpace(localFolderID) != "" {
		var remote string
		err := a.db.QueryRowContext(ctx, `SELECT remote_folder FROM external_imap_folder_states WHERE account_id=? AND local_folder_id=? LIMIT 1`, accountID, localFolderID).Scan(&remote)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to resolve external imap remote folder", "account", accountID, "folder", localFolderID, "error", err)
		}
		if err == nil && strings.TrimSpace(remote) != "" {
			return remote, true
		}
	}
	role := externalIMAPSystemRole(localFolderName)
	if role == "" {
		return "", false
	}
	folders, _, ok := a.externalIMAPFolderSnapshot(ctx, accountID)
	if !ok {
		return "", false
	}
	for _, folder := range folders {
		if strings.EqualFold(folder.Role, role) {
			return folder.Name, true
		}
	}
	// QQ 的回收站不带 SPECIAL-USE，role 是 "Deleted Messages" 这种非标准值。
	if role == "Trash" {
		for _, candidate := range externalIMAPTrashFolderNames {
			if folder, found, _ := selectExternalIMAPFolder(folders, candidate); found {
				return folder.Name, true
			}
		}
	}
	return "", false
}

// externalIMAPTrashFolderNames 是服务端没给 SPECIAL-USE Trash 角色时的名称兜底。
// 找回收站路径与判断「有没有回收站」必须用同一份名单，否则会出现
// 「说有回收站、却找不到」的错配（QQ、网易、139 只回中文文件夹名）。
var externalIMAPTrashFolderNames = []string{"Deleted Messages", "已删除", "Deleted", "Trash", "回收站", "已删除邮件"}

// externalIMAPRemoteTrashState 判断账号远端有没有回收站角色。known=false 表示
// 还没有文件夹快照（同步没跑过），这时不能据此拒绝删除，沿用它原来的本地删除。
func (a *App) externalIMAPRemoteTrashState(ctx context.Context, accountID string) (hasTrash, known bool) {
	if strings.TrimSpace(accountID) == "" {
		return false, false
	}
	folders, _, ok := a.externalIMAPFolderSnapshot(ctx, accountID)
	if !ok {
		return false, false
	}
	for _, folder := range folders {
		if strings.EqualFold(folder.Role, "Trash") {
			return true, true
		}
	}
	// QQ/网易等不带 SPECIAL-USE，role 是 "Deleted Messages" 这种非标准值。
	for _, candidate := range externalIMAPTrashFolderNames {
		for _, folder := range folders {
			if strings.EqualFold(folder.Name, candidate) {
				return true, true
			}
		}
	}
	return false, true
}

// externalIMAPNoTrashMessage 用于「外部账号远端没有回收站角色」时的删除拦截。
// 这条路径以前只删本地，用户以为服务器上的信也删了。
const externalIMAPNoTrashMessage = "该邮箱账号没有回收站文件夹，无法在服务器端删除，请登录原邮箱客户端处理"

func externalIMAPSystemRole(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "inbox", "收件箱":
		return "Inbox"
	case "spam", "junk", "垃圾邮件":
		return "Spam"
	case "trash", "deleted", "已删除", "已删除邮件":
		return "Trash"
	case "archive", "存档", "归档":
		return "Archive"
	case "drafts", "草稿":
		return "Drafts"
	case "sent", "已发送", "已发邮件":
		return "Sent"
	}
	return ""
}

// externalIMAPFolderUIDValidity 返回某远端文件夹当前的 UIDVALIDITY（0 = 未知）。
// 映射行里的 UID 只在同一 UID 空间里有效：UIDVALIDITY 变了以后，旧行的 UID
// 可能指向另一封信，任何远端操作都必须先确认它属于当前空间。
func (a *App) externalIMAPFolderUIDValidity(ctx context.Context, accountID, remoteFolder string) (uint32, error) {
	var validity uint32
	err := a.db.QueryRowContext(ctx, `SELECT uid_validity FROM external_imap_folder_states WHERE account_id=? AND remote_folder=?`, accountID, remoteFolder).Scan(&validity)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("failed to read uid validity of %s: %w", remoteFolder, err)
	}
	return validity, nil
}

// 旧映射或文件夹未记录 UIDVALIDITY 时保留原有兼容行为。
func (m externalIMAPRemoteMapping) uidCurrent() bool {
	return m.UIDValidity == 0 || m.currentValidity == 0 || m.UIDValidity == m.currentValidity
}

// externalIMAPIsAllMailRemote 判断某个远端文件夹名是不是该账号的「所有邮件」。
// 只比中文名 `[Gmail]/所有邮件` 会漏掉英文界面的 `[Gmail]/All Mail`（以及其它
// 本地化名），导致主映射/彻底删除选中 INBOX、把 All Mail 副本留在服务器。
// 优先按文件夹快照里的 role=\All 判定，名称判定只作兜底。
func (a *App) externalIMAPIsAllMailRemote(ctx context.Context, accountID, remoteFolder string) bool {
	if strings.TrimSpace(remoteFolder) == "" {
		return false
	}
	folders, _, _ := a.externalIMAPFolderSnapshot(ctx, accountID)
	return externalIMAPSnapshotIsAllMail(folders, remoteFolder)
}

func externalIMAPSnapshotIsAllMail(folders []externalIMAPRemoteFolder, remoteFolder string) bool {
	for _, folder := range folders {
		if sameExternalIMAPMailbox(folder.Name, remoteFolder) {
			return externalIMAPFolderIsAllMail(folder)
		}
	}
	return externalIMAPFolderIsAllMail(externalIMAPRemoteFolder{Name: remoteFolder})
}

// externalIMAPPrimaryMapping 选一封邮件的主映射。Gmail 一封邮件会同时挂在
// INBOX 和「所有邮件」下，移动要挑跟当前本地文件夹对应的那条，否则从「所有
// 邮件」里 MOVE 等于把整封信从所有位置删掉。只返回仍属于当前 UID 空间的映射：
// UIDVALIDITY 变更后残留的旧行不能拿来对远端操作。
func (a *App) externalIMAPPrimaryMapping(ctx context.Context, msg *MailMessage, mappings []externalIMAPRemoteMapping) (*externalIMAPRemoteMapping, error) {
	return a.externalIMAPPrimaryMappingCached(ctx, msg, mappings, nil)
}

// 仅在本次批量操作选主映射期间复用，同名文件夹按账号隔离。
type externalIMAPFolderKey struct{ accountID, localID string }
type externalIMAPSourceFolders map[externalIMAPFolderKey]string

func (a *App) externalIMAPPrimaryMappingCached(ctx context.Context, msg *MailMessage, mappings []externalIMAPRemoteMapping, folders externalIMAPSourceFolders) (*externalIMAPRemoteMapping, error) {
	if len(mappings) == 0 {
		return nil, nil
	}
	if msg != nil && strings.TrimSpace(msg.FolderID) != "" {
		key := externalIMAPFolderKey{mappings[0].AccountID, msg.FolderID}
		remote, ok := folders[key]
		if !ok {
			err := a.db.QueryRowContext(ctx, `SELECT remote_folder FROM external_imap_folder_states WHERE local_folder_id=? AND account_id=? LIMIT 1`, msg.FolderID, mappings[0].AccountID).Scan(&remote)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				// 读不出当前文件夹的远端对应关系时不能继续猜：否则可能从「所有邮件」
				// 里 MOVE，等于把邮件从所有位置删掉。返回错误让调用方重试。
				a.log.Warn("failed to resolve current external imap folder for message", "message", msg.ID, "account", mappings[0].AccountID, "folder", msg.FolderID, "error", err)
				return nil, externalIMAPRemoteError("读取外部文件夹同步状态失败，请稍后重试")
			}
			if folders != nil {
				folders[key] = remote
			}
		}
		if strings.TrimSpace(remote) != "" {
			for i := range mappings {
				if sameExternalIMAPMailbox(mappings[i].RemoteFolder, remote) && mappings[i].uidCurrent() {
					return &mappings[i], nil
				}
			}
			// 当前文件夹只剩旧 UID 空间的映射：宁可不做远端操作，也不能拿
			// 旧 UID 去新空间里删/移另一封信。
			for i := range mappings {
				if sameExternalIMAPMailbox(mappings[i].RemoteFolder, remote) {
					return nil, nil
				}
			}
		}
	}
	for i := range mappings {
		if a.externalIMAPIsAllMailRemote(ctx, mappings[i].AccountID, mappings[i].RemoteFolder) {
			continue
		}
		if mappings[i].uidCurrent() {
			return &mappings[i], nil
		}
	}
	for i := range mappings {
		if mappings[i].uidCurrent() {
			return &mappings[i], nil
		}
	}
	return nil, nil
}

type externalIMAPRemoteWriter interface {
	MoveMessage(ctx context.Context, folder string, uid uint32, dest string) (newUID uint32, uidValidity uint32, hasNewUID bool, err error)
	MoveMessages(ctx context.Context, folder string, uids []uint32, dest string) (newUIDs []uint32, uidValidity uint32, err error)
	DeleteMessage(ctx context.Context, folder string, uid uint32) error
	DeleteMessages(ctx context.Context, folder string, uids []uint32) error
}

func (a *App) openExternalIMAPWriter(ctx context.Context, accountID string) (externalIMAPRemoteWriter, func(), error) {
	account, err := a.externalIMAPAccountByID(ctx, accountID)
	if err != nil {
		return nil, nil, err
	}
	client, err := a.externalIMAP.openExternalIMAPClient(ctx, account)
	if err != nil {
		a.log.Warn("failed to connect external imap for remote mutation", "account", accountID, "error", err)
		return nil, nil, externalIMAPRemoteError("连不上外部邮箱服务器，请稍后重试")
	}
	writer, ok := client.(externalIMAPRemoteWriter)
	if !ok {
		client.Close()
		return nil, nil, externalIMAPRemoteError("当前 IMAP 连接不支持写入")
	}
	return writer, func() { _ = client.Close() }, nil
}

// externalIMAPMoveOnServer 把邮件在远端从当前文件夹移到 target。target 必须
// 能映射到远端文件夹；映射不到（纯本地文件夹）就只做本地移动。
func (a *App) externalIMAPMoveOnServer(ctx context.Context, msg *MailMessage, targetFolderID, targetFolderName string) error {
	ctx = withExternalIMAPFolderSnapshotCache(ctx)
	mappings, err := a.externalIMAPMappingsForMessage(ctx, msg.ID)
	if err != nil {
		return err
	}
	if len(mappings) == 0 {
		return nil
	}
	source, err := a.externalIMAPPrimaryMapping(ctx, msg, mappings)
	if err != nil {
		return err
	}
	if source == nil {
		// 只剩旧 UID 空间的映射：旧 UID 在新空间里可能已经是另一封信，
		// 宁可报错让用户重试，也不能移错或假装移成功。
		return externalIMAPRemoteError("外部邮件同步状态已变化，请稍后重试")
	}
	target, ok := a.externalIMAPRemoteFolderForLocal(ctx, source.AccountID, targetFolderID, targetFolderName)
	if !ok {
		return nil
	}
	if sameExternalIMAPMailbox(target, source.RemoteFolder) {
		return nil
	}
	writer, closeFn, err := a.openExternalIMAPWriter(ctx, source.AccountID)
	if err != nil {
		return err
	}
	defer closeFn()
	newUID, uidValidity, hasNewUID, err := writer.MoveMessage(withExternalIMAPUIDValidity(ctx, source.UIDValidity), source.RemoteFolder, source.UID, target)
	if errors.Is(err, errExternalIMAPUIDChanged) {
		return externalIMAPRemoteError("外部邮件同步状态已变化，请稍后重试")
	}
	if err != nil {
		if isExternalIMAPRemoteMutationError(err) {
			return err
		}
		a.log.Warn("external imap remote move failed", "message", msg.ID, "from", source.RemoteFolder, "to", target, "error", err)
		return externalIMAPRemoteError("远端移动邮件失败，请稍后重试")
	}
	if !hasNewUID {
		newUID = 0
	} else if uidValidity == 0 {
		// 目标文件夹有独立的 UID 空间，不能沿用源文件夹的 UIDVALIDITY。
		uidValidity, err = a.externalIMAPFolderUIDValidity(ctx, source.AccountID, target)
		if err != nil {
			a.log.Warn("failed to resolve destination uid validity after move", "account", source.AccountID, "folder", target, "error", err)
		}
	}
	return a.persistExternalIMAPMove(ctx, msg.ID, *source, target, uidValidity, newUID)
}

// MOVE 等待期间同步任务可能已经改写源或目标。原地更新主键以保留最新的
// 已读与星标状态。目标冲突时由唯一约束拒绝写入，源映射仍可供同步核对。
func (a *App) persistExternalIMAPMove(ctx context.Context, localID string, source externalIMAPRemoteMapping, target string, validity, uid uint32) error {
	const match = ` WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=? AND local_message_id=?`
	var res sql.Result
	var err error
	if uid == 0 || validity == 0 {
		// 没有可靠 COPYUID 时只摘除本次移动的源，下一轮按 Message-ID 重新挂接。
		res, err = a.db.ExecContext(ctx, `DELETE FROM external_imap_messages`+match, source.AccountID, source.RemoteFolder, source.UIDValidity, source.UID, localID)
	} else {
		res, err = a.db.ExecContext(ctx, `UPDATE external_imap_messages SET remote_folder=?,uid_validity=?,uid=?,updated_at=?`+match,
			target, validity, uid, a.now().UTC().Format(time.RFC3339Nano), source.AccountID, source.RemoteFolder, source.UIDValidity, source.UID, localID)
	}
	if err == nil {
		var changed int64
		changed, err = res.RowsAffected()
		if err == nil && changed == 1 {
			return nil
		}
		if err == nil {
			err = sql.ErrNoRows
		}
	}
	a.log.Warn("failed to update external imap mapping after move", "message", localID, "account", source.AccountID, "folder", source.RemoteFolder, "uid", source.UID, "error", err)
	return externalIMAPRemoteError("远端移动已成功，但本地同步状态更新失败")
}

// 收集批次时文件夹可能已重建，不同代的 UID 不能合并到同一条命令。
type externalIMAPMutationGroup struct {
	accountID string
	folder    string
	validity  uint32
}

// externalIMAPMoveManyOnServer 是批量移动：同一账号、同一源文件夹的邮件用
// 一条连接、一条 MOVE 命令搞定，避免 200 封邮件开 200 次 IMAP。返回按消息
// ID 记的失败原因，成功的消息由调用方接着做本地移动。
func (a *App) externalIMAPMoveManyOnServer(ctx context.Context, messages []*MailMessage, targetFolderID, targetFolderName string) map[string]error {
	ctx = withExternalIMAPFolderSnapshotCache(ctx)
	failed := map[string]error{}
	type group struct {
		externalIMAPMutationGroup
		items []struct {
			msg     *MailMessage
			mapping externalIMAPRemoteMapping
		}
	}
	groups := map[externalIMAPMutationGroup]*group{}
	byID := a.externalIMAPBulkMappings(ctx, messages, failed)
	folders := externalIMAPSourceFolders{}
	for _, msg := range messages {
		if failed[msg.ID] != nil {
			continue
		}
		mappings := byID[msg.ID]
		if len(mappings) == 0 {
			// 调用方只在确认有外部映射时才把邮件交给这里；查不到映射说明
			// 同步状态刚变过，不能当成「纯本地邮件」让调用方继续做本地移动。
			failed[msg.ID] = errors.New("外部邮件同步状态已变化，请稍后重试")
			continue
		}
		primary, primaryErr := a.externalIMAPPrimaryMappingCached(ctx, msg, mappings, folders)
		if primaryErr != nil {
			failed[msg.ID] = primaryErr
			continue
		}
		if primary == nil {
			// 映射都在旧 UID 空间（UIDVALIDITY 刚变、重扫还没轮到这封）：
			// 不能拿旧 UID 去远端乱移，也不能让调用方以为远端已经移好。
			failed[msg.ID] = errors.New("外部邮件同步状态已变化，请稍后重试")
			continue
		}
		key := externalIMAPMutationGroup{primary.AccountID, primary.RemoteFolder, primary.UIDValidity}
		item, ok := groups[key]
		if !ok {
			item = &group{externalIMAPMutationGroup: key}
			groups[key] = item
		}
		item.items = append(item.items, struct {
			msg     *MailMessage
			mapping externalIMAPRemoteMapping
		}{msg: msg, mapping: *primary})
	}
	for _, item := range groups {
		target, ok := a.externalIMAPRemoteFolderForLocal(ctx, item.accountID, targetFolderID, targetFolderName)
		if !ok {
			for _, entry := range item.items {
				failed[entry.msg.ID] = errors.New("外部邮件同步状态已变化，请稍后重试")
			}
			continue
		}
		if sameExternalIMAPMailbox(target, item.folder) {
			// 远端已经在这个文件夹里：不需要发 MOVE，调用方仍可按目标
			// 文件夹做本地收尾。
			continue
		}
		writer, closeFn, err := a.openExternalIMAPWriter(ctx, item.accountID)
		if err != nil {
			for _, entry := range item.items {
				failed[entry.msg.ID] = err
			}
			continue
		}
		// COPYUID 的目标 UID 集按源 UID 升序与请求一一对应，go-imap 的
		// UIDSetNum 也会先排序再发 UID MOVE。调用方顺序来自 map 迭代/勾选，
		// 不能直接拿 newUIDs[i] 与 item.items[i] 对位：非升序时映射会挂到
		// 别人的新 UID 上，之后单删/单移就会操作到另一封信。先按源 UID 排序。
		sort.Slice(item.items, func(i, j int) bool {
			return item.items[i].mapping.UID < item.items[j].mapping.UID
		})
		uids := make([]uint32, 0, len(item.items))
		for _, entry := range item.items {
			uids = append(uids, entry.mapping.UID)
		}
		newUIDs, destValidity, err := writer.MoveMessages(withExternalIMAPUIDValidity(ctx, item.validity), item.folder, uids, target)
		closeFn()
		if errors.Is(err, errExternalIMAPUIDChanged) {
			err = externalIMAPRemoteError("外部邮件同步状态已变化，请稍后重试")
		}
		if err != nil {
			for _, entry := range item.items {
				failed[entry.msg.ID] = err
			}
			continue
		}
		if destValidity == 0 {
			// 不能拿源文件夹的 UIDVALIDITY 冒充目标：写错会让下一轮同步把整批
			// 映射判成过期，然后重复导入。先从文件夹快照里补一次。
			if resolved, resolveErr := a.externalIMAPFolderUIDValidity(ctx, item.accountID, target); resolveErr != nil {
				a.log.Warn("failed to resolve destination uid validity after move", "account", item.accountID, "folder", target, "error", resolveErr)
			} else {
				destValidity = resolved
			}
		}
		// 目标 UID 必须非零、严格递增且一一对应，否则整批都依赖后续同步重新挂接。
		valid := destValidity != 0 && len(newUIDs) == len(item.items)
		for i, uid := range newUIDs {
			if uid == 0 || i > 0 && uid <= newUIDs[i-1] {
				valid = false
				break
			}
		}
		if !valid {
			a.log.Warn("skipping external imap destination mapping after move: missing or inconsistent COPYUID", "account", item.accountID, "folder", target, "sent", len(item.items), "returned", len(newUIDs))
		}
		for i, entry := range item.items {
			var uid uint32
			if valid {
				uid = newUIDs[i]
			}
			if err := a.persistExternalIMAPMove(ctx, entry.msg.ID, entry.mapping, target, destValidity, uid); err != nil {
				failed[entry.msg.ID] = err
			}
		}
	}
	return failed
}

// externalIMAPDeleteMapping 选一封邮件该从哪个远端文件夹彻底删除。
// 当前在远端回收站里就从回收站删（Gmail 的「所有邮件」不含回收站里的邮件，
// 拿旧 UID 去 EXPUNGE 是空操作）；否则优先「所有邮件」，一次清干净。
// 返回 error 用于区分两种「没有可删映射」：纯本地邮件（没有映射行，什么都不用做）
// 与映射存在但全部过期/读不出来（远端确实有这封信，但 UID 空间变了，不能假装删成功）。
func (a *App) externalIMAPDeleteMapping(ctx context.Context, msg *MailMessage) (externalIMAPRemoteMapping, bool, error) {
	mappings, err := a.externalIMAPMappingsForMessage(ctx, msg.ID)
	if err != nil {
		a.log.Warn("failed to read external imap mappings for delete", "message", msg.ID, "error", err)
		return externalIMAPRemoteMapping{}, false, externalIMAPRemoteError("读取外部邮件同步状态失败，请稍后重试")
	}
	return a.chooseExternalIMAPDeleteMapping(ctx, msg, mappings, nil)
}

func (a *App) chooseExternalIMAPDeleteMapping(ctx context.Context, msg *MailMessage, mappings []externalIMAPRemoteMapping, folders externalIMAPSourceFolders) (externalIMAPRemoteMapping, bool, error) {
	if len(mappings) == 0 {
		return externalIMAPRemoteMapping{}, false, nil
	}
	// 必须保留旧映射供选主逻辑判断当前文件夹是否已重新编号。提前过滤
	// 会让过期的回收站映射消失，导致 EXPUNGE 误用其他文件夹的 UID。
	primary, err := a.externalIMAPPrimaryMappingCached(ctx, msg, mappings, folders)
	if err != nil {
		return externalIMAPRemoteMapping{}, false, err
	}
	if primary == nil {
		return externalIMAPRemoteMapping{}, false, externalIMAPRemoteError("远端文件夹的 UID 已重新编号，暂时无法定位服务器上的这封邮件，请等同步完成后再试")
	}
	chosen := *primary
	if trashRemote, ok := a.externalIMAPRemoteFolderForLocal(ctx, chosen.AccountID, "", "Trash"); !ok || !sameExternalIMAPMailbox(chosen.RemoteFolder, trashRemote) {
		for _, item := range mappings {
			if item.AccountID == chosen.AccountID && item.uidCurrent() && a.externalIMAPIsAllMailRemote(ctx, item.AccountID, item.RemoteFolder) {
				chosen = item
				break
			}
		}
	}
	return chosen, true, nil
}

// externalIMAPDeleteManyOnServer 批量彻底删除：同账号同远端文件夹一条连接、
// 一条 STORE + UID EXPUNGE。返回按消息 ID 记的失败原因。
func (a *App) externalIMAPDeleteManyOnServer(ctx context.Context, messages []*MailMessage) map[string]error {
	ctx = withExternalIMAPFolderSnapshotCache(ctx)
	failed := map[string]error{}
	type group struct {
		externalIMAPMutationGroup
		items []struct {
			msg     *MailMessage
			mapping externalIMAPRemoteMapping
		}
	}
	groups := map[externalIMAPMutationGroup]*group{}
	byID := a.externalIMAPBulkMappings(ctx, messages, failed)
	folders := externalIMAPSourceFolders{}
	for _, msg := range messages {
		if failed[msg.ID] != nil {
			continue
		}
		mapping, ok, mapErr := a.chooseExternalIMAPDeleteMapping(ctx, msg, byID[msg.ID], folders)
		if mapErr != nil {
			failed[msg.ID] = mapErr
			continue
		}
		if !ok {
			// 映射在两次查询之间消失：远端没有可操作的 UID，不能算删除成功。
			failed[msg.ID] = errors.New("外部邮件同步状态已变化，请稍后重试")
			continue
		}
		key := externalIMAPMutationGroup{mapping.AccountID, mapping.RemoteFolder, mapping.UIDValidity}
		item, exists := groups[key]
		if !exists {
			item = &group{externalIMAPMutationGroup: key}
			groups[key] = item
		}
		item.items = append(item.items, struct {
			msg     *MailMessage
			mapping externalIMAPRemoteMapping
		}{msg: msg, mapping: mapping})
	}
	for _, item := range groups {
		writer, closeFn, err := a.openExternalIMAPWriter(ctx, item.accountID)
		if err != nil {
			for _, entry := range item.items {
				failed[entry.msg.ID] = err
			}
			continue
		}
		uids := make([]uint32, 0, len(item.items))
		for _, entry := range item.items {
			uids = append(uids, entry.mapping.UID)
		}
		err = writer.DeleteMessages(withExternalIMAPUIDValidity(ctx, item.validity), item.folder, uids)
		closeFn()
		if errors.Is(err, errExternalIMAPUIDChanged) {
			err = externalIMAPRemoteError("外部邮件同步状态已变化，请稍后重试")
		}
		if err != nil {
			for _, entry := range item.items {
				failed[entry.msg.ID] = err
			}
		}
	}
	return failed
}

// externalIMAPDeleteOnServer 真正从远端删掉一封邮件。
func (a *App) externalIMAPDeleteOnServer(ctx context.Context, msg *MailMessage) error {
	ctx = withExternalIMAPFolderSnapshotCache(ctx)
	chosen, ok, err := a.externalIMAPDeleteMapping(ctx, msg)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	writer, closeFn, err := a.openExternalIMAPWriter(ctx, chosen.AccountID)
	if err != nil {
		return err
	}
	defer closeFn()
	if err := writer.DeleteMessage(withExternalIMAPUIDValidity(ctx, chosen.UIDValidity), chosen.RemoteFolder, chosen.UID); err != nil {
		if errors.Is(err, errExternalIMAPUIDChanged) {
			return externalIMAPRemoteError("外部邮件同步状态已变化，请稍后重试")
		}
		if isExternalIMAPRemoteMutationError(err) {
			return err
		}
		a.log.Warn("external imap remote delete failed", "message", msg.ID, "folder", chosen.RemoteFolder, "error", err)
		return externalIMAPRemoteError("远端删除邮件失败，请稍后重试")
	}
	return nil
}

// externalIMAPMirrorFolderIDForRole 找账号镜像出来的本地系统文件夹（垃圾邮件、
// 回收站等），删除时把本地邮件也放进同一处，外部视图才不会「删完消失」。
func (a *App) externalIMAPMirrorFolderIDForRole(ctx context.Context, accountID, role string) (string, bool) {
	if strings.TrimSpace(accountID) == "" {
		return "", false
	}
	remote, ok := a.externalIMAPRemoteFolderForLocal(ctx, accountID, "", role)
	if !ok {
		return "", false
	}
	var localID string
	if err := a.db.QueryRowContext(ctx, `SELECT local_folder_id FROM external_imap_folder_states WHERE account_id=? AND remote_folder=?`, accountID, remote).Scan(&localID); err != nil || strings.TrimSpace(localID) == "" {
		return "", false
	}
	return localID, true
}

func isExternalIMAPRemoteMutationError(err error) bool {
	var target *externalIMAPRemoteMutationError
	return errors.As(err, &target)
}

// externalIMAPReadFlagBatcher 是远端批量已读写入口。用窄接口而不是扩
// externalIMAPClient：测试里的假客户端不必全部实现，真实客户端如果哪天
// 换实现也能回退到逐封 SetRead。
type externalIMAPReadFlagBatcher interface {
	SetReadMany(ctx context.Context, folder string, uids []uint32, read bool) error
}

// externalIMAPReadSyncBudget 是网页请求里等待远端标志写入的上限。远端不可达
// 时本地结果照样保留（下一轮同步会按远端状态纠正），但请求不能被拨号拖死。
const externalIMAPReadSyncBudget = 6 * time.Second

// externalIMAPReadSyncHardBudget 是后台远端写入的硬上限：超过就放弃这次写入
// （本地状态已改完，下一轮同步会按远端纠正）。
const externalIMAPReadSyncHardBudget = 45 * time.Second

// externalIMAPStarFlagBatcher 是远端批量星标入口，与已读一样用窄接口，
// 测试假客户端不必全部实现。
type externalIMAPStarFlagBatcher interface {
	SetStarredMany(ctx context.Context, folder string, uids []uint32, starred bool) error
}

type externalIMAPFlagFolder struct {
	name     string
	validity uint32
}

type externalIMAPFlagTarget struct {
	uid     uint32
	localID string
}

type externalIMAPFlagTargets []externalIMAPFlagTarget

func (targets externalIMAPFlagTargets) uids() []uint32 {
	uids := make([]uint32, len(targets))
	for i, target := range targets {
		uids[i] = target.uid
	}
	return uids
}

// externalIMAPRemoteFlagTargets 把本地邮件 ID 翻成远端 (账号, 文件夹, UID)。
// 只收 storage_mode=local 的账号；requireReadSync=true 时额外要求该账号开了
// 「同步已读状态」——已读回写是批量噪声，要用户显式打开；星标是用户点一次
// 就写一次的操作，与移动/删除同级，不受这个开关限制。
// 只认当前 UID 空间里的映射：UIDVALIDITY 变更后残留的旧行 UID 在新空间里
// 可能是另一封信，STORE 会把别人标错。
func (a *App) externalIMAPRemoteFlagTargets(ctx context.Context, messageIDs []string, requireReadSync bool) map[string]map[externalIMAPFlagFolder]externalIMAPFlagTargets {
	targets := map[string]map[externalIMAPFlagFolder]externalIMAPFlagTargets{}
	for start := 0; start < len(messageIDs); start += 200 {
		end := min(start+200, len(messageIDs))
		chunk := messageIDs[start:end]
		marks := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+2)
		for i, id := range chunk {
			marks[i] = "?"
			args = append(args, id)
		}
		args = append(args, externalIMAPStorageLocal)
		query := `SELECT em.account_id,em.remote_folder,em.uid_validity,em.uid,em.local_message_id
			FROM external_imap_messages em JOIN external_imap_accounts a ON a.id=em.account_id
			LEFT JOIN external_imap_folder_states fs ON fs.account_id=em.account_id AND fs.remote_folder=em.remote_folder
			WHERE em.local_message_id IN (` + strings.Join(marks, ",") + `)
			  AND a.enabled=1 AND a.storage_mode=?`
		if requireReadSync {
			query += ` AND a.sync_read_state=1`
		}
		query += ` AND (fs.uid_validity IS NULL OR fs.uid_validity=0 OR fs.uid_validity=em.uid_validity)`
		rows, err := a.db.QueryContext(ctx, query, args...)
		if err != nil {
			a.log.Warn("failed to load external imap flag targets", "error", err)
			return nil
		}
		for rows.Next() {
			var accountID string
			var folder externalIMAPFlagFolder
			var target externalIMAPFlagTarget
			if err := rows.Scan(&accountID, &folder.name, &folder.validity, &target.uid, &target.localID); err != nil {
				a.log.Warn("failed to scan external imap flag target", "error", err)
				rows.Close()
				return nil
			}
			if targets[accountID] == nil {
				targets[accountID] = map[externalIMAPFlagFolder]externalIMAPFlagTargets{}
			}
			targets[accountID][folder] = append(targets[accountID][folder], target)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			a.log.Warn("failed to read external imap flag targets", "error", err)
			return nil
		}
	}
	return targets
}

// externalIMAPSyncReadStateOnServer 把本地已读/未读状态推到外部邮箱。只处理
// storage_mode=local 且 sync_read_state=1 的账号——remote 模式没有本地导入行，
// 由 handleExternalIMAPMarkRead 直接写远端。远端失败只记日志：本地状态已经
// 改完，不能让远端不可达把网页操作变成失败。
func (a *App) externalIMAPSyncReadStateOnServer(ctx context.Context, messageIDs []string, read bool) {
	a.externalIMAPSyncReadForAccount(ctx, messageIDs, read, "")
}

// 外部账号视图只回写当前账号的全部有效标签。超时或部分失败均不能声称已同步。
func (a *App) externalIMAPSyncReadForAccount(ctx context.Context, messageIDs []string, read bool, accountFilter string) bool {
	return a.syncExternalIMAPFlagWithBudget(ctx, messageIDs, "read", func(base context.Context, ids []string) bool {
		return a.syncExternalIMAPReadTargets(base, ids, read, accountFilter)
	})
}

// 超过请求等待时间只能报告尚未确认，后台仍可在硬上限内完成 STORE。
func (a *App) syncExternalIMAPFlagWithBudget(ctx context.Context, messageIDs []string, flag string, syncFlag func(context.Context, []string) bool) bool {
	ids := cleanMessageIDs(messageIDs)
	if len(ids) == 0 {
		return false
	}
	// 请求返回后远端写入还要继续（页面不需要等 IMAP），所以剥掉取消信号。
	// 但必须给这段后台工作自己的硬上限：WithoutCancel 连同 deadline 一起剥掉，
	// 远端卡住时每个请求都会留下一条永久挂着的拨号/登录。
	base, cancel := context.WithTimeout(context.WithoutCancel(ctx), externalIMAPReadSyncHardBudget)
	done := make(chan bool, 1)
	go func() {
		defer cancel()
		done <- syncFlag(base, ids)
	}()
	select {
	case synced := <-done:
		return synced
	case <-time.After(externalIMAPReadSyncBudget):
		a.log.Warn("external imap flag sync exceeded budget", "messages", len(ids), "flag", flag)
	case <-ctx.Done():
	}
	return false
}

func (a *App) externalIMAPSyncReadStateNow(ctx context.Context, messageIDs []string, read bool) {
	a.syncExternalIMAPReadTargets(ctx, messageIDs, read, "")
}

func (a *App) syncExternalIMAPReadTargets(ctx context.Context, messageIDs []string, read bool, accountFilter string) bool {
	targets := a.externalIMAPRemoteFlagTargets(ctx, messageIDs, true)
	synced := false
	failed := false
	for accountID, folders := range targets {
		if accountFilter != "" && accountID != accountFilter {
			continue
		}
		account, err := a.externalIMAPAccountByID(ctx, accountID)
		if err != nil {
			failed = true
			a.log.Warn("external imap read-state sync skipped account", "account", accountID, "error", err)
			continue
		}
		if !account.SyncReadState || account.StorageMode != externalIMAPStorageLocal {
			continue
		}
		client, err := a.externalIMAP.openExternalIMAPClient(ctx, account)
		if err != nil {
			failed = true
			a.log.Warn("external imap read-state sync connection failed", "account", accountID, "error", err)
			continue
		}
		for folder, batch := range folders {
			if err := setExternalIMAPReadState(withExternalIMAPUIDValidity(ctx, folder.validity), client, folder.name, batch.uids(), read); err != nil {
				failed = true
				a.log.Warn("failed to sync external imap read state", "account", accountID, "folder", folder.name, "messages", len(batch), "error", err)
				continue
			}
			if err := a.markExternalIMAPMappingsRead(ctx, accountID, folder.name, folder.validity, batch, read); err != nil {
				failed = true
				a.log.Warn("failed to save external imap read state", "account", accountID, "folder", folder.name, "error", err)
				continue
			}
			synced = true
		}
		_ = client.Close()
	}
	return synced && !failed
}

// externalIMAPSyncStarStateOnServer 把网页里的星标推到外部邮箱。与已读不同，
// 星标是用户显式动作（一次点一封或一批），不额外设开关；远端没有 \Flagged 的
// 服务端会原样返回错误，只记日志，本地星标仍然保留。
func (a *App) externalIMAPSyncStarStateOnServer(ctx context.Context, messageIDs []string, starred bool) {
	a.externalIMAPSyncStarForAccount(ctx, messageIDs, starred, "")
}

func (a *App) externalIMAPSyncStarForAccount(ctx context.Context, messageIDs []string, starred bool, accountFilter string) bool {
	return a.syncExternalIMAPFlagWithBudget(ctx, messageIDs, "starred", func(base context.Context, ids []string) bool {
		return a.externalIMAPSyncStarStateNow(base, ids, starred, accountFilter)
	})
}

func (a *App) externalIMAPSyncStarStateNow(ctx context.Context, messageIDs []string, starred bool, accountFilter string) bool {
	synced, failed := false, false
	targets := a.externalIMAPRemoteFlagTargets(ctx, messageIDs, false)
	for accountID, folders := range targets {
		if accountFilter != "" && accountID != accountFilter {
			continue
		}
		account, err := a.externalIMAPAccountByID(ctx, accountID)
		if err != nil {
			failed = true
			a.log.Warn("external imap star sync skipped account", "account", accountID, "error", err)
			continue
		}
		if account.StorageMode != externalIMAPStorageLocal {
			failed = true
			continue
		}
		client, err := a.externalIMAP.openExternalIMAPClient(ctx, account)
		if err != nil {
			failed = true
			a.log.Warn("external imap star sync connection failed", "account", accountID, "error", err)
			continue
		}
		for folder, batch := range folders {
			if err := setExternalIMAPStarState(withExternalIMAPUIDValidity(ctx, folder.validity), client, folder.name, batch.uids(), starred); err != nil {
				failed = true
				a.log.Warn("failed to sync external imap star state", "account", accountID, "folder", folder.name, "messages", len(batch), "error", err)
				continue
			}
			if err := a.markExternalIMAPMappingsStarred(ctx, accountID, folder.name, folder.validity, batch, starred); err != nil {
				failed = true
				a.log.Warn("failed to save external imap star state", "account", accountID, "folder", folder.name, "error", err)
				continue
			}
			synced = true
		}
		_ = client.Close()
	}
	return synced && !failed
}

// cleanMessageIDs 去空去重，保持入参顺序。
func cleanMessageIDs(messageIDs []string) []string {
	ids := make([]string, 0, len(messageIDs))
	seen := map[string]bool{}
	for _, id := range messageIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

// setExternalIMAPReadState 在一个远端文件夹里批量设置已读状态，优先一条
// STORE 命令；客户端不支持批量时退回逐封。
func setExternalIMAPReadState(ctx context.Context, client externalIMAPClient, folder string, uids []uint32, read bool) error {
	if len(uids) == 0 {
		return nil
	}
	if batcher, ok := client.(externalIMAPReadFlagBatcher); ok {
		return batcher.SetReadMany(ctx, folder, uids, read)
	}
	for _, uid := range uids {
		if err := client.SetRead(ctx, folder, uid, read); err != nil {
			return err
		}
	}
	return nil
}

// setExternalIMAPStarState 同上，作用于 \Flagged。客户端没有批量星标入口时
// 直接报错跳过：逐封 STORE 的代价通常是整轮重连，不值得在这里做。
func setExternalIMAPStarState(ctx context.Context, client externalIMAPClient, folder string, uids []uint32, starred bool) error {
	if len(uids) == 0 {
		return nil
	}
	batcher, ok := client.(externalIMAPStarFlagBatcher)
	if !ok {
		return errExternalIMAPStarUnsupported
	}
	return batcher.SetStarredMany(ctx, folder, uids, starred)
}

var errExternalIMAPStarUnsupported = errors.New("external imap client has no star flag writer")

// 远端写入成功后只更新该代 UID 的映射，即使 STORE 期间已发生重建。
func (a *App) markExternalIMAPMappingsRead(ctx context.Context, accountID, folder string, validity uint32, targets externalIMAPFlagTargets, read bool) error {
	return a.markExternalIMAPMappingFlags(ctx, accountID, folder, validity, targets, "is_read", read)
}

func (a *App) markExternalIMAPMappingsStarred(ctx context.Context, accountID, folder string, validity uint32, targets externalIMAPFlagTargets, starred bool) error {
	return a.markExternalIMAPMappingFlags(ctx, accountID, folder, validity, targets, "is_starred", starred)
}

func (a *App) markExternalIMAPMappingFlags(ctx context.Context, accountID, folder string, validity uint32, targets externalIMAPFlagTargets, column string, value bool) error {
	if len(targets) == 0 {
		return nil
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	guard := externalIMAPGenerationArgs(ctx, accountID, folder, validity)
	for chunk := range slices.Chunk(targets, 200) {
		// 等待 STORE 或本地锁期间 UID 可能被重新挂接。两个独立的 IN 无法识别同批内交换。
		pairs := strings.Repeat("(?,?),", len(chunk)-1) + "(?,?)"
		where := " WHERE account_id=? AND remote_folder=? AND uid_validity=? AND (uid,local_message_id) IN (" + pairs + ") AND " + externalIMAPGenerationGuard
		args := make([]any, 0, 5+2*len(chunk)+len(guard))
		args = append(args, boolInt(value), now, accountID, folder, validity)
		for _, target := range chunk {
			args = append(args, target.uid, target.localID)
		}
		args = append(args, guard...)
		res, err := a.db.ExecContext(ctx, "UPDATE external_imap_messages SET "+column+"=?,updated_at=?"+where, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != int64(len(chunk)) && a.config().DBDriver == databaseDriverMySQL {
			// MySQL 默认只统计变化行。相同值重写时复查实际命中的映射。
			if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM external_imap_messages"+where+" AND "+column+"=?", append(args[2:], boolInt(value))...).Scan(&n); err != nil {
				return err
			}
		}
		if n != int64(len(chunk)) {
			return errExternalIMAPUIDChanged
		}
	}
	return nil
}
