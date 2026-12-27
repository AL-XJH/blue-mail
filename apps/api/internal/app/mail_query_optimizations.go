package app

import (
	"context"
)

// 侧栏与统计面板的热点聚合。
//
// 原写法在每一行邮件上跑两次相关子查询（`NOT EXISTS (SELECT 1 FROM
// external_imap_messages …)`），成本是 O(邮件数) 次索引查找。这里改成先对
// external_imap_messages 的 local_message_id 去重物化一次、再 LEFT JOIN：
// 排除外部账号导入件只做一次扫描，聚合本身走 `idx_messages_mailbox_folder_received_id`
// / `idx_messages_folder_read`。
//
// 去重（DISTINCT）是必须的：local_message_id 上只是普通索引，同一封本地邮件
// 理论上可能被多条外部映射引用，直接 JOIN 会把计数放大。
// 派生表必须先经 messages 收窄到当前邮箱，否则每次统计都会物化全表的映射，
// 成本随所有租户的导入量增长。

const externalLocalMessageJoinByMailbox = ` LEFT JOIN (SELECT DISTINCT em.local_message_id
	FROM external_imap_messages em JOIN messages mm ON mm.id=em.local_message_id
	WHERE mm.mailbox_id=? AND em.local_message_id<>'') ex ON ex.local_message_id=m.id`

func (a *App) loadMailFolderCounts(ctx context.Context, mailboxID, shareID string, customScope bool) ([]MailFolder, error) {
	return a.queryFolderCounts(ctx, `SELECT id,address FROM mailboxes WHERE id=?`, mailboxID, shareID, customScope)
}

func (a *App) loadOwnedFolderCounts(ctx context.Context, userID string) ([]MailFolder, error) {
	return a.queryFolderCounts(ctx, `SELECT mb.id,mb.address FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id
  WHERE mb.user_id=? AND mb.status='active' AND d.status='active'`, userID, "", false)
}

func (a *App) queryFolderCounts(ctx context.Context, mailboxesSQL, scopeID, shareID string, customScope bool) ([]MailFolder, error) {
	// 所有镜像文件夹（包括被隐藏的镜像）都由 folder_states 排除，无需再逐邮箱查隐藏列表。
	where := `NOT EXISTS (SELECT 1 FROM external_imap_folder_states efs WHERE efs.local_folder_id=f.id)`
	args := []any{scopeID}
	if customScope {
		where += ` AND EXISTS (SELECT 1 FROM mailbox_share_folders msf WHERE msf.share_id=? AND msf.folder_id=f.id)`
		args = append(args, shareID)
	}
	rows, err := a.db.QueryContext(ctx, `WITH scoped_mailboxes AS (`+mailboxesSQL+`)
  SELECT f.id,f.name,f.role,
		COALESCE(mc.unread,0) - COALESCE(ec.unread,0) AS unread,
		COALESCE(mc.total,0) - COALESCE(ec.total,0) AS total,
		f.sort_order,f.uid_validity,f.uid_next,f.highest_modseq
		FROM folders f JOIN scoped_mailboxes mb ON mb.id=f.mailbox_id
		LEFT JOIN (SELECT mailbox_id,folder_id,
			COUNT(*) AS total,
			COALESCE(SUM(CASE WHEN is_read=0 THEN 1 ELSE 0 END),0) AS unread
			FROM messages WHERE mailbox_id IN (SELECT id FROM scoped_mailboxes) GROUP BY mailbox_id,folder_id) mc ON mc.mailbox_id=f.mailbox_id AND mc.folder_id=f.id
		LEFT JOIN (SELECT x.mailbox_id,x.folder_id,
			COUNT(*) AS total,
			COALESCE(SUM(CASE WHEN x.is_read=0 THEN 1 ELSE 0 END),0) AS unread
			FROM (SELECT DISTINCT m.id, m.mailbox_id, m.folder_id, m.is_read
				FROM external_imap_messages em JOIN messages m ON m.id=em.local_message_id
				WHERE m.mailbox_id IN (SELECT id FROM scoped_mailboxes) AND em.local_message_id<>'') x
			GROUP BY x.mailbox_id,x.folder_id) ec ON ec.mailbox_id=f.mailbox_id AND ec.folder_id=f.id
		WHERE `+where+`
		ORDER BY mb.address,CASE
			WHEN lower(f.name)='inbox' THEN 1000
			WHEN lower(f.name)='sent' THEN 5000
			WHEN lower(f.name)='drafts' THEN 6000
			WHEN lower(f.name)='archive' THEN 7000
			WHEN lower(f.name)='spam' THEN 8000
			WHEN lower(f.name)='trash' THEN 9000
			ELSE f.sort_order
		END, f.created_at,f.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []MailFolder{}
	for rows.Next() {
		var f MailFolder
		if err := rows.Scan(&f.ID, &f.Name, &f.Role, &f.UnreadCount, &f.TotalCount, &f.SortOrder, &f.UIDValidity, &f.UIDNext, &f.HighestModSeq); err != nil {
			return nil, err
		}
		items = append(items, f)
	}
	return items, rows.Err()
}

type mailboxTotals struct {
	TotalMessages   int64
	UnreadMessages  int64
	StarredMessages int64
	StorageBytes    int64
}

func (a *App) loadMailboxTotals(ctx context.Context, mailboxID string) (mailboxTotals, error) {
	var t mailboxTotals
	// 邮件总数/未读/占用只算本机邮件；星标跨来源算——外部账号的星标视图也有
	// 这一颗星，侧栏数字和点进去看到的列表必须一致。
	err := a.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN ex.local_message_id IS NULL THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ex.local_message_id IS NULL AND m.is_read=0 THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN m.is_starred=1 THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN ex.local_message_id IS NULL THEN m.size_bytes ELSE 0 END),0)
		FROM messages m`+externalLocalMessageJoinByMailbox+`
		WHERE m.mailbox_id=?`, mailboxID, mailboxID).
		Scan(&t.TotalMessages, &t.UnreadMessages, &t.StarredMessages, &t.StorageBytes)
	return t, err
}

