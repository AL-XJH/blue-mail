package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// externalIMAPFolderStateRow 是 external_imap_folder_states 里的一行。
type externalIMAPFolderStateRow struct {
	RemoteFolder      string
	LocalFolderID     string
	UIDValidity       uint32
	LastUID           uint32
	RescanUIDValidity uint32
	UpdatedAt         string
}

const externalIMAPDetachedFolderSuffix = "（远端已删除）"

type externalIMAPRowQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// externalIMAPDetachedFolderCandidate 找一个不会撞 UNIQUE(mailbox_id,name) 的
// 「远端已删除」后缀名。放在同一事务里查询和改名，才能让状态行的删除与镜像
// 文件夹的改名一起成功或一起回滚。
func externalIMAPDetachedFolderCandidate(ctx context.Context, q externalIMAPRowQueryer, mailboxID, folderID, name string) (string, bool, error) {
	base := strings.TrimSpace(name)
	if base == "" || folderID == "" || strings.HasSuffix(base, externalIMAPDetachedFolderSuffix) {
		return "", true, nil
	}
	for attempt := 1; ; attempt++ {
		var candidate string
		switch {
		case attempt == 1:
			candidate = base + externalIMAPDetachedFolderSuffix
		case attempt <= 20:
			candidate = fmt.Sprintf("%s%s %d", base, externalIMAPDetachedFolderSuffix, attempt)
		case attempt == 21:
			candidate = fmt.Sprintf("%s%s %s", base, externalIMAPDetachedFolderSuffix, folderID)
		default:
			return "", false, errors.New("no free detached folder name")
		}
		var clash string
		err := q.QueryRowContext(ctx, `SELECT id FROM folders WHERE mailbox_id=? AND name=? AND id<>?`, mailboxID, candidate, folderID).Scan(&clash)
		if errors.Is(err, sql.ErrNoRows) {
			return candidate, false, nil
		}
		if err != nil {
			return "", false, err
		}
	}
}

