package app

import "context"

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
		COALESCE(mc.unread,0) AS unread,COALESCE(mc.total,0) AS total,
		f.sort_order,f.uid_validity,f.uid_next,f.highest_modseq
		FROM folders f JOIN scoped_mailboxes mb ON mb.id=f.mailbox_id
		LEFT JOIN (SELECT m.mailbox_id,m.folder_id,COUNT(*) AS total,
			SUM(CASE WHEN m.is_read=0 THEN 1 ELSE 0 END) AS unread
			FROM messages m WHERE m.mailbox_id IN (SELECT id FROM scoped_mailboxes)
			AND `+localStatsMessage+` GROUP BY m.mailbox_id,m.folder_id
		) mc ON mc.mailbox_id=f.mailbox_id AND mc.folder_id=f.id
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

// 纯本地部署中第一个子查询只需检查一次，避免为每封邮件查空映射表。
// 混合部署按 local_message_id 查索引，遇到重复的远端目录映射也只检查首条。
const localStatsMessage = `(NOT EXISTS (SELECT 1 FROM external_imap_messages)
	OR NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id AND em.local_message_id<>''))`

func (a *App) loadMailboxTotals(ctx context.Context, mailboxID string) (mailboxTotals, error) {
	var t mailboxTotals
	// 星标跨来源统计，可直接走星标索引。其余三项共用一次映射检查。
	err := a.db.QueryRowContext(ctx, `SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN m.is_read=0 THEN 1 ELSE 0 END),0),
		(SELECT COUNT(*) FROM messages s WHERE s.mailbox_id=? AND s.is_starred=1),
		COALESCE(SUM(m.size_bytes),0)
		FROM messages m WHERE m.mailbox_id=? AND `+localStatsMessage,
		mailboxID, mailboxID).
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

// 仅对本地邮件分组。保留 LEFT JOIN，让空文件夹和只有导入件的文件夹都返回零。
func (a *App) loadFolderBreakdown(ctx context.Context, mailboxID string) ([]MailStatsFolderCount, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT f.name,f.role,
		COALESCE(mc.total,0),COALESCE(mc.unread,0),COALESCE(mc.bytes,0)
		FROM folders f
		LEFT JOIN (SELECT m.folder_id,COUNT(*) AS total,
			SUM(CASE WHEN m.is_read=0 THEN 1 ELSE 0 END) AS unread,
			SUM(m.size_bytes) AS bytes
			FROM messages m WHERE m.mailbox_id=? AND `+localStatsMessage+`
			GROUP BY m.folder_id) mc ON mc.folder_id=f.id
		WHERE f.mailbox_id=? AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states efs WHERE efs.local_folder_id=f.id)
		ORDER BY CASE f.role WHEN 'inbox' THEN 1 WHEN 'sent' THEN 2 WHEN 'drafts' THEN 3 WHEN 'archive' THEN 4 WHEN 'spam' THEN 5 WHEN 'trash' THEN 6 ELSE 99 END`,
		mailboxID, mailboxID)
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