// 附件统计用索引检查关联邮件的外部映射，命中第一条就可排除，无需物化映射表。
// COUNT(*) 和 SUM(size_bytes) 都可从现有的附件大小索引读取。
func (a *App) loadMailboxAttachmentTotals(ctx context.Context, mailboxID string) (count, bytes int64, err error) {
	err = a.db.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(a.size_bytes),0)
		FROM attachments a JOIN messages m ON m.id=a.message_id
		WHERE m.mailbox_id=? AND NOT EXISTS (
			SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id AND em.local_message_id<>'')`,
		mailboxID).Scan(&count, &bytes)
	return count, bytes, err
}

// 统计面板的按文件夹明细（单邮箱视图）。同样是「两次分组聚合相减」，避免
// 在每一封邮件上跑 `NOT EXISTS (external_imap_messages)`。
func (a *App) loadFolderBreakdown(ctx context.Context, mailboxID string) ([]MailStatsFolderCount, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT f.name,f.role,
		COALESCE(mc.total,0)-COALESCE(ec.total,0) AS total,
		COALESCE(mc.unread,0)-COALESCE(ec.unread,0) AS unread,
		COALESCE(mc.bytes,0)-COALESCE(ec.bytes,0) AS bytes
		FROM folders f
		LEFT JOIN (SELECT folder_id,COUNT(*) AS total,
			COALESCE(SUM(CASE WHEN is_read=0 THEN 1 ELSE 0 END),0) AS unread,
			COALESCE(SUM(size_bytes),0) AS bytes
			FROM messages WHERE mailbox_id=? GROUP BY folder_id) mc ON mc.folder_id=f.id
		LEFT JOIN (SELECT x.folder_id, COUNT(*) AS total,
			COALESCE(SUM(CASE WHEN x.is_read=0 THEN 1 ELSE 0 END),0) AS unread,
			COALESCE(SUM(x.size_bytes),0) AS bytes
			FROM (SELECT DISTINCT m.id, m.folder_id, m.is_read, m.size_bytes
				FROM external_imap_messages em JOIN messages m ON m.id=em.local_message_id
				WHERE m.mailbox_id=? AND em.local_message_id<>'') x
			GROUP BY x.folder_id) ec ON ec.folder_id=f.id
		WHERE f.mailbox_id=? AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states efs WHERE efs.local_folder_id=f.id)
		GROUP BY f.id,f.name,f.role
		ORDER BY CASE f.role WHEN 'inbox' THEN 1 WHEN 'sent' THEN 2 WHEN 'drafts' THEN 3 WHEN 'archive' THEN 4 WHEN 'spam' THEN 5 WHEN 'trash' THEN 6 ELSE 99 END`,
		mailboxID, mailboxID, mailboxID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []MailStatsFolderCount{}
	for rows.Next() {
		var item MailStatsFolderCount
		if err := rows.Scan(&item.Folder, &item.Role, &item.Count, &item.Unread, &item.Bytes); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