// 只有旧目录消失且 LIST/STATUS 缺版本时才提前 SELECT。网络操作在对账锁外，
// 补查后重新读取本地状态，避免持锁等待远端或按过期游标清理映射。
func (a *App) listExternalIMAPSyncFolders(ctx context.Context, account externalIMAPAccountRecord, client externalIMAPClient) ([]externalIMAPRemoteFolder, error) {
	folders, err := client.ListFolders(ctx)
	if err != nil {
		return nil, err
	}
	deferred, err := a.reconcileExternalIMAPFolders(ctx, account, folders)
	if err != nil {
		return nil, err
	}
	if remote, ok := client.(*goExternalIMAPClient); ok && len(deferred) > 0 {
		resolved := false
		for i, folder := range folders {
			if folder.UIDValidity != 0 {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if selected, err := remote.selectUIDFolder(ctx, folder.Name); err == nil && selected.UIDValidity != 0 {
				folders[i].UIDValidity = selected.UIDValidity
				resolved = true
			}
		}
		if resolved {
			deferred, err = a.reconcileExternalIMAPFolders(ctx, account, folders)
			if err != nil {
				return nil, err
			}
		}
	}
	if len(deferred) == 0 {
		a.saveExternalIMAPFolderSnapshot(ctx, account.ID, folders)
	} else {
		for i := range folders {
			folders[i].deferSync = deferred[folders[i].Name]
		}
	}
	return folders, nil
}

// reconcileExternalIMAPFolders 收敛「远端文件夹改名 / 删除」留下的陈旧状态。
// 快照不完整时不改库，返回不能提前创建或覆盖镜像的远端目录名。
//
// 同步以前只按 remote_folder 名字找状态行，于是：
//   - 远端改名：旧状态行永远留着、旧镜像文件夹冻结不再同步，新名字又被当成新文件夹
//     建一个空镜像，两边的邮件看起来都缺一半；
//   - 远端删除：状态行和映射都还在，之后对这封邮件做移动 / 删除 / 标已读一律打向
//     一个已经不存在的文件夹，每次都报错，而且永远好不了。
//
// UIDVALIDITY 只标识单个文件夹内的 UID 代次。不同文件夹可以具有相同的
// UIDVALIDITY 和 UID，不能据此用消失的文件夹覆盖仍在同步的镜像。
func (a *App) reconcileExternalIMAPFolders(ctx context.Context, account externalIMAPAccountRecord, folders []externalIMAPRemoteFolder) (map[string]bool, error) {
	// 空 LIST 不可能是「用户把文件夹全删了」，多半是服务器返回空（Gmail 在并发
	// 会话里偶发）。照它删状态会把几千封邮件的映射一起清掉，宁可这一轮不对账。
	if len(folders) == 0 {
		return nil, nil
	}
	// 后台同步与手动「立即同步」会同时进来：改名不是幂等的，两条路径交错会把
	// 同一份状态行挪两次、把新名字的镜像文件夹删掉又重建。对账本身只有几条
	// SQL，用进程内互斥串行化最省事。
	a.externalIMAPFolderMu.Lock()
	defer a.externalIMAPFolderMu.Unlock()
	states, err := a.externalIMAPFolderStates(ctx, account.ID)
	if err != nil {
		return nil, fmt.Errorf("load external imap folder states: %w", err)
	}
	if len(states) == 0 {
		return nil, nil
	}
	// 身份必须按原样字符串比较：external_imap_messages / external_imap_folder_states
	// 里的 remote_folder 都是原样存的，SQLite 的 = 也区分大小写。这里如果按大写
	// 归一，服务器把 Archive 改成 archive 时会被当成「没变」，状态行不跟着挪，
	// 之后按新名字查不到映射，星标 / 已读回写全部静默失效。
	live := make(map[string]string, len(folders)) // 远端原名 -> 远端原名
	liveFolders := make([]externalIMAPRemoteFolder, 0, len(folders))
	for _, folder := range folders {
		key := folder.Name
		if strings.TrimSpace(key) == "" {
			continue
		}
		if _, ok := live[key]; ok {
			continue
		}
		live[key] = folder.Name
		liveFolders = append(liveFolders, folder)
	}
	var gone []externalIMAPFolderStateRow
	current := make(map[string]*externalIMAPFolderStateRow, len(states))
	for i, state := range states {
		current[state.RemoteFolder] = &states[i]
		if _, ok := live[state.RemoteFolder]; !ok {
			gone = append(gone, state)
		}
	}
	if len(gone) == 0 {
		return nil, nil
	}
	// 先在完整 LIST 中检查唯一性。即使已有镜像不能作为目标，也要参与歧义判断。
	renames := map[int]int{} // gone 下标 -> liveFolders 下标
	if len(liveFolders) > 0 {
		type pair struct{ gone, fresh []int }
		byValidity := map[uint32]*pair{}
		for i, state := range gone {
			if state.UIDValidity == 0 {
				continue
			}
			entry, ok := byValidity[state.UIDValidity]
			if !ok {
				entry = &pair{}
				byValidity[state.UIDValidity] = entry
			}
			entry.gone = append(entry.gone, i)
		}
		var deferred map[string]bool
		for i, folder := range liveFolders {
			if folder.UIDValidity == 0 {
				if deferred == nil {
					deferred = make(map[string]bool)
				}
				deferred[folder.Name] = true
				continue
			}
			if entry, ok := byValidity[folder.UIDValidity]; ok {
				entry.fresh = append(entry.fresh, i)
			}
		}
		for _, entry := range byValidity {
			if len(entry.gone) != 1 || len(entry.fresh) != 1 {
				continue
			}
			i, j := entry.gone[0], entry.fresh[0]
			target := liveFolders[j]
			if target.oldName != "" && target.oldName != gone[i].RemoteFolder {
				continue
			}
			// 已有同代镜像可能是独立目录。只有服务器明确给出旧名才合并。
			// 已知换代的目标则先解除旧代关联，保留旧代本地邮件。
			if previous := current[target.Name]; previous != nil &&
				(previous.UIDValidity == 0 || (previous.UIDValidity == target.UIDValidity && target.oldName == "")) {
				continue
			}
			renames[i] = j
		}
		if len(deferred) != 0 {
			// 缺版本的目录也可能匹配旧代次，已知候选暂时不能按唯一匹配改名，
			// 也不能先建新镜像，否则下一轮会被误判为两个独立目录。
			for _, j := range renames {
				deferred[liveFolders[j].Name] = true
			}
			return deferred, nil
		}
	}
	for i, state := range gone {
		if j, ok := renames[i]; ok {
			target := liveFolders[j].Name
			a.renameExternalIMAPFolderState(ctx, account, state, target, current[target])
			continue
		}
		if state.UIDValidity == 0 {
			// 状态行的 UIDVALIDITY 是 0（STATUS 失败时写进去的）。没有它就无法
			// 判断「这个名字消失」是不是改名，按删除处理会把还存在的文件夹断开、
			// 清掉全部映射，下一轮再整箱重导一遍。宁可这一轮留着不动。
			a.log.Warn("external imap folder vanish not confirmed: unknown uid validity", "account", account.ID, "folder", state.RemoteFolder)
			continue
		}
		a.detachExternalIMAPFolder(ctx, account, state)
	}
	return nil, nil
}

func (a *App) externalIMAPFolderStates(ctx context.Context, accountID string) ([]externalIMAPFolderStateRow, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT remote_folder, COALESCE(local_folder_id,''), uid_validity, last_uid, rescan_uid_validity, updated_at
		FROM external_imap_folder_states WHERE account_id=?`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []externalIMAPFolderStateRow
	for rows.Next() {
		var row externalIMAPFolderStateRow
		if err := rows.Scan(&row.RemoteFolder, &row.LocalFolderID, &row.UIDValidity, &row.LastUID, &row.RescanUIDValidity, &row.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// 新名字可能已同步过一部分邮件。仅删除与源文件夹 UIDVALIDITY、UID 均相同的目标映射，
// 让旧映射随改名保留。返回被删映射的本地 ID，供提交后合并镜像时复核引用。
func (a *App) deleteExternalIMAPRenameConflicts(ctx context.Context, tx *sql.Tx, accountID, source, target string) (map[string]bool, error) {
	const match = `src.account_id=dst.account_id AND src.uid_validity=dst.uid_validity AND src.uid=dst.uid`
	const folders = `dst.account_id=? AND dst.remote_folder=? AND src.remote_folder=?`
	query := `DELETE FROM external_imap_messages AS dst WHERE EXISTS (
 SELECT 1 FROM external_imap_messages AS src WHERE ` + match + ` AND src.remote_folder=?)
 AND dst.account_id=? AND dst.remote_folder=? RETURNING local_message_id`
	args := []any{source, accountID, target}
	// MySQL 不支持 DELETE RETURNING，且不能在 DELETE 子查询中读取本表。
	// 先锁定冲突行，再用相同的连接条件一次删除。
	const joined = ` FROM external_imap_messages AS dst JOIN external_imap_messages AS src ON ` + match + ` WHERE ` + folders
	mysql := a.config().DBDriver == databaseDriverMySQL
	if mysql {
		query = `SELECT dst.local_message_id` + joined + ` FOR UPDATE`
		args = []any{accountID, target, source}
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id != "" {
			ids[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if mysql {
		if _, err := tx.ExecContext(ctx, `DELETE dst`+joined, args...); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// 进程锁无法阻止其他实例先改名或推进游标。先在事务里按快照修改状态行，
// 失配即回滚，不能继续清理镜像文件夹、映射和重试记录。
func (state externalIMAPFolderStateRow) mutate(ctx context.Context, tx *sql.Tx, accountID, statement string, args ...any) error {
	args = append(args, accountID, state.RemoteFolder, state.LocalFolderID, state.UIDValidity, state.LastUID, state.RescanUIDValidity, state.UpdatedAt)
	res, err := tx.ExecContext(ctx, statement+externalIMAPCursorGuard+" AND updated_at=?", args...)
	if err != nil {
		return err
	}
	return checkExternalIMAPCursorWrite(res)
}

// renameExternalIMAPFolderState 把旧名字的状态行、映射、待重试、墓碑、隐藏标记一起
// 挪到新名字下。映射必须跟着挪：UIDVALIDITY 没变意味着 UID 仍然指向同一封信，
// 挪过去之后移动 / 删除 / 写标记立刻就能打到新名字上，不用重下一遍邮件。
func (a *App) renameExternalIMAPFolderState(ctx context.Context, account externalIMAPAccountRecord, state externalIMAPFolderStateRow, target string, previous *externalIMAPFolderStateRow) {
	now := a.now().UTC().Format(time.RFC3339Nano)
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		a.log.Warn("external imap folder rename failed", "account", account.ID, "from", state.RemoteFolder, "to", target, "error", err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	var orphanLocalFolderID string
	if previous != nil && previous.UIDValidity != state.UIDValidity {
		// 远端删除 B 后又把 A 改名为 B。旧 B 的邮件不能并入 A，解除旧 B
		// 和迁移 A 必须一起提交，任一游标变化都应回滚整个操作。
		if err := detachExternalIMAPFolderTx(ctx, tx, account, *previous); err != nil {
			a.log.Warn("external imap rename target detach failed", "account", account.ID, "folder", target, "error", err)
			return
		}
	} else if previous != nil {
		if err := previous.mutate(ctx, tx, account.ID, "DELETE FROM external_imap_folder_states"); err != nil {
			a.log.Warn("external imap rename target changed", "account", account.ID, "folder", target, "error", err)
			return
		}
		orphanLocalFolderID = previous.LocalFolderID
	}
	// 快照中没有目标，若它刚被创建则主键冲突也会让整个改名回滚。
	if err := state.mutate(ctx, tx, account.ID, "UPDATE external_imap_folder_states SET remote_folder=?,updated_at=?", target, now); err != nil {
		a.log.Warn("external imap folder rename failed", "account", account.ID, "from", state.RemoteFolder, "to", target, "error", err)
		return
	}
	var orphanLocalFolderName, detachedOrphanName string
	orphanDeleted := false
	if orphanLocalFolderID != "" && orphanLocalFolderID != state.LocalFolderID {
		err = tx.QueryRowContext(ctx, `SELECT name FROM folders WHERE id=? AND mailbox_id=?`, orphanLocalFolderID, account.MailboxID).Scan(&orphanLocalFolderName)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("external imap folder rename failed", "account", account.ID, "from", state.RemoteFolder, "to", target, "error", err)
			return
		}
		if orphanLocalFolderName != "" {
			// 目标名字的旧镜像可能挡着下面的 folders UPDATE。空镜像直接在同一
			// 事务里删掉；非空镜像先改名让位，提交后再把其中的邮件并到源镜像。
			result, execErr := tx.ExecContext(ctx, `DELETE FROM folders WHERE id=? AND mailbox_id=? AND NOT EXISTS (SELECT 1 FROM messages WHERE folder_id=?)`,
				orphanLocalFolderID, account.MailboxID, orphanLocalFolderID)
			if execErr != nil {
				a.log.Warn("external imap folder rename failed", "account", account.ID, "from", state.RemoteFolder, "to", target, "error", execErr)
				return
			}
			if removed, _ := result.RowsAffected(); removed > 0 {
				orphanDeleted = true
			} else {
				candidate, skip, candidateErr := externalIMAPDetachedFolderCandidate(ctx, tx, account.MailboxID, orphanLocalFolderID, orphanLocalFolderName)
				if candidateErr != nil {
					a.log.Warn("external imap folder rename failed", "account", account.ID, "from", state.RemoteFolder, "to", target, "error", candidateErr)
					return
				}
				if !skip {
					if _, execErr := tx.ExecContext(ctx, `UPDATE folders SET name=? WHERE id=? AND mailbox_id=?`, candidate, orphanLocalFolderID, account.MailboxID); execErr != nil {
						a.log.Warn("external imap folder rename failed", "account", account.ID, "from", state.RemoteFolder, "to", target, "error", execErr)
						return
					}
					detachedOrphanName = candidate
				}
			}
		}
	}
	duplicateLocalIDs, err := a.deleteExternalIMAPRenameConflicts(ctx, tx, account.ID, state.RemoteFolder, target)
	if err != nil {
		a.log.Warn("external imap folder rename failed", "account", account.ID, "from", state.RemoteFolder, "to", target, "error", err)
		return
	}
	if _, err := tx.ExecContext(ctx, `UPDATE external_imap_messages SET remote_folder=?, updated_at=? WHERE account_id=? AND remote_folder=?`,
		target, now, account.ID, state.RemoteFolder); err != nil {
		a.log.Warn("external imap folder rename failed", "account", account.ID, "from", state.RemoteFolder, "to", target, "error", err)
		return
	}
	// 新名字可能已同步过。保留目标已有的退避、墓碑、隐藏和排序设置，
	// 只移除源表中主键会冲突的行，再将剩余行一起改名。
	for _, table := range []string{"external_imap_pending_fetches", "external_imap_deleted_messages", "external_imap_hidden_folders", "external_imap_folder_order"} {
		match := "dst.account_id=src.account_id AND dst.remote_folder=?"
		if table == "external_imap_pending_fetches" || table == "external_imap_deleted_messages" {
			match += " AND dst.uid_validity=src.uid_validity AND dst.uid=src.uid"
		}
		const scope = "src.account_id=? AND src.remote_folder=?"
		query := "DELETE FROM " + table + " AS src WHERE EXISTS (SELECT 1 FROM " + table + " AS dst WHERE " + match + ") AND " + scope
		if a.config().DBDriver == databaseDriverMySQL {
			query = "DELETE src FROM " + table + " AS src JOIN " + table + " AS dst ON " + match + " WHERE " + scope
		}
		if _, err := tx.ExecContext(ctx, query, target, account.ID, state.RemoteFolder); err != nil {
			a.log.Warn("external imap folder rename failed", "account", account.ID, "table", table, "error", err)
			return
		}
		if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET remote_folder=? WHERE account_id=? AND remote_folder=?", target, account.ID, state.RemoteFolder); err != nil {
			a.log.Warn("external imap folder rename failed", "account", account.ID, "table", table, "error", err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		a.log.Warn("external imap folder rename failed", "account", account.ID, "from", state.RemoteFolder, "to", target, "error", err)
		return
	}
	// 改名被识别之前为新名字建的镜像文件夹现在没人引用了：空的已经随事务删掉，
	// 非空的先改名让位，提交后再把邮件并回源镜像，避免留下挡住改名的同名文件夹。
	if orphanDeleted {
		a.removeExternalMirrorMaildirDir(ctx, account.MailboxID, orphanLocalFolderName)
	} else if detachedOrphanName != "" {
		a.mergeDetachedExternalIMAPFolder(ctx, state.LocalFolderID, orphanLocalFolderID, detachedOrphanName, account.MailboxID, duplicateLocalIDs)
	}
	a.log.Info("external imap folder renamed on server", "account", account.ID, "from", state.RemoteFolder, "to", target)
}

// mergeDetachedExternalIMAPFolder 把改名时让位的旧目标镜像并回源镜像。
// 映射此时已经指向新名字：仍有映射的邮件跟着移动到源镜像，映射被合并掉的
// 重复副本等移完以后如果没有其他映射引用就一并清掉。
func (a *App) mergeDetachedExternalIMAPFolder(ctx context.Context, targetLocalFolderID, orphanLocalFolderID, orphanName, mailboxID string, duplicateLocalIDs map[string]bool) {
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM messages WHERE folder_id=?`, orphanLocalFolderID)
	if err != nil {
		a.log.Warn("failed to merge detached external imap folder", "folder", orphanLocalFolderID, "error", err)
		return
	}
	var messageIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			a.log.Warn("failed to merge detached external imap folder", "folder", orphanLocalFolderID, "error", err)
			return
		}
		messageIDs = append(messageIDs, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		a.log.Warn("failed to merge detached external imap folder", "folder", orphanLocalFolderID, "error", err)
		return
	}
	_ = rows.Close()
	mappedDuplicateIDs := make(map[string]bool, len(duplicateLocalIDs))
	duplicateIDs := make([]string, 0, len(duplicateLocalIDs))
	for _, id := range messageIDs {
		if duplicateLocalIDs[id] {
			duplicateIDs = append(duplicateIDs, id)
		}
	}
	const mappingBatchSize = 400
	for start := 0; start < len(duplicateIDs); start += mappingBatchSize {
		end := start + mappingBatchSize
		if end > len(duplicateIDs) {
			end = len(duplicateIDs)
		}
		batch := duplicateIDs[start:end]
		marks := strings.TrimRight(strings.Repeat("?,", len(batch)), ",")
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		mappingRows, queryErr := a.db.QueryContext(ctx, `SELECT DISTINCT local_message_id FROM external_imap_messages WHERE local_message_id IN (`+marks+`)`, args...)
		if queryErr != nil {
			a.log.Warn("failed to load detached external imap mappings", "folder", orphanLocalFolderID, "error", queryErr)
			return
		}
		for mappingRows.Next() {
			var id string
			if scanErr := mappingRows.Scan(&id); scanErr != nil {
				_ = mappingRows.Close()
				a.log.Warn("failed to load detached external imap mappings", "folder", orphanLocalFolderID, "error", scanErr)
				return
			}
			mappedDuplicateIDs[id] = true
		}
		if rowsErr := mappingRows.Err(); rowsErr != nil {
			_ = mappingRows.Close()
			a.log.Warn("failed to load detached external imap mappings", "folder", orphanLocalFolderID, "error", rowsErr)
			return
		}
		_ = mappingRows.Close()
	}
	for _, id := range messageIDs {
		if duplicateLocalIDs[id] {
			if !mappedDuplicateIDs[id] {
				// 同一 UID 的两份映射已合并成源名字那一份，这个本地副本是重复导入，
				// 删除不会丢远端关联。
				if err := a.deleteMessage(ctx, id); err != nil {
					a.log.Warn("failed to remove duplicate external imap mirror message", "message", id, "error", err)
				}
				continue
			}
		}
		if targetLocalFolderID == "" {
			continue
		}
		if err := a.moveMessageMaildir(ctx, id, targetLocalFolderID); err != nil {
			a.log.Warn("failed to move external imap mirror message", "message", id, "error", err)
		}
	}
	if targetLocalFolderID != "" {
		result, err := a.db.ExecContext(ctx, `DELETE FROM folders WHERE id=? AND mailbox_id=? AND NOT EXISTS (SELECT 1 FROM messages WHERE folder_id=?)`,
			orphanLocalFolderID, mailboxID, orphanLocalFolderID)
		if err != nil {
			a.log.Warn("failed to delete old external imap folder after merge", "folder", orphanLocalFolderID, "error", err)
			return
		}
		if removed, _ := result.RowsAffected(); removed > 0 {
			a.removeExternalMirrorMaildirDir(ctx, mailboxID, orphanName)
		}
	}
}

