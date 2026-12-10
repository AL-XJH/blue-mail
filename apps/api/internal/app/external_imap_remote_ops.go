package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// 外部邮箱的「本地操作」以前只改本地库，远端原封不动：在网页面板里把邮件
// 移进垃圾邮件/回收站，Gmail、Outlook、QQ 那边看不到任何变化。这里补齐远端
// 写入，语义跟主流客户端一致：
//   - 移动 = 远端 MOVE（服务端不支持时 go-imap 自动降级 COPY+STORE+EXPUNGE）
//   - 删除第一下 = 远端移到回收站
//   - 在回收站里再删 = 远端加 \Deleted 并 EXPUNGE，真正删掉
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
	rows, err := a.db.QueryContext(ctx, `SELECT account_id,remote_folder,uid_validity,uid,message_id,is_read,is_starred FROM external_imap_messages WHERE local_message_id=?`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []externalIMAPRemoteMapping{}
	for rows.Next() {
		var item externalIMAPRemoteMapping
		var read, starred int
		if err := rows.Scan(&item.AccountID, &item.RemoteFolder, &item.UIDValidity, &item.UID, &item.MessageID, &read, &starred); err != nil {
			return nil, err
		}
		item.IsRead = intBool(read)
		item.IsStarred = intBool(starred)
		items = append(items, item)
	}
	return items, rows.Err()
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
			for _, folder := range folders {
				if strings.EqualFold(folder.Name, candidate) {
					return folder.Name, true
				}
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

// externalIMAPMappingUIDCurrent 判断一条映射是否仍属于该文件夹当前的 UID 空间。
// 文件夹状态缺失、UIDVALIDITY 未知（0）或映射本身没记录（0，老数据）时按可用
// 处理——无法证明它过期，就保持旧行为。
func (a *App) externalIMAPMappingUIDCurrent(ctx context.Context, mapping externalIMAPRemoteMapping) bool {
	if mapping.UIDValidity == 0 {
		return true
	}
	current, err := a.externalIMAPFolderUIDValidity(ctx, mapping.AccountID, mapping.RemoteFolder)
	if err != nil {
		// 读不出当前 UIDVALIDITY 时无法证明映射过期，保持旧行为（按可用处理），
		// 但必须留痕：否则「UID 空间判断失效」会静默成「一切正常」。
		a.log.Warn("failed to read external imap uid validity; treating mapping as current", "account", mapping.AccountID, "folder", mapping.RemoteFolder, "error", err)
		return true
	}
	return current == 0 || mapping.UIDValidity == current
}

// externalIMAPIsAllMailRemote 判断某个远端文件夹名是不是该账号的「所有邮件」。
// 只比中文名 `[Gmail]/所有邮件` 会漏掉英文界面的 `[Gmail]/All Mail`（以及其它
// 本地化名），导致主映射/彻底删除选中 INBOX、把 All Mail 副本留在服务器。
// 优先按文件夹快照里的 role=\All 判定，名称判定只作兜底。
func (a *App) externalIMAPIsAllMailRemote(ctx context.Context, accountID, remoteFolder string) bool {
	if strings.TrimSpace(remoteFolder) == "" {
		return false
	}
	if folders, _, ok := a.externalIMAPFolderSnapshot(ctx, accountID); ok {
		for _, folder := range folders {
			if strings.EqualFold(folder.Name, remoteFolder) {
				return externalIMAPFolderIsAllMail(folder)
			}
		}
	}
	return externalIMAPFolderIsAllMail(externalIMAPRemoteFolder{Name: remoteFolder})
}

// externalIMAPPrimaryMapping 选一封邮件的主映射。Gmail 一封邮件会同时挂在
// INBOX 和「所有邮件」下，移动要挑跟当前本地文件夹对应的那条，否则从「所有
// 邮件」里 MOVE 等于把整封信从所有位置删掉。只返回仍属于当前 UID 空间的映射：
// UIDVALIDITY 变更后残留的旧行不能拿来对远端操作。
func (a *App) externalIMAPPrimaryMapping(ctx context.Context, msg *MailMessage, mappings []externalIMAPRemoteMapping) (*externalIMAPRemoteMapping, error) {
	if len(mappings) == 0 {
		return nil, nil
	}
	if msg != nil && strings.TrimSpace(msg.FolderID) != "" {
		var remote string
		err := a.db.QueryRowContext(ctx, `SELECT remote_folder FROM external_imap_folder_states WHERE local_folder_id=? AND account_id=? LIMIT 1`, msg.FolderID, mappings[0].AccountID).Scan(&remote)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			// 读不出当前文件夹的远端对应关系时不能继续猜：否则可能从「所有邮件」
			// 里 MOVE，等于把邮件从所有位置删掉。返回错误让调用方重试。
			a.log.Warn("failed to resolve current external imap folder for message", "message", msg.ID, "account", mappings[0].AccountID, "folder", msg.FolderID, "error", err)
			return nil, externalIMAPRemoteError("读取外部文件夹同步状态失败，请稍后重试")
		}
		if err == nil && strings.TrimSpace(remote) != "" {
			for i := range mappings {
				if strings.EqualFold(mappings[i].RemoteFolder, remote) && a.externalIMAPMappingUIDCurrent(ctx, mappings[i]) {
					return &mappings[i], nil
				}
			}
			// 当前文件夹只剩旧 UID 空间的映射：宁可不做远端操作，也不能拿
			// 旧 UID 去新空间里删/移另一封信。
			for i := range mappings {
				if strings.EqualFold(mappings[i].RemoteFolder, remote) {
					return nil, nil
				}
			}
		}
	}
	for i := range mappings {
		if a.externalIMAPIsAllMailRemote(ctx, mappings[i].AccountID, mappings[i].RemoteFolder) {
			continue
		}
		if a.externalIMAPMappingUIDCurrent(ctx, mappings[i]) {
			return &mappings[i], nil
		}
	}
	for i := range mappings {
		if a.externalIMAPMappingUIDCurrent(ctx, mappings[i]) {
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
	if strings.EqualFold(target, source.RemoteFolder) {
		return nil
	}
	writer, closeFn, err := a.openExternalIMAPWriter(ctx, source.AccountID)
	if err != nil {
		return err
	}
	defer closeFn()
	newUID, uidValidity, hasNewUID, err := writer.MoveMessage(ctx, source.RemoteFolder, source.UID, target)
	if err != nil {
		a.log.Warn("external imap remote move failed", "message", msg.ID, "from", source.RemoteFolder, "to", target, "error", err)
		return externalIMAPRemoteError("远端移动邮件失败，请稍后重试")
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	// 远端 UID 变了，本地映射得跟着走；服务端没回 COPYUID（没有 UIDPLUS）时
	// 就摘掉映射，让下一轮同步按 Message-ID 去重后重新挂上。
	if _, execErr := a.db.ExecContext(ctx, `DELETE FROM external_imap_messages WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=?`,
		source.AccountID, source.RemoteFolder, source.UIDValidity, source.UID); execErr != nil {
		a.log.Warn("failed to delete external imap source mapping after move", "message", msg.ID, "account", source.AccountID, "folder", source.RemoteFolder, "uid", source.UID, "error", execErr)
		return externalIMAPRemoteError("远端移动已成功，但本地同步状态更新失败")
	}
	if hasNewUID {
		if uidValidity == 0 {
			// 不能拿源文件夹的 UIDVALIDITY 冒充目标：写错会让下一轮同步把这条
			// 映射判成过期，然后重复导入。先从文件夹快照里补一次。
			if resolved, resolveErr := a.externalIMAPFolderUIDValidity(ctx, source.AccountID, target); resolveErr != nil {
				a.log.Warn("failed to resolve destination uid validity after move", "account", source.AccountID, "folder", target, "error", resolveErr)
			} else {
				uidValidity = resolved
			}
		}
		if uidValidity == 0 {
			a.log.Warn("skipping external imap mapping rewrite after move: destination uid validity unknown", "account", source.AccountID, "folder", target)
			return nil
		}
		if _, execErr := a.db.ExecContext(ctx, `INSERT OR REPLACE INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,is_starred,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			source.AccountID, target, uidValidity, newUID, source.MessageID, msg.ID, boolInt(source.IsRead), boolInt(source.IsStarred), now, now); execErr != nil {
			a.log.Warn("failed to insert external imap destination mapping after move", "message", msg.ID, "account", source.AccountID, "folder", target, "uid", newUID, "error", execErr)
			return externalIMAPRemoteError("远端移动已成功，但本地同步状态更新失败")
		}
	}
	return nil
}

// externalIMAPMoveManyOnServer 是批量移动：同一账号、同一源文件夹的邮件用
// 一条连接、一条 MOVE 命令搞定，避免 200 封邮件开 200 次 IMAP。返回按消息
// ID 记的失败原因，成功的消息由调用方接着做本地移动。
func (a *App) externalIMAPMoveManyOnServer(ctx context.Context, messages []*MailMessage, targetFolderID, targetFolderName string) map[string]error {
	ctx = withExternalIMAPFolderSnapshotCache(ctx)
	failed := map[string]error{}
	type group struct {
		accountID string
		source    string
		items     []struct {
			msg     *MailMessage
			mapping externalIMAPRemoteMapping
		}
	}
	groups := map[string]*group{}
	for _, msg := range messages {
		mappings, err := a.externalIMAPMappingsForMessage(ctx, msg.ID)
		if err != nil {
			// 读映射失败不等于「这封是纯本地邮件」：静默跳过会让调用方以为
			// 远端已移好、照常做本地移动，UI 报成功而服务器上原地不动。
			a.log.Warn("failed to read external imap mappings for bulk move", "message", msg.ID, "error", err)
			failed[msg.ID] = externalIMAPRemoteError("读取外部邮件同步状态失败，请稍后重试")
			continue
		}
		if len(mappings) == 0 {
			// 调用方只在确认有外部映射时才把邮件交给这里；查不到映射说明
			// 同步状态刚变过，不能当成「纯本地邮件」让调用方继续做本地移动。
			failed[msg.ID] = errors.New("外部邮件同步状态已变化，请稍后重试")
			continue
		}
		primary, primaryErr := a.externalIMAPPrimaryMapping(ctx, msg, mappings)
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
		key := primary.AccountID + "\x00" + primary.RemoteFolder
		item, ok := groups[key]
		if !ok {
			item = &group{accountID: primary.AccountID, source: primary.RemoteFolder}
			groups[key] = item
		}
		item.items = append(item.items, struct {
			msg     *MailMessage
			mapping externalIMAPRemoteMapping
		}{msg: msg, mapping: *primary})
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	for _, item := range groups {
		target, ok := a.externalIMAPRemoteFolderForLocal(ctx, item.accountID, targetFolderID, targetFolderName)
		if !ok {
			for _, entry := range item.items {
				failed[entry.msg.ID] = errors.New("外部邮件同步状态已变化，请稍后重试")
			}
			continue
		}
		if strings.EqualFold(target, item.source) {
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
		newUIDs, destValidity, err := writer.MoveMessages(ctx, item.source, uids, target)
		closeFn()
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
		for _, entry := range item.items {
			if _, execErr := a.db.ExecContext(ctx, `DELETE FROM external_imap_messages WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=?`,
				entry.mapping.AccountID, item.source, entry.mapping.UIDValidity, entry.mapping.UID); execErr != nil {
				a.log.Warn("failed to delete external imap source mapping after batch move", "message", entry.msg.ID, "account", entry.mapping.AccountID, "folder", item.source, "uid", entry.mapping.UID, "error", execErr)
				failed[entry.msg.ID] = externalIMAPRemoteError("远端移动已成功，但本地同步状态更新失败")
			}
		}
		switch {
		case destValidity == 0:
			a.log.Warn("skipping external imap mapping rewrite after move: destination uid validity unknown", "account", item.accountID, "folder", target)
		case len(newUIDs) != len(item.items):
			a.log.Warn("skipping external imap mapping rewrite after move: COPYUID returned a different count", "account", item.accountID, "folder", target, "sent", len(item.items), "returned", len(newUIDs))
		case !sort.SliceIsSorted(newUIDs, func(i, j int) bool { return newUIDs[i] < newUIDs[j] }):
			// RFC 4315 要求 COPYUID 目标 UID 按源 UID 升序返回；顺序不可信时
			// 按下标对位会把映射挂到别人的新 UID 上，宁可不写。
			a.log.Warn("skipping external imap mapping rewrite after move: COPYUID order not ascending", "account", item.accountID, "folder", target)
		default:
			for i, entry := range item.items {
				if failed[entry.msg.ID] != nil {
					continue
				}
				if _, execErr := a.db.ExecContext(ctx, `INSERT OR REPLACE INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,local_message_id,is_read,is_starred,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
					entry.mapping.AccountID, target, destValidity, newUIDs[i], entry.mapping.MessageID, entry.msg.ID, boolInt(entry.mapping.IsRead), boolInt(entry.mapping.IsStarred), now, now); execErr != nil {
					a.log.Warn("failed to insert external imap destination mapping after batch move", "message", entry.msg.ID, "account", entry.mapping.AccountID, "folder", target, "uid", newUIDs[i], "error", execErr)
					failed[entry.msg.ID] = externalIMAPRemoteError("远端移动已成功，但本地同步状态更新失败")
				}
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
	if len(mappings) == 0 {
		return externalIMAPRemoteMapping{}, false, nil
	}
	// 旧 UIDVALIDITY 的映射行不能用来 EXPUNGE：UID 在新空间里可能已经是
	// 另一封信。没有可用映射就报错让上层回滚，别静默只删本地。
	usable := make([]externalIMAPRemoteMapping, 0, len(mappings))
	for _, item := range mappings {
		if a.externalIMAPMappingUIDCurrent(ctx, item) {
			usable = append(usable, item)
		}
	}
	if len(usable) == 0 {
		return externalIMAPRemoteMapping{}, false, externalIMAPRemoteError("远端文件夹的 UID 已重新编号，暂时无法定位服务器上的这封邮件，请等同步完成后再试")
	}
	primary, err := a.externalIMAPPrimaryMapping(ctx, msg, usable)
	if err != nil {
		return externalIMAPRemoteMapping{}, false, err
	}
	chosen := usable[0]
	if primary != nil {
		chosen = *primary
	}
	if trashRemote, ok := a.externalIMAPRemoteFolderForLocal(ctx, chosen.AccountID, "", "Trash"); !ok || !strings.EqualFold(chosen.RemoteFolder, trashRemote) {
		for _, item := range usable {
			if a.externalIMAPIsAllMailRemote(ctx, item.AccountID, item.RemoteFolder) {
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
		accountID string
		folder    string
		items     []struct {
			msg     *MailMessage
			mapping externalIMAPRemoteMapping
		}
	}
	groups := map[string]*group{}
	for _, msg := range messages {
		mapping, ok, mapErr := a.externalIMAPDeleteMapping(ctx, msg)
		if mapErr != nil {
			failed[msg.ID] = mapErr
			continue
		}
		if !ok {
			// 映射在两次查询之间消失：远端没有可操作的 UID，不能算删除成功。
			failed[msg.ID] = errors.New("外部邮件同步状态已变化，请稍后重试")
			continue
		}
		key := mapping.AccountID + "\x00" + mapping.RemoteFolder
		item, exists := groups[key]
		if !exists {
			item = &group{accountID: mapping.AccountID, folder: mapping.RemoteFolder}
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
		err = writer.DeleteMessages(ctx, item.folder, uids)
		closeFn()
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
	if err := writer.DeleteMessage(ctx, chosen.RemoteFolder, chosen.UID); err != nil {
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

// externalIMAPFlaggedFetcher 返回该文件夹里带 \Flagged 的 UID，供星标回写用。
type externalIMAPFlaggedFetcher interface {
	FetchFlaggedUIDs(ctx context.Context, folder string) (map[uint32]bool, error)
}

// externalIMAPRemoteFlagTargets 把本地邮件 ID 翻成远端 (账号, 文件夹, UID)。
// 只收 storage_mode=local 的账号；requireReadSync=true 时额外要求该账号开了
// 「同步已读状态」——已读回写是批量噪声，要用户显式打开；星标是用户点一次
// 就写一次的操作，与移动/删除同级，不受这个开关限制。
// 只认当前 UID 空间里的映射：UIDVALIDITY 变更后残留的旧行 UID 在新空间里
// 可能是另一封信，STORE 会把别人标错。
func (a *App) externalIMAPRemoteFlagTargets(ctx context.Context, messageIDs []string, requireReadSync bool) map[string]map[string][]uint32 {
	targets := map[string]map[string][]uint32{}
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
		query := `SELECT em.account_id,em.remote_folder,em.uid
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
			return targets
		}
		for rows.Next() {
			var accountID, folder string
			var uid uint32
			if err := rows.Scan(&accountID, &folder, &uid); err != nil {
				a.log.Warn("failed to scan external imap flag target", "error", err)
				rows.Close()
				return targets
			}
			if targets[accountID] == nil {
				targets[accountID] = map[string][]uint32{}
			}
			targets[accountID][folder] = append(targets[accountID][folder], uid)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			a.log.Warn("failed to read external imap flag targets", "error", err)
			return targets
		}
	}
	return targets
}

// externalIMAPSyncReadStateOnServer 把本地已读/未读状态推到外部邮箱。只处理
// storage_mode=local 且 sync_read_state=1 的账号——remote 模式没有本地导入行，
// 由 handleExternalIMAPMarkRead 直接写远端。远端失败只记日志：本地状态已经
// 改完，不能让远端不可达把网页操作变成失败。
func (a *App) externalIMAPSyncReadStateOnServer(ctx context.Context, messageIDs []string, read bool) {
	ids := cleanMessageIDs(messageIDs)
	if len(ids) == 0 {
		return
	}
	// 请求返回后远端写入还要继续（页面不需要等 IMAP），所以剥掉取消信号。
	// 但必须给这段后台工作自己的硬上限：WithoutCancel 连同 deadline 一起剥掉，
	// 远端卡住时每个请求都会留下一条永久挂着的拨号/登录。
	base, cancel := context.WithTimeout(context.WithoutCancel(ctx), externalIMAPReadSyncHardBudget)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		a.externalIMAPSyncReadStateNow(base, ids, read)
	}()
	select {
	case <-done:
	case <-time.After(externalIMAPReadSyncBudget):
		a.log.Warn("external imap read state sync exceeded budget", "messages", len(ids), "read", read)
	case <-ctx.Done():
	}
}

func (a *App) externalIMAPSyncReadStateNow(ctx context.Context, messageIDs []string, read bool) {
	targets := a.externalIMAPRemoteFlagTargets(ctx, messageIDs, true)
	for accountID, folders := range targets {
		account, err := a.externalIMAPAccountByID(ctx, accountID)
		if err != nil {
			a.log.Warn("external imap read-state sync skipped account", "account", accountID, "error", err)
			continue
		}
		client, err := a.externalIMAP.openExternalIMAPClient(ctx, account)
		if err != nil {
			a.log.Warn("external imap read-state sync connection failed", "account", accountID, "error", err)
			continue
		}
		for folder, uids := range folders {
			if err := setExternalIMAPReadState(ctx, client, folder, uids, read); err != nil {
				a.log.Warn("failed to sync external imap read state", "account", accountID, "folder", folder, "messages", len(uids), "error", err)
				continue
			}
			a.markExternalIMAPMappingsRead(ctx, accountID, folder, uids, read)
		}
		_ = client.Close()
	}
}

// externalIMAPSyncStarStateOnServer 把网页里的星标推到外部邮箱。与已读不同，
// 星标是用户显式动作（一次点一封或一批），不额外设开关；远端没有 \Flagged 的
// 服务端会原样返回错误，只记日志，本地星标仍然保留。
func (a *App) externalIMAPSyncStarStateOnServer(ctx context.Context, messageIDs []string, starred bool) {
	ids := cleanMessageIDs(messageIDs)
	if len(ids) == 0 {
		return
	}
	base, cancel := context.WithTimeout(context.WithoutCancel(ctx), externalIMAPReadSyncHardBudget)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		a.externalIMAPSyncStarStateNow(base, ids, starred)
	}()
	select {
	case <-done:
	case <-time.After(externalIMAPReadSyncBudget):
		a.log.Warn("external imap star state sync exceeded budget", "messages", len(ids), "starred", starred)
	case <-ctx.Done():
	}
}

func (a *App) externalIMAPSyncStarStateNow(ctx context.Context, messageIDs []string, starred bool) {
	targets := a.externalIMAPRemoteFlagTargets(ctx, messageIDs, false)
	for accountID, folders := range targets {
		account, err := a.externalIMAPAccountByID(ctx, accountID)
		if err != nil {
			a.log.Warn("external imap star sync skipped account", "account", accountID, "error", err)
			continue
		}
		client, err := a.externalIMAP.openExternalIMAPClient(ctx, account)
		if err != nil {
			a.log.Warn("external imap star sync connection failed", "account", accountID, "error", err)
			continue
		}
		for folder, uids := range folders {
			if err := setExternalIMAPStarState(ctx, client, folder, uids, starred); err != nil {
				a.log.Warn("failed to sync external imap star state", "account", accountID, "folder", folder, "messages", len(uids), "error", err)
				continue
			}
			a.markExternalIMAPMappingsStarred(ctx, accountID, folder, uids, starred)
		}
		_ = client.Close()
	}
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

// markExternalIMAPMappingsRead 在远端写入成功后把映射表的 is_read 一起更新。
// 这一列表示「上次已知的远端状态」，下一轮同步用它判断本地是否有未推送的
// 已读改动。
func (a *App) markExternalIMAPMappingsRead(ctx context.Context, accountID, folder string, uids []uint32, read bool) {
	if len(uids) == 0 {
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	for start := 0; start < len(uids); start += 200 {
		end := min(start+200, len(uids))
		chunk := uids[start:end]
		marks := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+4)
		args = append(args, boolInt(read), now, accountID, folder)
		for i, uid := range chunk {
			marks[i] = "?"
			args = append(args, uid)
		}
		if _, err := a.db.ExecContext(ctx, `UPDATE external_imap_messages SET is_read=?,updated_at=?
			WHERE account_id=? AND remote_folder=? AND uid IN (`+strings.Join(marks, ",")+`)`, args...); err != nil {
			a.log.Warn("failed to update external imap mapping read state", "account", accountID, "folder", folder, "error", err)
			return
		}
	}
}

// markExternalIMAPMappingsStarred 同 markExternalIMAPMappingsRead，记的是
// 上次已知的远端 \Flagged。
func (a *App) markExternalIMAPMappingsStarred(ctx context.Context, accountID, folder string, uids []uint32, starred bool) {
	if len(uids) == 0 {
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	for start := 0; start < len(uids); start += 200 {
		end := min(start+200, len(uids))
		chunk := uids[start:end]
		marks := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+4)
		args = append(args, boolInt(starred), now, accountID, folder)
		for i, uid := range chunk {
			marks[i] = "?"
			args = append(args, uid)
		}
		if _, err := a.db.ExecContext(ctx, `UPDATE external_imap_messages SET is_starred=?,updated_at=?
			WHERE account_id=? AND remote_folder=? AND uid IN (`+strings.Join(marks, ",")+`)`, args...); err != nil {
			a.log.Warn("failed to update external imap mapping star state", "account", accountID, "folder", folder, "error", err)
			return
		}
	}
}