// detachExternalIMAPFolder 处理远端文件夹已被删除的情况。
//
// 本地邮件和本地文件夹都保留——那是用户的数据，远端删了不该顺手清空本地。
// 只断开关联：状态行、映射、待重试、墓碑、隐藏标记全清，之后这些邮件在本地当作
// 普通邮件（可以移动、删除、加星），不会再对着已消失的远端名字发命令。
func (a *App) detachExternalIMAPFolder(ctx context.Context, account externalIMAPAccountRecord, state externalIMAPFolderStateRow) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		a.log.Warn("external imap folder detach failed", "account", account.ID, "folder", state.RemoteFolder, "error", err)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := detachExternalIMAPFolderTx(ctx, tx, account, state); err != nil {
		a.log.Warn("external imap folder detach skipped", "account", account.ID, "folder", state.RemoteFolder, "error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.log.Warn("external imap folder detach failed", "account", account.ID, "folder", state.RemoteFolder, "error", err)
		return
	}
	a.log.Info("external imap folder disappeared on server, kept local copies", "account", account.ID, "folder", state.RemoteFolder, "messages_folder", state.LocalFolderID)
}

func detachExternalIMAPFolderTx(ctx context.Context, tx *sql.Tx, account externalIMAPAccountRecord, state externalIMAPFolderStateRow) error {
	if err := state.mutate(ctx, tx, account.ID, "DELETE FROM external_imap_folder_states"); err != nil {
		return err
	}
	var localName string
	if state.LocalFolderID != "" {
		// 多个远端目录可能共用同一镜像，最后一个关联解除后才能改名。
		err := tx.QueryRowContext(ctx, `SELECT name FROM folders WHERE id=? AND mailbox_id=?
 AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states WHERE local_folder_id=folders.id)`, state.LocalFolderID, account.MailboxID).Scan(&localName)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			// 名字读不出来时不能继续：状态行一旦删掉就再也没有机会给镜像文件夹改名，
			// 用户只会看到它停在外部名字下、怎么点都没有反应。留给下一轮重试。
			return err
		}
	}
	if localName != "" {
		candidate, skip, err := externalIMAPDetachedFolderCandidate(ctx, tx, account.MailboxID, state.LocalFolderID, localName)
		if err != nil {
			return err
		}
		if !skip {
			if _, err := tx.ExecContext(ctx, `UPDATE folders SET name=? WHERE id=? AND mailbox_id=?`, candidate, state.LocalFolderID, account.MailboxID); err != nil {
				return err
			}
		}
	}
	for _, table := range []string{"external_imap_messages", "external_imap_pending_fetches", "external_imap_deleted_messages", "external_imap_hidden_folders", "external_imap_folder_order"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE account_id=? AND remote_folder=?", account.ID, state.RemoteFolder); err != nil {
			return err
		}
	}
	return nil
}
