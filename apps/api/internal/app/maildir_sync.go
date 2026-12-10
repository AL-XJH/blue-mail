package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	netmail "net/mail"
	"net/textproto"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/ianaindex"
)

type maildirMailbox struct {
	ID              string
	Address         string
	LocalPart       string
	Domain          string
	Unregistered    bool
	RecipientDomain string
}

type maildirFolder struct {
	ID   string
	Name string
	Role string
}

type knownMaildirFile struct {
	MailboxID string
	FolderID  string
	IsRead    bool
	IsStarred bool
}

type parsedMail struct {
	Text        string
	HTML        string
	Attachments []AttachmentInput
	// DroppedParts 记录因超长或解码失败被丢弃的部件数（#47），调用方据此记日志。
	DroppedParts int
}

const maildirFullScanEvery = 20

const (
	// 外部邮件的 MIME 结构完全不可信。限制嵌套深度和部件总数，避免
	// multipart 递归持续占用栈和内存；单个部件的读取也单独设上限。
	maxMIMEMultipartDepth = 10
	maxMIMEParts          = 1000
	maxMIMEPartBytes      = 64 << 20
)

type maildirDirectorySignature struct {
	Exists      bool
	ModTimeNano int64
	Size        int64
}

type maildirScanTarget struct {
	Mailbox   maildirMailbox
	Folder    maildirFolder
	Directory string
}

// maildirScanInterval 每次调用都读当前配置：管理页改完「Maildir 扫描秒数」
// 后不需要重启容器，下一轮调度就按新值执行。
func (a *App) maildirScanInterval() time.Duration {
	interval := time.Duration(a.config().MaildirScanSeconds) * time.Second
	if interval <= 0 {
		return defaultMaildirScanSeconds * time.Second
	}
	return interval
}

func (a *App) maildirWorker(ctx context.Context) {
	// 无论正常退出还是 panic 后 recover，都不能让健康检查继续显示「worker 已启动」。
	defer a.maildirHealth.markWorkerStopped()
	a.maildirHealth.markWorkerStarted(nil)
	a.log.Info("maildir sync worker started", "root", a.config().MaildirRoot, "interval", a.maildirScanInterval().String())
	var lastRun time.Time
	wake := time.NewTicker(workerWakeInterval)
	defer wake.Stop()
	for {
		// 每轮重新读配置，设置页修改间隔后无需重启（旧实现把间隔固化进 ticker）。
		if workerRunDue(lastRun, a.maildirScanInterval(), time.Now()) {
			counts, err := a.syncMaildirOnceTracked(ctx, a.maildirScanInterval())
			lastRun = time.Now()
			if err != nil {
				a.log.Warn("maildir sync failed", "error", err)
			} else if n := counts.total(); n > 0 {
				a.log.Info("maildir sync processed messages", "count", n)
			}
		}
		select {
		case <-ctx.Done():
			a.log.Info("maildir sync worker stopped")
			return
		case <-wake.C:
		}
	}
}

func (a *App) syncMaildirOnceTracked(ctx context.Context, interval time.Duration) (maildirSyncCounts, error) {
	startedAt := a.now().UTC()
	a.maildirHealth.markRunStarted(startedAt)
	counts, err := a.syncMaildirOnceDetailed(ctx)
	finishedAt := a.now().UTC()
	var nextRunAt *time.Time
	if interval > 0 {
		// 本轮失败也要给出下一次时间；否则监控看到 nextRunAt 为空会误判 worker 已死。
		next := finishedAt.Add(interval)
		nextRunAt = &next
	}
	a.maildirHealth.markRunFinished(finishedAt, counts, err, nextRunAt)
	// 即使本轮清理报错，已经导入的邮件也必须广播出去；否则客户端要等到
	// 下一次完全成功的扫描才看得见新邮件（可能是几分钟后）。
	if counts.clientVisibleChanges() > 0 {
		a.publishSyncEventForCounts(ctx, counts)
	}
	return counts, err
}

func (a *App) syncMaildirOnceDetailed(ctx context.Context) (maildirSyncCounts, error) {
	root := strings.TrimSpace(a.config().MaildirRoot)
	if root == "" {
		return maildirSyncCounts{}, nil
	}
	a.maildirSyncMu.Lock()
	defer a.maildirSyncMu.Unlock()

	mailboxes, err := a.maildirMailboxes(ctx)
	if err != nil {
		return maildirSyncCounts{}, err
	}
	targets, err := a.maildirScanTargets(ctx, root, mailboxes)
	if err != nil {
		return maildirSyncCounts{}, err
	}
	if a.maildirDirs == nil {
		a.maildirDirs = make(map[string]maildirDirectorySignature)
	}
	a.maildirRuns++
	fullScan := a.maildirRuns == 1 || a.maildirRuns%maildirFullScanEvery == 0
	type pendingDirectory struct {
		target    maildirScanTarget
		signature maildirDirectorySignature
	}
	pending := make([]pendingDirectory, 0, len(targets))
	unscannedDirs := make(map[string]struct{})
	counts := maildirSyncCounts{}
	for _, target := range targets {
		select {
		case <-ctx.Done():
			return counts, ctx.Err()
		default:
		}
		counts.DirectoriesChecked++
		signature, err := statMaildirDirectory(target.Directory)
		if err != nil {
			// 单个目录 stat 失败（用户被删、权限、NFS 抖动）不应该让整轮同步失败：
			// 以前这里直接 return，一个坏目录会让所有邮箱此后每 5 秒都同步不了。
			a.log.Warn("maildir directory stat failed", "dir", target.Directory, "error", err)
			// 目录 stat 失败时也不能让本轮的 cleanup 动它：文件 stat 可能报
			// ErrNotExist 而父目录仍可见，那样会把活邮件当成已删除。
			unscannedDirs[target.Directory] = struct{}{}
			delete(a.maildirDirs, target.Directory)
			continue
		}
		previous, known := a.maildirDirs[target.Directory]
		if !fullScan && known && previous == signature {
			// 目录 mtime 没变不代表没事：外部 MUA 在同一个时钟 tick 内把文件
			// 改名（去 S 标记、加星）时，目录 mtime 和上一轮一模一样。只凭签名
			// 跳过，这次改名要等下一次全量扫描（约 100 秒）才被看见。
			// 这里只做一个廉价的核对：库里面向该目录的文件是否都还在。
			missing, err := a.maildirDirectoryHasMissingFiles(ctx, target.Directory, target.Folder.ID)
			if err != nil {
				return counts, err
			}
			if !missing {
				continue
			}
		}
		counts.DirectoriesScanned++
		pending = append(pending, pendingDirectory{target: target, signature: signature})
	}

	knownFiles := map[string]knownMaildirFile{}
	if len(pending) > 0 {
		// 只取这次真正要扫的目录里的已知文件：以前每来一封新邮件就把
		// messages 全表（含所有 raw_path）读进内存，邮箱越大越慢。
		folderIDs := make([]string, 0, len(pending))
		seenFolders := make(map[string]struct{}, len(pending))
		for _, item := range pending {
			id := item.target.Folder.ID
			if id == "" {
				continue
			}
			if _, ok := seenFolders[id]; ok {
				continue
			}
			seenFolders[id] = struct{}{}
			folderIDs = append(folderIDs, id)
		}
		knownFiles, err = a.knownMaildirFilesInFolders(ctx, folderIDs)
		if err != nil {
			return counts, err
		}
	}
	hasUnregistered := false
	for _, item := range pending {
		if item.target.Mailbox.Unregistered {
			hasUnregistered = true
			break
		}
	}
	if hasUnregistered {
		// knownMaildirFilesInFolders 只查 folder_id，catch-all 邮件 folder_id 为 NULL，
		// 缓存里永远没有它们，于是每个目录每轮都被整封重新解析（含附件 base64）。
		rows, err := a.db.QueryContext(ctx, `SELECT raw_path FROM messages WHERE mailbox_id IS NULL AND raw_path<>''`)
		if err != nil {
			return counts, err
		}
		for rows.Next() {
			var path string
			if err := rows.Scan(&path); err != nil {
				if a.log != nil {
					a.log.Warn("failed to scan maildir backfill row", "error", err)
				}
				continue
			}
			if path != "" {
				knownFiles[path] = knownMaildirFile{}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return counts, err
		}
		rows.Close()
	}
	seenFiles := make(map[string]struct{}, len(knownFiles))
	scannedDirs := make(map[string]struct{}, len(pending))
	for _, item := range pending {
		target := item.target
		dir := target.Directory
		scannedDirs[dir] = struct{}{}
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			// 单个目录读不了（权限、NFS 抖动、目录被删）不能让整轮同步失败，
			// 更不能把它算作「已扫过」——否则 cleanup 会把里面所有邮件当成
			// 磁盘上已消失而删掉。
			delete(scannedDirs, dir)
			unscannedDirs[dir] = struct{}{}
			delete(a.maildirDirs, dir)
			a.log.Warn("skip unreadable maildir directory", "dir", dir, "error", err)
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			seenFiles[path] = struct{}{}
			counts.FilesScanned++
			if target.Mailbox.Unregistered {
				if state, ok := knownFiles[path]; ok && state.MailboxID == "" {
					continue
				}
				ok, err := a.syncUnregisteredMaildirFile(ctx, target.Mailbox, path)
				if err != nil {
					counts.FileErrors++
					counts.fileErrorDetails = append(counts.fileErrorDetails, fmt.Sprintf("%s: %v", path, err))
					a.log.Warn("unregistered maildir file import failed", "path", path, "error", err)
					continue
				}
				if ok {
					counts.Imported++
					// Catch-all mail has no owning mailbox, so there is no audience to
					// narrow the event down to.
					counts.broadcast = true
				}
				continue
			}
			handled, changed, err := a.syncKnownMaildirFileState(ctx, target.Mailbox, target.Folder, path, knownFiles)
			if err != nil {
				counts.FileErrors++
				counts.fileErrorDetails = append(counts.fileErrorDetails, fmt.Sprintf("%s: %v", path, err))
				a.log.Warn("maildir state sync failed", "path", path, "error", err)
				continue
			}
			if handled {
				if changed {
					// 以前这里改了库却不标记邮箱，客户端收不到推送，要等下一次
					// 带新邮件的同步才刷新。
					counts.Updated++
					counts.markMailbox(target.Mailbox.ID)
				}
				continue
			}
			ok, changedExisting, err := a.syncMaildirFile(ctx, target.Mailbox, target.Folder, path)
			if err != nil {
				counts.FileErrors++
				counts.fileErrorDetails = append(counts.fileErrorDetails, fmt.Sprintf("%s: %v", path, err))
				a.log.Warn("maildir file import failed", "path", path, "error", err)
				continue
			}
			if ok {
				counts.Imported++
				counts.markMailbox(target.Mailbox.ID)
			} else if changedExisting {
				counts.Updated++
				counts.markMailbox(target.Mailbox.ID)
			}
		}
		after, err := statMaildirDirectory(dir)
		if err != nil {
			// 目录正好在这时被改名/删除（别的客户端在动）不该中止整轮：
			// 剩下所有目录都会因为这一条要么跳过、要么重复解析。丢掉这条缓存，
			// 下一轮重新 stat。
			if a.log != nil {
				a.log.Warn("maildir signature re-stat failed", "dir", dir, "error", err)
			}
			delete(a.maildirDirs, dir)
			continue
		}
		// 单个坏文件不能让整个目录每 5 秒重解析一遍：目录签名没变就保留
		// 缓存，坏文件靠周期性全量扫描重试；只有目录真的变了才清缓存。
		if after == item.signature {
			a.maildirDirs[dir] = after
		} else {
			delete(a.maildirDirs, dir)
		}
	}
	if fullScan {
		activeDirs := make(map[string]struct{}, len(targets))
		for _, target := range targets {
			activeDirs[target.Directory] = struct{}{}
		}
		for dir := range a.maildirDirs {
			if _, active := activeDirs[dir]; !active {
				delete(a.maildirDirs, dir)
			}
		}
	}
	// 补写 maildir 失败不能让本轮清理直接跳过：否则一条永远写不出去的坏行
	// 会同时卡住后面所有待补写的邮件，并让「磁盘上已删的邮件」永远留在库里。
	backfilled, backfillErrors, backfillErr := a.backfillSQLiteMessagesToMaildir(ctx)
	if backfillErr != nil {
		a.log.Warn("maildir backfill stopped early", "error", backfillErr, "backfilled", backfilled)
	}
	counts.Backfilled += backfilled
	counts.FileErrors += len(backfillErrors)
	for _, detail := range backfillErrors {
		counts.fileErrorDetails = append(counts.fileErrorDetails, detail)
	}
	cleaned, cleanedMailboxIDs, err := a.cleanupMissingMaildirMessages(ctx, seenFiles, scannedDirs, unscannedDirs, fullScan)
	// cleanup 可能已经提交了部分 DELETE 才报错，这些删除同样要计数并通知
	// 客户端，否则界面会一直显示已经不存在的邮件。
	counts.Cleaned += cleaned
	for _, mailboxID := range cleanedMailboxIDs {
		counts.markMailbox(mailboxID)
	}
	if err != nil {
		return counts, err
	}
	if backfillErr != nil {
		return counts, backfillErr
	}
	return counts, nil
}

// legacyExternalMirrorFolderPattern matches mirror names written before .134:
// "External <account key> <remote-folder hash>". They are product-owned, not
// folders a user created through an IMAP client.
var legacyExternalMirrorFolderPattern = regexp.MustCompile(`^External [A-Za-z0-9_-]+ [0-9a-f]{12}(/|$)`)

func maildirFolderIsExternalMirror(name string) bool {
	name = strings.TrimSpace(name)
	return strings.HasPrefix(name, "外部 · ") || legacyExternalMirrorFolderPattern.MatchString(name)
}

// pruneOrphanExternalMirrorFolders removes empty mirror folders whose owning
// account/state is gone. This is the cleanup half of the guard in
// discoverMaildirFolders: old releases left `.External …` directories on disk
// when an account was deleted, and adopting them again would recreate phantom
// folders in the sidebar. Only truly empty directories are removed; a directory
// with any file is left untouched for manual recovery.
func (a *App) pruneOrphanExternalMirrorFolders(ctx context.Context, mailboxID string) {
	rows, err := a.db.QueryContext(ctx, `SELECT f.id,f.name FROM folders f
		WHERE f.mailbox_id=? AND (f.name LIKE '外部 · %' OR f.name LIKE 'External %')
		AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states s WHERE s.local_folder_id=f.id)
		AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.folder_id=f.id)`, mailboxID)
	if err != nil {
		a.log.Warn("failed to list orphan external mirror folders", "mailbox", mailboxID, "error", err)
		return
	}
	type orphan struct{ id, name string }
	items := []orphan{}
	for rows.Next() {
		var item orphan
		if err := rows.Scan(&item.id, &item.name); err == nil {
			items = append(items, item)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return
	}
	for _, item := range items {
		if !maildirFolderIsExternalMirror(item.name) {
			continue
		}
		if !a.externalMirrorMaildirFolderEmpty(ctx, mailboxID, item.name) {
			a.log.Warn("keeping non-empty orphan external mirror folder", "mailbox", mailboxID, "folder", item.name)
			continue
		}
		res, err := a.db.ExecContext(ctx, `DELETE FROM folders WHERE id=? AND mailbox_id=?
			AND NOT EXISTS (SELECT 1 FROM messages WHERE folder_id=?)
			AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states WHERE local_folder_id=?)`, item.id, mailboxID, item.id, item.id)
		if err != nil {
			a.log.Warn("failed to remove orphan external mirror folder row", "folder", item.id, "error", err)
			continue
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			a.removeExternalMirrorMaildirDir(ctx, mailboxID, item.name)
		}
	}
}

func (a *App) externalMirrorMaildirFolderEmpty(ctx context.Context, mailboxID, folderName string) bool {
	root := strings.TrimSpace(a.config().MaildirRoot)
	if root == "" || strings.TrimSpace(mailboxID) == "" || strings.TrimSpace(folderName) == "" {
		return false
	}
	mb, err := a.maildirMailboxByID(ctx, mailboxID)
	if err != nil {
		return false
	}
	base := filepath.Join(root, mb.Domain, mb.LocalPart, "Maildir")
	dir := maildirFolderPath(base, folderName)
	if ok, err := pathIsUnderRoot(base, dir); err != nil || !ok {
		return false
	}
	info, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || !info.IsDir() {
		return false
	}
	// Walk the whole tree: a Maildir++ parent may only contain child folders
	// (e.g. `.外部 · Gmail · [Gmail]/所有邮件`). Ignore Dovecot's own metadata,
	// but any real message file anywhere means the tree is not empty.
	hasData := false
	walkErr := filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		name := info.Name()
		if strings.HasPrefix(name, "dovecot") || name == "maildirfolder" {
			return nil
		}
		hasData = true
		return nil
	})
	return walkErr == nil && !hasData
}

// discoverMaildirFolders adopts folders a mail client created directly on disk.
//
// Maildir++ folders are plain `.Name` directories under the mailbox Maildir, and
// third-party IMAP clients (Thunderbird, Apple Mail, mutt) create them without
// going through our API. Scan targets came only from the folders table, so a
// message moved into such a folder never reached the database: invisible in
// webmail, absent from quota and search, and impossible to delete from the UI.
func (a *App) discoverMaildirFolders(ctx context.Context, mailboxID, base string, known []maildirFolder) ([]maildirFolder, error) {
	entries, err := os.ReadDir(base)
	if err != nil {
		// A missing mailbox directory or a transient read error must not abort the
		// whole sync; the next pass retries.
		if !errors.Is(err, os.ErrNotExist) {
			a.log.Warn("maildir folder discovery failed", "mailbox", mailboxID, "dir", base, "error", err)
		}
		return known, nil
	}
	existing := make(map[string]bool, len(known))
	for _, folder := range known {
		existing[strings.ToLower(strings.TrimPrefix(strings.TrimSpace(folder.Name), "."))] = true
	}
	out := known
	for _, entry := range entries {
		name := entry.Name()
		// cur/new/tmp are the mailbox itself, and dotfiles are Dovecot bookkeeping
		// (dovecot-uidlist, .subscriptions, .dovecot.sieve).
		if !entry.IsDir() || !strings.HasPrefix(name, ".") {
			continue
		}
		name = strings.TrimSpace(strings.TrimPrefix(name, "."))
		if name == "" || strings.HasPrefix(strings.ToLower(name), "dovecot") {
			continue
		}
		// 与 API 建文件夹同一套校验。保留名（已删除/已发送/收件箱…）以前会被
		// 直接 ensureFolder 入库：侧栏多出一个「已删除」，点开却是 400
		// 「文件夹名称与系统文件夹冲突」，里面的邮件在 webmail 永远读不到。
		// 名字规范化后与目录名不一致同样跳过，否则扫描路径会指向不存在的目录。
		normalized, err := normalizeCustomFolderName(name)
		if err != nil || normalized != name {
			if a.maildirSkippedFolders == nil {
				a.maildirSkippedFolders = map[string]bool{}
			}
			key := mailboxID + "\x00" + name
			if !a.maildirSkippedFolders[key] {
				a.maildirSkippedFolders[key] = true
				a.log.Warn("skipping imap-created maildir folder with a reserved or unusable name", "mailbox", mailboxID, "folder", name)
			}
			continue
		}
		// 镜像文件夹名里带 "/"（Gmail 分层标签、Outlook/QQ 子文件夹）时，
		// 磁盘上是 base/.外部 · Gmail · Work/2026 两级目录：顶层
		// `.外部 · Gmail · Work` 并不是任何文件夹，采纳它会在侧栏建出一个
		// 永远空着的幽灵文件夹，删账号后还会残留。子目录里的邮件由已知的
		// 镜像文件夹自己扫描，这里跳过「已知文件夹名的上级目录」。
		//
		// 必须在 existing 检查之前跑：旧版本已经把它写进 known/folders 时，
		// 先命中 existing 就永远不会清理这个幽灵行。
		if maildirFolderIsParentOfKnown(name, known) {
			if a.removeGhostMirrorParentFolder(ctx, mailboxID, name, known) {
				out = filterMaildirFolder(out, name)
			}
			continue
		}
		key := strings.ToLower(name)
		if existing[key] {
			continue
		}
		// 外部 IMAP 镜像目录由账号同步创建，不是 IMAP 客户端新建的个人文件夹。
		// 旧版本删账号时可能留下空目录；这里必须跳过，否则每轮扫描都会把
		// `.External …` / `.外部 · Gmail（旧账号） · …` 重新 ensureFolder 回来。
		// 空目录顺手清掉；非空目录保留，避免误删尚未入库的用户数据。
		if maildirFolderIsExternalMirror(name) {
			if a.externalMirrorMaildirFolderEmpty(ctx, mailboxID, name) {
				a.removeExternalMirrorMaildirDir(ctx, mailboxID, name)
			}
			continue
		}
		id, err := a.ensureFolder(ctx, mailboxID, name)
		if err != nil {
			a.log.Warn("failed to adopt imap-created maildir folder", "mailbox", mailboxID, "folder", name, "error", err)
			continue
		}
		existing[key] = true
		out = append(out, maildirFolder{ID: id, Name: name, Role: strings.ToLower(name)})
	}
	return out, nil
}

// maildirFolderIsParentOfKnown 判断顶层目录名是不是某个已知文件夹的上级路径。
// 只对「已知文件夹名里含 /」这种情况成立——镜像文件夹名由远端名拼接而成，
// Gmail 分层标签（Work/2026）、Outlook/QQ 子文件夹都会带 /，落盘后变成多级
// 目录；客户端自己建的嵌套文件夹在 maildir++ 里是 `.Parent.Child` 扁平名，
// 不会命中这条。
func maildirFolderIsParentOfKnown(name string, known []maildirFolder) bool {
	prefix := strings.ToLower(strings.TrimSpace(name)) + "/"
	if prefix == "/" {
		return false
	}
	for _, folder := range known {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(folder.Name)), prefix) {
			return true
		}
	}
	return false
}

func filterMaildirFolder(items []maildirFolder, name string) []maildirFolder {
	filtered := items[:0]
	for _, folder := range items {
		if !strings.EqualFold(strings.TrimSpace(folder.Name), strings.TrimSpace(name)) {
			filtered = append(filtered, folder)
		}
	}
	return filtered
}

// removeGhostMirrorParentFolder 清掉旧版本错误采纳的「镜像上级目录」行。
// 只删没有邮件、也没有 folder_state 引用的空壳；磁盘目录只用 os.Remove
// （只能删空目录），绝不能 RemoveAll——它的子目录里可能放着真正的嵌套镜像邮件。
func (a *App) removeGhostMirrorParentFolder(ctx context.Context, mailboxID, name string, known []maildirFolder) bool {
	var folderID, folderName string
	for _, folder := range known {
		if strings.EqualFold(strings.TrimSpace(folder.Name), strings.TrimSpace(name)) {
			folderID, folderName = folder.ID, folder.Name
			break
		}
	}
	if folderID == "" {
		return false
	}
	res, err := a.db.ExecContext(ctx, `DELETE FROM folders WHERE id=? AND mailbox_id=? AND NOT EXISTS (SELECT 1 FROM messages WHERE folder_id=?) AND NOT EXISTS (SELECT 1 FROM external_imap_folder_states WHERE local_folder_id=?)`, folderID, mailboxID, folderID, folderID)
	if err != nil {
		a.log.Warn("failed to remove ghost mirror folder row", "folder", folderName, "error", err)
		return false
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return false
	}
	a.removeEmptyExternalMirrorParentDir(ctx, mailboxID, folderName)
	return true
}

func (a *App) removeEmptyExternalMirrorParentDir(ctx context.Context, mailboxID, folderName string) {
	root := strings.TrimSpace(a.config().MaildirRoot)
	if root == "" || strings.TrimSpace(mailboxID) == "" || strings.TrimSpace(folderName) == "" {
		return
	}
	mb, err := a.maildirMailboxByID(ctx, mailboxID)
	if err != nil {
		return
	}
	base := filepath.Join(root, mb.Domain, mb.LocalPart, "Maildir")
	dir := maildirFolderPath(base, folderName)
	if ok, err := pathIsUnderRoot(base, dir); err != nil || !ok {
		return
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		// 非空说明里面还有真正的嵌套镜像文件夹，保留。
		return
	}
}

func (a *App) maildirScanTargets(ctx context.Context, root string, mailboxes []maildirMailbox) ([]maildirScanTarget, error) {
	targets := make([]maildirScanTarget, 0, len(mailboxes)*2)
	for _, mb := range mailboxes {
		base := filepath.Join(root, mb.Domain, mb.LocalPart, "Maildir")
		if mb.Unregistered {
			for _, sub := range []string{"new", "cur"} {
				targets = append(targets, maildirScanTarget{Mailbox: mb, Directory: filepath.Clean(filepath.Join(base, sub))})
			}
			continue
		}
		a.pruneOrphanExternalMirrorFolders(ctx, mb.ID)
		folders, err := a.maildirFolders(ctx, mb.ID)
		if err != nil {
			return nil, err
		}
		folders, err = a.discoverMaildirFolders(ctx, mb.ID, base, folders)
		if err != nil {
			return nil, err
		}
		for _, folder := range folders {
			folderBase := maildirFolderPath(base, folder.Name)
			// folder.Name 来自数据库，外部镜像名还可能带远端 IMAP 的 `/` 和
			// `..`；Join 会把这类名字清洗到 Maildir 之外，随后 ReadDir/Stat
			// 就会扫到别的邮箱的文件。只有收件箱可以等于 base 本身。
			if !strings.EqualFold(strings.TrimSpace(folder.Name), "Inbox") {
				if ok, err := pathIsUnderRoot(base, folderBase); err != nil || !ok {
					a.log.Warn("skipping maildir folder path outside mailbox root", "mailbox", mb.ID, "folder", folder.Name)
					continue
				}
			}
			for _, sub := range []string{"new", "cur"} {
				targets = append(targets, maildirScanTarget{Mailbox: mb, Folder: folder, Directory: filepath.Clean(filepath.Join(folderBase, sub))})
			}
		}
	}
	return targets, nil
}

func statMaildirDirectory(path string) (maildirDirectorySignature, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return maildirDirectorySignature{}, nil
	}
	if err != nil {
		return maildirDirectorySignature{}, err
	}
	if !info.IsDir() {
		return maildirDirectorySignature{}, fmt.Errorf("maildir path is not a directory: %s", path)
	}
	return maildirDirectorySignature{Exists: true, ModTimeNano: info.ModTime().UnixNano(), Size: info.Size()}, nil
}

// knownMaildirFilesInFolders 是 knownMaildirFiles 的范围版：只查指定文件夹。
// 文件夹太多（一次全量扫描）时退回全表，避免拼出几百个占位符。
func (a *App) knownMaildirFilesInFolders(ctx context.Context, folderIDs []string) (map[string]knownMaildirFile, error) {
	if len(folderIDs) == 0 {
		return map[string]knownMaildirFile{}, nil
	}
	if len(folderIDs) > 64 {
		return a.knownMaildirFiles(ctx)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(folderIDs)), ",")
	args := make([]any, 0, len(folderIDs))
	for _, id := range folderIDs {
		args = append(args, id)
	}
	rows, err := a.db.QueryContext(ctx, `SELECT COALESCE(mailbox_id,''),COALESCE(folder_id,''),raw_path,is_read,is_starred FROM messages WHERE raw_path<>'' AND folder_id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	files := map[string]knownMaildirFile{}
	for rows.Next() {
		var path string
		var state knownMaildirFile
		var read, starred int
		if err := rows.Scan(&state.MailboxID, &state.FolderID, &path, &read, &starred); err != nil {
			return nil, err
		}
		state.IsRead = intBool(read)
		state.IsStarred = intBool(starred)
		files[path] = state
	}
	return files, rows.Err()
}

func (a *App) knownMaildirFiles(ctx context.Context) (map[string]knownMaildirFile, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT COALESCE(mailbox_id,''),COALESCE(folder_id,''),raw_path,is_read,is_starred FROM messages WHERE raw_path<>''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	files := map[string]knownMaildirFile{}
	for rows.Next() {
		var path string
		var state knownMaildirFile
		var read, starred int
		if err := rows.Scan(&state.MailboxID, &state.FolderID, &path, &read, &starred); err != nil {
			return nil, err
		}
		state.IsRead = intBool(read)
		state.IsStarred = intBool(starred)
		files[path] = state
	}
	return files, rows.Err()
}

// syncKnownMaildirFileState 同步一个已知文件（路径已在库里）的状态。
// handled 表示这封邮件已被此函数处理完，调用方不必再导入；
// changed 表示库里的标记确实被改写了（需要通知客户端）。
func (a *App) syncKnownMaildirFileState(ctx context.Context, mb maildirMailbox, folder maildirFolder, path string, knownFiles map[string]knownMaildirFile) (handled bool, changed bool, err error) {
	state, ok := knownFiles[path]
	if !ok || state.MailboxID != mb.ID {
		return false, false, nil
	}
	read, starred := maildirFlagsFromPath(path, folder.Name)
	if state.FolderID == folder.ID && state.IsRead == read && state.IsStarred == starred {
		return true, false, nil
	}
	updated, err := a.syncExistingMaildirMessageState(ctx, mb.ID, folder.ID, path, "", read, starred)
	return true, updated, err
}

// maildirDirectoryHasMissingFiles 判断库里属于 folderID 的文件是否已不在磁盘上。
//
// 它只在一个场景被调用：目录 mtime 没变、准备跳过这个目录之前。外部 MUA 在
// 同一时钟 tick 内改名文件时 mtime 不会变，但旧路径会立刻消失——这正是
// 「跳过就会漏掉」的精确信号。文件都在就返回 false，目录照常跳过。
//
// 只查这一个文件夹的行：以前每个「签名未变」的目录都扫一遍 messages 全表，
// 33 个文件夹 → 66 个目录，邮件量上去后每 5 秒固定几百毫秒，还会和 web 请求
// 抢 SQLite 的单连接。catch-all（folder_id/mailbox_id 均为 NULL）另走一条小查询。
func (a *App) maildirDirectoryHasMissingFiles(ctx context.Context, dir, folderID string) (bool, error) {
	prefix := dir + string(filepath.Separator)
	query := `SELECT raw_path FROM messages WHERE folder_id=? AND raw_path<>''`
	args := []any{folderID}
	if folderID == "" {
		query = `SELECT raw_path FROM messages WHERE folder_id IS NULL AND mailbox_id IS NULL AND raw_path<>''`
		args = nil
	}
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return false, err
		}
		if !strings.HasPrefix(path, prefix) {
			continue
		}
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return true, rows.Close()
		}
	}
	return false, rows.Err()
}

func (a *App) maildirMailboxes(ctx context.Context) ([]maildirMailbox, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT m.id,m.address,m.local_part,d.name FROM mailboxes m JOIN domains d ON d.id=m.domain_id WHERE m.status='active' AND d.status='active' ORDER BY m.address`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []maildirMailbox
	for rows.Next() {
		var mb maildirMailbox
		if err := rows.Scan(&mb.ID, &mb.Address, &mb.LocalPart, &mb.Domain); err != nil {
			return nil, err
		}
		out = append(out, mb)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if a.config().CatchAllEnabled {
		domainRows, err := a.db.QueryContext(ctx, `SELECT name FROM domains WHERE status='active' ORDER BY name`)
		if err != nil {
			return nil, err
		}
		defer domainRows.Close()
		for domainRows.Next() {
			var domain string
			if err := domainRows.Scan(&domain); err != nil {
				return nil, err
			}
			out = append(out, maildirMailbox{
				Address:         "__unregistered__@" + domain,
				LocalPart:       "__unregistered__",
				Domain:          domain,
				Unregistered:    true,
				RecipientDomain: domain,
			})
		}
		if err := domainRows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (a *App) syncUnregisteredMaildirFile(ctx context.Context, mb maildirMailbox, path string) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	msg, attachments, err := a.parseMaildirMessage(raw, mb.Address)
	if err != nil {
		return false, err
	}
	recipient := unregisteredRecipientFromMessage(msg, mb.RecipientDomain)
	if recipient == "" {
		recipient = mb.Address
	}
	msg.MailboxID = ""
	msg.FolderID = ""
	msg.RecipientAddr = recipient
	msg.RawPath = path
	if msg.MessageUID == "" {
		msg.MessageUID = newID("uid")
	}
	if msg.MessageID == "" {
		// 用原文哈希做稳定合成 id：MUA 把 new/x 改名成 cur/x:2,S 时，
		// 随机 id 会让同一条消息匹配不到旧行、被当成新邮件再导入一份。
		sum := sha256.Sum256(raw)
		msg.MessageID = fmt.Sprintf("<%x@blue-mail.local>", sum[:16])
	}
	if msg.ReceivedAt.IsZero() {
		msg.ReceivedAt = a.now().UTC()
	}
	if msg.SentAt.IsZero() {
		msg.SentAt = msg.ReceivedAt
	}
	if msg.Snippet == "" {
		msg.Snippet = snippetFrom(msg.BodyText, msg.BodyHTML)
	}
	if exists, err := a.unregisteredMaildirMessageExists(ctx, path, msg.MessageID, msg.RecipientAddr); err != nil {
		return false, err
	} else if exists {
		a.attachUnregisteredMaildirRawPathToExisting(ctx, path, msg.MessageID, msg.RecipientAddr)
		return false, nil
	}
	_, err = a.insertMessage(ctx, msg, attachments)
	return err == nil, err
}

func (a *App) maildirFolders(ctx context.Context, mailboxID string) ([]maildirFolder, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT id,name,role FROM folders WHERE mailbox_id=?`, mailboxID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []maildirFolder
	for rows.Next() {
		var f maildirFolder
		if err := rows.Scan(&f.ID, &f.Name, &f.Role); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func maildirFolderPath(base, folder string) string {
	if strings.EqualFold(folder, "Inbox") {
		return base
	}
	folder = strings.TrimSpace(folder)
	folder = strings.TrimPrefix(folder, ".")
	return filepath.Join(base, "."+folder)
}

// syncMaildirFile 导入（或认领）一个 Maildir 文件。
//
// ok 表示导入了一封新邮件；changedExisting 表示库里已有的行被改写了（flag
// 变更或改名认领）——调用方要据此通知客户端，否则外部 MUA 的改动推不出去。
func (a *App) syncMaildirFile(ctx context.Context, mb maildirMailbox, folder maildirFolder, path string) (ok bool, changedExisting bool, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, false, err
	}
	msg, attachments, err := a.parseMaildirMessage(raw, mb.Address)
	if err != nil {
		return false, false, err
	}
	msg.MailboxID = mb.ID
	msg.FolderID = folder.ID
	msg.IsRead, msg.IsStarred = maildirFlagsFromPath(path, folder.Name)
	msg.RawPath = path
	if msg.MessageUID == "" {
		msg.MessageUID = newID("uid")
	}
	if msg.MessageID == "" {
		// 合成 id 必须只由原文决定：MUA 把 new/x 改名成 cur/x:2,S 时，
		// 随机 id 会让同一封邮件匹配不到旧行、被重复导入并丢掉标签/线程。
		sum := sha256.Sum256(raw)
		msg.MessageID = fmt.Sprintf("<%x@blue-mail.local>", sum[:16])
	}
	if msg.ReceivedAt.IsZero() {
		msg.ReceivedAt = a.now().UTC()
	}
	if msg.SentAt.IsZero() {
		msg.SentAt = msg.ReceivedAt
	}
	if msg.Snippet == "" {
		msg.Snippet = snippetFrom(msg.BodyText, msg.BodyHTML)
	}
	if handled, changed, err := a.handleOwnOrphanedMaildirFile(ctx, mb.ID, folder.ID, path, msg.MessageID, msg.IsRead, msg.IsStarred, raw); err != nil {
		return false, false, err
	} else if handled {
		return false, changed, nil
	}
	if exists, err := a.maildirMessageExists(ctx, mb.ID, folder.ID, path, msg.MessageID); err != nil {
		return false, false, err
	} else if exists {
		changed, err := a.syncExistingMaildirMessageState(ctx, mb.ID, folder.ID, path, msg.MessageID, msg.IsRead, msg.IsStarred)
		return false, changed, err
	}
	if handled, err := a.syncExistingMaildirMessageState(ctx, mb.ID, folder.ID, path, msg.MessageID, msg.IsRead, msg.IsStarred); err != nil {
		return false, false, err
	} else if handled {
		return false, true, nil
	}
	id, err := a.insertMessage(ctx, msg, attachments)
	if err == nil && msg.SpamVerdict {
		// Rspamd 已经把它判成垃圾并投进 Spam；明细写入后统计页的「垃圾判定」
		// 才能反映真实判定量，而不是只有本站黑名单这一条来源。
		a.recordSpamInterception(ctx, id, mb.ID, spamReasonRspamd)
	}
	if err == nil {
		applyControls := strings.EqualFold(folder.Name, "Inbox")
		if strings.EqualFold(folder.Name, "Spam") {
			// LMTP Sieve may file a trusted sender into Spam before the API
			// sees it. Honor the user's whitelist on first import as well;
			// known messages return above, so later manual moves stay put.
			var userID string
			if lookupErr := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mb.ID).Scan(&userID); lookupErr == nil {
				applyControls = a.senderAllowed(ctx, userID, mb.ID, msg.From)
			}
		}
		if applyControls {
			a.applyInboundControls(ctx, id, mb.ID, msg.From, msg.Subject)
		}
	}
	return err == nil, false, err
}

// ownMaildirMessageIDPattern 匹配我们自己的写入路径生成的文件名：
//
//	{nanos}.{mail_xxx}.{header-message-id}:2,FLAGS
//
// 第二段是我们内部的 message id。Dovecot/LMTP 投递的文件名形如
// {epoch}.M{pid}P{port}.{host},S=...，用户手抄的副本也不会带这个段，
// 所以这个匹配足以把「我们自己的残留」和「真正的第二封邮件」分开。
var ownMaildirMessageIDPattern = regexp.MustCompile(`\.(mail_[A-Za-z0-9_-]+)\.`)

// handleOwnOrphanedMaildirFile 处理崩溃窗口留下的副本。
//
// writeRawMessageToMaildirFolder 的顺序是 tmp 写盘 → rename 到 cur/new →
// UPDATE messages.raw_path。进程若死在 rename 之后、UPDATE 之前，磁盘上会多一份
// 内容正确、文件名带我们内部 id 的副本，而库里仍指向旧文件。不识别的话，
// 下一轮同步会把它当新邮件导入，用户看到同一封邮件两遍（
// TestMaildirSyncDoesNotDuplicateOwnOrphanAfterCrash 就是这条）。
//
// 三种情况：库里的文件还在且内容一致 → 删掉副本（DB 是真相，内容没丢）；
// 库里的文件已经不在了 → 认领这份副本；内容不一致 → 留在磁盘上并告警，
// 不导入也不删除（可能是人工恢复的中间状态，不能替用户做决定）。
//
// changed 只在「认领副本并改写了库里的行」时为 true——外部 MUA 给我们自己
// 写出的文件改 flag（:2,S → :2,）走的就是这条路，调用方要据此通知客户端。
func (a *App) handleOwnOrphanedMaildirFile(ctx context.Context, mailboxID, folderID, path, messageID string, read, starred bool, raw []byte) (handled bool, changed bool, err error) {
	match := ownMaildirMessageIDPattern.FindStringSubmatch(filepath.Base(path))
	if len(match) != 2 {
		return false, false, nil
	}
	id := match[1]
	var tracked string
	err = a.db.QueryRowContext(ctx, `SELECT COALESCE(raw_path,'') FROM messages WHERE id=? AND mailbox_id=?`, id, mailboxID).Scan(&tracked)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if tracked == path {
		return false, false, nil
	}
	// 库里的 raw_path 也可能被写脏。任何「拿 DB 路径去 os.Stat/os.ReadFile」的地方
	// 都必须先确认它真的在 Maildir 根下，否则就是一条任意文件读取路径；这里把
	// 根外路径当成「已不存在」处理，改为认领刚刚扫描到的这份副本。
	if tracked != "" {
		ok, rootErr := a.pathIsUnderMaildirRoot(tracked)
		if rootErr != nil {
			return false, false, rootErr
		}
		if !ok {
			a.log.Warn("tracked maildir path is outside the maildir root; adopting the scanned copy", "tracked", tracked, "message", id)
			tracked = ""
		}
	}
	if tracked != "" {
		if _, statErr := os.Stat(tracked); statErr == nil {
			trackedRaw, readErr := os.ReadFile(tracked)
			if readErr != nil {
				return false, false, readErr
			}
			if bytes.Equal(trackedRaw, raw) {
				if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					a.log.Warn("failed to remove duplicated maildir copy", "path", path, "error", removeErr)
				} else {
					a.log.Info("removed duplicated maildir copy left by interrupted write", "path", path, "message", id)
				}
				return true, false, nil
			}
			a.log.Warn("maildir copy with our message id differs from the tracked file; leaving it in place", "path", path, "tracked", tracked, "message", id)
			return true, false, nil
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return false, false, statErr
		}
	}
	// 库指向的文件已经不在了（或这一行还没有文件）：认领这份副本。
	handled, err = a.syncExistingMaildirMessageState(ctx, mailboxID, folderID, path, messageID, read, starred)
	if err != nil {
		return false, false, err
	}
	if handled {
		a.log.Info("adopted maildir copy left by interrupted write", "path", path, "message", id)
	}
	return handled, handled, nil
}

func (a *App) maildirMessageExists(ctx context.Context, mailboxID, folderID, rawPath, messageID string) (bool, error) {
	var count int
	// 只有「同一个文件」或「同一 Message-ID 但还没绑定任何文件的占位行」才算已存在。
	// 同一文件夹里两封不同文件共用 Message-ID（MDA 重复投递、同一个人被两个别名收下、
	// 用户手工复制）是两封邮件，必须各存一份；以前这里把第二封当重复，直接删了磁盘文件。
	err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM messages WHERE mailbox_id=? AND (raw_path=? OR (folder_id=? AND message_id=? AND message_id <> '' AND COALESCE(raw_path,'')=''))`, mailboxID, rawPath, folderID, messageID).Scan(&count)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return count > 0, nil
}

func (a *App) unregisteredMaildirMessageExists(ctx context.Context, rawPath, messageID, recipient string) (bool, error) {
	var count int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM messages WHERE mailbox_id IS NULL AND raw_path=?`, rawPath).Scan(&count); err != nil {
		return false, err
	}
	if count > 0 {
		return true, nil
	}
	if strings.TrimSpace(messageID) == "" {
		return false, nil
	}
	// MUA/MDA 把 new/x 改名成 cur/x:2,S 后路径变了，但仍是同一封邮件。
	// 只认「占位行」或「旧文件已经不在」的行；同 Message-ID 的两个真实
	// 文件（重复投递/手工复制）必须各自保留，不能合并。
	rows, err := a.db.QueryContext(ctx, `SELECT id,COALESCE(raw_path,'') FROM messages WHERE mailbox_id IS NULL AND recipient_addr=? AND message_id=? AND message_id <> ''`, recipient, messageID)
	if err != nil {
		return false, err
	}
	type candidate struct {
		id   string
		path string
	}
	var candidates []candidate
	for rows.Next() {
		var item candidate
		if err := rows.Scan(&item.id, &item.path); err != nil {
			_ = rows.Close()
			return false, err
		}
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, err
	}
	_ = rows.Close()
	now := a.now().UTC().Format(time.RFC3339Nano)
	for _, item := range candidates {
		if item.path != "" {
			// raw_path 是库里的值，历史数据里可能有绝对路径或越界路径；
			// 直接 os.Stat 等于让库内容决定我们去看哪个文件。
			ok, rootErr := a.pathIsUnderMaildirRoot(item.path)
			if rootErr != nil || !ok {
				continue
			}
			if _, statErr := os.Stat(item.path); !os.IsNotExist(statErr) {
				continue
			}
		}
		if _, err := a.db.ExecContext(ctx, `UPDATE messages SET raw_path=?,updated_at=? WHERE id=?`, rawPath, now, item.id); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func (a *App) attachMaildirRawPathToExisting(ctx context.Context, mailboxID, folderID, rawPath, messageID string) {
	if strings.TrimSpace(messageID) == "" || strings.TrimSpace(rawPath) == "" {
		return
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET raw_path=?,updated_at=? WHERE mailbox_id=? AND folder_id=? AND message_id=? AND message_id <> '' AND raw_path=''`,
		rawPath, a.now().UTC().Format(time.RFC3339Nano), mailboxID, folderID, messageID); err != nil {
		a.log.Warn("failed to attach maildir raw path to existing message", "path", rawPath, "error", err)
	}
}

func (a *App) syncExistingMaildirMessageState(ctx context.Context, mailboxID, folderID, rawPath, messageID string, read, starred bool) (bool, error) {
	now := a.now().UTC().Format(time.RFC3339Nano)
	var samePathID, oldFolderID string
	var oldRead, oldStarred int
	var oldModSeq int64
	err := a.db.QueryRowContext(ctx, `SELECT id,COALESCE(folder_id,''),is_read,is_starred,imap_modseq FROM messages WHERE mailbox_id=? AND raw_path=?`, mailboxID, rawPath).Scan(&samePathID, &oldFolderID, &oldRead, &oldStarred, &oldModSeq)
	if err == nil {
		if oldFolderID != folderID {
			if oldFolderID != "" {
				if _, err := a.bumpFolderModSeq(ctx, oldFolderID); err != nil {
					return false, err
				}
			}
			meta, err := a.nextIMAPMetadata(ctx, a.db, folderID)
			if err != nil {
				return false, err
			}
			_, err = a.db.ExecContext(ctx, `UPDATE messages SET folder_id=?,raw_path=?,is_read=?,is_starred=?,imap_uid=?,imap_modseq=?,updated_at=? WHERE id=?`,
				folderID, rawPath, boolInt(read), boolInt(starred), meta.UID, meta.ModSeq, now, samePathID)
			return err == nil, err
		}
		modSeq := oldModSeq
		if oldRead != boolInt(read) || oldStarred != boolInt(starred) {
			modSeq, err = a.bumpFolderModSeq(ctx, folderID)
			if err != nil {
				return false, err
			}
		}
		_, err = a.db.ExecContext(ctx, `UPDATE messages SET raw_path=?,is_read=?,is_starred=?,imap_modseq=CASE WHEN ? > 0 THEN ? ELSE imap_modseq END,updated_at=? WHERE id=?`,
			rawPath, boolInt(read), boolInt(starred), modSeq, modSeq, now, samePathID)
		return err == nil, err
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if strings.TrimSpace(messageID) == "" {
		return false, nil
	}
	type candidate struct {
		ID      string
		RawPath string
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id,raw_path FROM messages WHERE mailbox_id=? AND message_id=? AND message_id <> '' ORDER BY CASE WHEN folder_id=? THEN 0 ELSE 1 END, created_at`, mailboxID, messageID, folderID)
	if err != nil {
		return false, err
	}
	var chosen candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.ID, &c.RawPath); err != nil {
			rows.Close()
			return false, err
		}
		if c.RawPath == "" || c.RawPath == rawPath {
			chosen = c
			break
		}
		ok, err := a.pathIsUnderMaildirRoot(c.RawPath)
		if err != nil {
			rows.Close()
			return false, err
		}
		if !ok {
			// 库里的路径在 Maildir 根外：既不能 stat 也不能读，按「文件已经不在」
			// 处理，认领这次扫描到的文件把行修好。跳过它会让同一封邮件再插一行，
			// 原来的脏行继续留在库里。
			chosen = c
			break
		}
		if _, err := os.Stat(c.RawPath); errors.Is(err, os.ErrNotExist) {
			chosen = c
			break
		} else if err != nil {
			rows.Close()
			return false, err
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	if chosen.ID == "" {
		// 没有可认领的行：交给调用方当作新邮件导入。绝不删磁盘上的文件。
		return false, nil
	}
	var previousFolderID string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(folder_id,'') FROM messages WHERE id=?`, chosen.ID).Scan(&previousFolderID); err != nil {
		return false, err
	}
	if previousFolderID == "" || previousFolderID == folderID {
		// 同一文件夹内改名（外部 MUA 改已读/星标）不是新邮件：保留 uid，只
		// bump modseq，否则 IMAP 客户端把它当新邮件重拉、旧 uid 凭空消失。
		modSeq, err := a.bumpFolderModSeq(ctx, folderID)
		if err != nil {
			return false, err
		}
		_, err = a.db.ExecContext(ctx, `UPDATE messages SET folder_id=?,raw_path=?,is_read=?,is_starred=?,imap_modseq=?,updated_at=? WHERE id=?`, folderID, rawPath, boolInt(read), boolInt(starred), modSeq, now, chosen.ID)
		return err == nil, err
	}
	if _, err := a.bumpFolderModSeq(ctx, previousFolderID); err != nil {
		return false, err
	}
	meta, err := a.nextIMAPMetadata(ctx, a.db, folderID)
	if err != nil {
		return false, err
	}
	_, err = a.db.ExecContext(ctx, `UPDATE messages SET folder_id=?,raw_path=?,is_read=?,is_starred=?,imap_uid=?,imap_modseq=?,updated_at=? WHERE id=?`, folderID, rawPath, boolInt(read), boolInt(starred), meta.UID, meta.ModSeq, now, chosen.ID)
	return err == nil, err
}

// cleanupMissingMaildirMessages removes rows whose Maildir file is gone. It also
// returns the mailboxes it touched, so the resulting sync event only wakes the clients
// that can actually see the deletion.
func (a *App) cleanupMissingMaildirMessages(ctx context.Context, seenFiles, scannedDirs, unscannedDirs map[string]struct{}, fullScan bool) (int, []string, error) {
	if strings.TrimSpace(a.config().MaildirRoot) == "" {
		return 0, nil, nil
	}
	if !fullScan && len(scannedDirs) == 0 {
		return 0, nil, nil
	}
	// 根目录不可读时绝不能往下走：以前挂载丢了/路径配错，os.Stat 对每一封都返回
	// 「不存在」，一轮全量扫描就会把整个邮箱的邮件行和附件文件全删掉。
	if info, err := os.Stat(a.config().MaildirRoot); err != nil || !info.IsDir() {
		a.log.Warn("skip maildir cleanup: maildir root unavailable", "root", a.config().MaildirRoot)
		return 0, nil, nil
	}
	cutoff := a.now().UTC().Add(-5 * time.Minute).Format(time.RFC3339Nano)
	rows, err := a.db.QueryContext(ctx, `SELECT id,mailbox_id,raw_path,COALESCE(folder_id,'') FROM messages WHERE mailbox_id IS NOT NULL AND mailbox_id<>'' AND raw_path<>'' AND updated_at<?`, cutoff)
	if err != nil {
		return 0, nil, err
	}
	type item struct {
		ID        string
		MailboxID string
		RawPath   string
		FolderID  string
	}
	var missing []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.ID, &it.MailboxID, &it.RawPath, &it.FolderID); err != nil {
			rows.Close()
			return 0, nil, err
		}
		ok, err := a.pathIsUnderMaildirRoot(it.RawPath)
		if err != nil {
			rows.Close()
			return 0, nil, err
		}
		if !ok {
			continue
		}
		dir := filepath.Clean(filepath.Dir(it.RawPath))
		if _, bad := unscannedDirs[dir]; bad {
			// 这轮压根没读成这个目录（权限/NFS/挂载），里面所有文件都会
			// 报 ErrNotExist；全量扫描也必须跳过，否则一次抖动清空整个邮箱。
			continue
		}
		if !fullScan {
			if _, scanned := scannedDirs[dir]; !scanned {
				continue
			}
		}
		if _, seen := seenFiles[it.RawPath]; seen {
			continue
		}
		if _, err := os.Stat(it.RawPath); errors.Is(err, os.ErrNotExist) {
			// 文件不在，但要先确认它所在的目录还在：挂载抖动/目录临时不可见时，
			// 整个目录下的文件都会报 ErrNotExist，直接删等于把整箱邮件清空。
			if _, dirErr := os.Stat(filepath.Dir(it.RawPath)); dirErr != nil {
				continue
			}
			missing = append(missing, it)
		} else if err != nil {
			// #45：单个文件 EACCES/EIO 不能中断整轮清理，否则每轮都卡在同一个文件上。
			a.log.Warn("failed to stat maildir message during cleanup", "message", it.ID, "error", err)
			continue
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, nil, err
	}
	if err := rows.Close(); err != nil {
		return 0, nil, err
	}
	mailboxIDs := make([]string, 0, len(missing))
	deleted := 0
	for _, it := range missing {
		// 条件删除：扫描开始到这行之间的几秒里，用户可能刚把这封邮件移动/改名，
		// raw_path 已经变了。以前只按 id 删，会把「已经搬走的活邮件」连附件一起删掉。
		scheduledIDs := a.pendingScheduledSendIDsForDraft(ctx, it.ID)
		res, err := a.db.ExecContext(ctx, `DELETE FROM messages WHERE id=? AND raw_path=?`, it.ID, it.RawPath)
		if err != nil {
			return deleted, mailboxIDs, err
		}
		if changed, _ := res.RowsAffected(); changed == 0 {
			continue
		}
		// DELETE 已经提交：后面即使 bumpModSeq 失败，这封邮件也必须计入本轮
		// 清理结果，否则调用方拿不到它的 mailboxID，客户端收不到删除事件。
		mailboxIDs = append(mailboxIDs, it.MailboxID)
		deleted++
		// 外部导入件：文件消失等价于用户在这台机器上的 IMAP 客户端里删掉了它。
		// 这里必须同时写远端 UID 墓碑并摘掉映射，否则下一轮 prune 会把该文件夹
		// 的 last_uid 归零重扫，同一封信被当成「没导入过」又拉回来（删掉的信
		// 过几秒自己回来），每删一封还会触发一次整文件夹重扫。
		a.recordExternalIMAPDeletion(ctx, it.ID)
		a.cancelScheduledSendIDs(ctx, scheduledIDs, "草稿文件已删除，定时发送已取消")
		a.deleteMessageFiles(ctx, it.ID)
		if it.FolderID != "" {
			if _, err := a.bumpFolderModSeq(ctx, it.FolderID); err != nil {
				return deleted, mailboxIDs, err
			}
		}
	}
	return deleted, mailboxIDs, nil
}

func maildirFlagsFromPath(path, folderName string) (bool, bool) {
	base := filepath.Base(path)
	flags := ""
	hasFlags := false
	for _, sep := range []string{maildirFlagSeparator(), ":2,", "!2,"} {
		if idx := strings.LastIndex(base, sep); idx >= 0 {
			flags = base[idx+len(sep):]
			hasFlags = true
			break
		}
	}
	if hasFlags {
		return strings.ContainsRune(flags, 'S'), strings.ContainsRune(flags, 'F')
	}
	// 没有 `:2,` 信息段 = Maildir 的 new/ 状态，按规范是「未读」。
	// 以前这里用「不在 Inbox 就算已读」兜底，结果任何未读邮件一被规则/手动
	// 移进 Archive、Trash 或自建文件夹，下一轮同步（5 秒内）就被改回已读。
	// 只有 Sent/Drafts 例外：客户端归档的已发件不该在列表里显示成未读。
	return isArchivedOutboundFolder(folderName), false
}

// isArchivedOutboundFolder 判断是否是「放进去就该算已读」的出站文件夹。
func isArchivedOutboundFolder(folderName string) bool {
	switch strings.ToLower(strings.TrimSpace(folderName)) {
	case "sent", "drafts", ".sent", ".drafts":
		return true
	}
	return false
}

func (a *App) attachUnregisteredMaildirRawPathToExisting(ctx context.Context, rawPath, messageID, recipient string) {
	if strings.TrimSpace(messageID) == "" || strings.TrimSpace(rawPath) == "" {
		return
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET raw_path=?,updated_at=? WHERE mailbox_id IS NULL AND recipient_addr=? AND message_id=? AND message_id <> '' AND raw_path=''`,
		rawPath, a.now().UTC().Format(time.RFC3339Nano), recipient, messageID); err != nil {
		a.log.Warn("failed to attach unregistered maildir raw path to existing message", "path", rawPath, "error", err)
	}
}

func unregisteredRecipientFromMessage(msg storedMessage, domain string) string {
	domain = normalizeDomain(domain)
	for _, address := range append(append([]string{}, msg.To...), msg.CC...) {
		address = normalizeEmail(address)
		if strings.HasSuffix(address, "@"+domain) {
			return address
		}
	}
	return ""
}

func (a *App) parseMaildirMessage(raw []byte, fallbackTo string) (storedMessage, []AttachmentInput, error) {
	m, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return storedMessage{}, nil, err
	}
	subject := decodeMIMEHeader(m.Header.Get("Subject"))
	if strings.TrimSpace(subject) == "" {
		subject = "(no subject)"
	}
	from, fromName := firstAddressParts(m.Header.Get("From"))
	to := addressList(m.Header.Get("To"))
	cc := addressList(m.Header.Get("Cc"))
	bcc := addressList(m.Header.Get("Bcc"))
	if len(to) == 0 && len(bcc) == 0 {
		// A private Bcc-only draft carries "undisclosed-recipients:;" on the wire;
		// adding the mailbox owner here would silently copy them on the next send.
		to = []string{fallbackTo}
	}
	sentAt := parseMailDate(m.Header.Get("Date"))
	parsed := &parsedMail{}
	if err := parseMailPart(textproto.MIMEHeader(m.Header), m.Body, parsed); err != nil {
		return storedMessage{}, nil, err
	}
	if parsed.DroppedParts > 0 && a.log != nil {
		a.log.Warn("dropped oversized or undecodable MIME parts", "count", parsed.DroppedParts, "limit_bytes", maxMIMEPartBytes)
	}
	bodyHTML := a.policy.Sanitize(parsed.HTML)
	bodyText := parsed.Text
	if strings.TrimSpace(bodyHTML) != "" && looksLikeStyleSheet(bodyText) {
		// 某些邮件把 CSS 塞进 text/plain；从干净 HTML 重新取正文，
		// 否则摘要/列表/Telegram 都会显示样式代码。
		bodyText = htmlToPlainText(bodyHTML)
	}
	if strings.TrimSpace(bodyText) == "" {
		bodyText = stripTags(bodyHTML)
	}
	if strings.TrimSpace(bodyHTML) == "" && strings.TrimSpace(bodyText) != "" {
		bodyHTML = "<p>" + htmlEscape(bodyText) + "</p>"
	}
	receivedAt := a.now().UTC()
	if !sentAt.IsZero() {
		// Date 头完全由发件人控制。直接拿它当收件时间，等于让外部决定列表排序：
		// 写一个 2099 年的日期就能把自己永久钉在收件箱顶部。过去的时间保留
		// （邮件确实可能是几小时前发出的），未来的钳到当前时刻。
		receivedAt = sentAt
		if receivedAt.After(a.now().UTC()) {
			receivedAt = a.now().UTC()
		}
	}
	return storedMessage{
		MessageUID:     newID("uid"),
		MessageID:      strings.TrimSpace(m.Header.Get("Message-Id")),
		ThreadID:       "",
		InReplyTo:      strings.TrimSpace(m.Header.Get("In-Reply-To")),
		ReplyTo:        strings.TrimSpace(m.Header.Get("Reply-To")),
		References:     strings.TrimSpace(m.Header.Get("References")),
		Subject:        subject,
		From:           from,
		FromName:       fromName,
		To:             to,
		CC:             cc,
		BCC:            bcc,
		SentAt:         sentAt,
		ReceivedAt:     receivedAt,
		Snippet:        snippetFrom(bodyText, bodyHTML),
		BodyText:       bodyText,
		BodyHTML:       bodyHTML,
		IsRead:         false,
		Authentication: parseMailAuthentication(textproto.MIMEHeader(m.Header)),
		SpamVerdict:    messageJudgedSpamHeader(m.Header.Get("X-Spam-Status")),
	}, parsed.Attachments, nil
}

func parseMailPart(header textproto.MIMEHeader, body io.Reader, parsed *parsedMail) error {
	partsRemaining := maxMIMEParts
	return parseMailPartDepth(header, body, parsed, 0, &partsRemaining)
}

func parseMailPartDepth(header textproto.MIMEHeader, body io.Reader, parsed *parsedMail, depth int, partsRemaining *int) error {
	if depth >= maxMIMEMultipartDepth {
		return nil
	}
	contentType := header.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType == "" {
		mediaType = "text/plain"
	}
	if strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return nil
		}
		mr := multipart.NewReader(body, boundary)
		for *partsRemaining > 0 {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			*partsRemaining = *partsRemaining - 1
			if err := parseMailPartDepth(part.Header, part, parsed, depth+1, partsRemaining); err != nil {
				return err
			}
		}
		return nil
	}
	decoded, decodeErr := io.ReadAll(io.LimitReader(transferReader(header.Get("Content-Transfer-Encoding"), body), maxMIMEPartBytes+1))
	if len(decoded) > maxMIMEPartBytes || (decodeErr != nil && len(decoded) == 0) {
		// 超长/无法解码的部件不进入正文或附件列表；继续解析其它部件，但要计数留痕。
		parsed.DroppedParts++
		return nil
	}
	contentID := normalizeContentID(header.Get("Content-ID"))
	filename := partFilename(header)
	disposition := ""
	if dispValue, _, dispErr := mime.ParseMediaType(header.Get("Content-Disposition")); dispErr == nil {
		// ParseMediaType 的第一个返回值就是 disposition 本身（attachment/inline），
		// 不是 params 里的键。
		disposition = strings.ToLower(strings.TrimSpace(dispValue))
	}
	mediaTypeLower := strings.ToLower(mediaType)
	// 正文判定不能只看 filename/name=：营销邮件常给 text/html 部件带 name= 或
	// `inline; filename=`，旧逻辑把它当附件，正文随即变成空白。只有显式
	// `Content-Disposition: attachment` 的文本才算附件。
	isBody := (mediaTypeLower == "text/html" || mediaTypeLower == "text/plain") && disposition != "attachment"
	if isBody {
		if decodeErr != nil && len(decoded) == 0 {
			return nil
		}
		switch mediaTypeLower {
		case "text/html":
			if parsed.HTML == "" {
				parsed.HTML = decodeMIMEBody(decoded, params["charset"])
			}
		case "text/plain":
			if parsed.Text == "" {
				parsed.Text = decodeMIMEBody(decoded, params["charset"])
			}
		}
		return nil
	}
	if filename == "" && (strings.HasPrefix(mediaTypeLower, "text/") || len(decoded) == 0) {
		// 没有文件名、不是附件的文本/空部件：不是正文也不是可下载内容。
		return nil
	}
	if decodeErr != nil {
		// 单个部件 base64 坏掉不该让整封邮件永不入库（用户会完全看不到这封信）。
		// 附件跳过，正文已在上面按可读部分保留。
		return nil
	}
	if filename == "" {
		filename = "attachment.bin"
	}
	parsed.Attachments = append(parsed.Attachments, AttachmentInput{
		Filename:       filename,
		ContentType:    mediaType,
		ContentID:      contentID,
		decodedContent: decoded,
		contentDecoded: true,
	})
	return nil
}

func decodeMIMEBody(body []byte, charset string) string {
	if strings.TrimSpace(charset) == "" || strings.EqualFold(strings.TrimSpace(charset), "utf-8") || strings.EqualFold(strings.TrimSpace(charset), "us-ascii") {
		return string(body)
	}
	reader, err := charsetReader(charset, bytes.NewReader(body))
	if err != nil {
		return string(body)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		return string(body)
	}
	return string(decoded)
}

func transferReader(encoding string, r io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, r)
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	default:
		return r
	}
}

// sanitizeAttachmentFilename 同时挡 / 和 \\：Windows 上反斜杠是分隔符，
// 只过 filepath.Base 会把 "..\\..\\x" 原样留下。
// 另外按字节截断：文件名来自发件人，超过文件系统 NAME_MAX 会让落盘失败，
// 连带整封邮件入库回滚（webmail 里那封信直接消失）。
const maxAttachmentFilenameBytes = 200

func sanitizeAttachmentFilename(name string) string {
	name = strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	// 去掉所有控制字符（CR/LF/TAB 等）与 Unicode 双向控制符，防止伪造日志行和伪装扩展名（BUG-001/010/026/033）。
	name = strings.Map(func(r rune) rune {
		switch {
		case r < 0x20, r == 0x7f, r >= 0x80 && r < 0xa0:
			return -1
		case r == 0x061c, r == 0x200e, r == 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	name = filepath.Base(name)
	if name == "." || name == ".." || name == "" {
		return "attachment.bin"
	}
	return truncateAttachmentFilename(name, maxAttachmentFilenameBytes)
}

// truncateAttachmentFilename 按字节截断但保留扩展名，并保证结果仍是合法 UTF-8，
// 避免在多字节字符中间切开后 Dovecot/客户端看到乱码名。
func truncateAttachmentFilename(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	ext := filepath.Ext(name)
	if len(ext) > 16 || len(ext) >= limit {
		ext = ""
	}
	prefix := name[:limit-len(ext)]
	for len(prefix) > 0 && !utf8.ValidString(prefix) {
		prefix = prefix[:len(prefix)-1]
	}
	if prefix == "" {
		return "attachment" + ext
	}
	return prefix + ext
}

func partFilename(header textproto.MIMEHeader) string {
	if _, params, err := mime.ParseMediaType(header.Get("Content-Disposition")); err == nil {
		if name := strings.TrimSpace(params["filename"]); name != "" {
			return sanitizeAttachmentFilename(decodeMIMEHeader(name))
		}
	}
	if _, params, err := mime.ParseMediaType(header.Get("Content-Type")); err == nil {
		if name := strings.TrimSpace(params["name"]); name != "" {
			return sanitizeAttachmentFilename(decodeMIMEHeader(name))
		}
	}
	return ""
}

// normalizeContentID 把 Content-ID 头部规范成可直接与正文 cid: 比较的形式：
// 去掉 RFC 2045 允许的尖括号与空白，只保留第一个 token，并限制长度。
func normalizeContentID(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "<") {
		if end := strings.Index(value, ">"); end > 0 {
			value = value[1:end]
		}
	} else if fields := strings.Fields(value); len(fields) > 0 {
		value = fields[0]
	}
	value = strings.TrimSpace(value)
	if runes := []rune(value); len(runes) > 512 {
		value = string(runes[:512])
	}
	return value
}

// normalizeAddressHeader 只规范域的大小写，local part 原样保留。入库时套用
// normalizeEmail 会把 RFC 5322 合法的字符删掉（o'brien → obrien、引号地址
// 丢引号），显示和回复都会指向错误的人；那些规则只适合本系统自己的邮箱名。
func normalizeAddressHeader(value string) string {
	value = strings.TrimSpace(value)
	at := strings.LastIndex(value, "@")
	if at <= 0 {
		return value
	}
	return value[:at] + "@" + normalizeDomain(value[at+1:])
}

func firstAddressParts(value string) (string, string) {
	items, err := netmail.ParseAddressList(value)
	if err != nil || len(items) == 0 {
		// ParseAddressList failed — attempt RFC 2047 decode on the raw header,
		// then retry parsing. This handles non-standard From headers where
		// encoded words (e.g. =?UTF-8?B?…?=) cause the initial parse to fail.
		decoded := decodeMIMEHeader(value)
		items, err = netmail.ParseAddressList(decoded)
		if err != nil || len(items) == 0 {
			// Still unparseable: return the decoded value and try to extract
			// a display name from the decoded string.
			email, name := splitNameAndEmail(decoded)
			return normalizeAddressHeader(email), strings.TrimSpace(name)
		}
	}
	item := items[0]
	// Decode item.Name individually so that non-UTF-8 charsets (e.g. GBK,
	// Shift_JIS) are handled by our CharsetReader, while the address list
	// structure is parsed from the raw header (avoiding commas/semicolons
	// inside decoded display names breaking the parser).
	return normalizeAddressHeader(item.Address), strings.TrimSpace(decodeMIMEHeader(item.Name))
}

// decodeMIMEHeader decodes all RFC 2047 encoded words (=?charset?encoding?data?=)
// in the given header value. Falls back to the original value on any error.
// Supports non-UTF-8 charsets (e.g. GBK, GB2312, Shift_JIS) via x/text.
// Per RFC 2047 §6.2, linear whitespace between adjacent encoded words is
// stripped before decoding.
func decodeMIMEHeader(value string) string {
	if !strings.Contains(value, "=?") {
		return value
	}
	// RFC 2047 §6.2: ignore whitespace between adjacent encoded words.
	collapsed := adjacentEncodedWordSpaceRe.ReplaceAllString(value, "$1$2")
	decoder := &mime.WordDecoder{
		CharsetReader: charsetReader,
	}
	decoded, err := decoder.DecodeHeader(collapsed)
	if err != nil {
		return value
	}
	return decoded
}

// adjacentEncodedWordSpaceRe matches whitespace between two adjacent RFC 2047
// encoded words. Per RFC 2047 §6.2, this whitespace must be ignored when
// displaying the header.
var adjacentEncodedWordSpaceRe = regexp.MustCompile(`(\?=)\s+(=\?)`)

// charsetReader converts a non-UTF-8 charset stream into UTF-8 using x/text encodings.
func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	charset = strings.ToLower(strings.TrimSpace(charset))
	if charset == "utf-8" || charset == "us-ascii" {
		return input, nil
	}
	// IANA lists GB2312 but x/text has no decoder for that entry. GBK is
	// compatible with GB2312 and also handles GBK bytes mislabeled as GB2312.
	switch charset {
	case "gb2312", "csgb2312", "euc-cn":
		charset = "gbk"
	}
	enc, err := ianaindex.IANA.Encoding(charset)
	if err != nil {
		return nil, fmt.Errorf("unsupported charset %q: %w", charset, err)
	}
	if enc == nil || enc == encoding.Nop || enc == encoding.Replacement {
		return nil, fmt.Errorf("unsupported charset %q", charset)
	}
	return enc.NewDecoder().Reader(input), nil
}

// splitNameAndEmail attempts to extract a display name and email address from
// a string like "Display Name <user@example.com>" or plain "user@example.com".
func splitNameAndEmail(value string) (string, string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", ""
	}
	// Try "Name <email>" pattern
	if idx := strings.LastIndex(value, "<"); idx >= 0 {
		email := strings.TrimSpace(strings.Trim(value[idx+1:], "> "))
		name := strings.TrimSpace(strings.Trim(value[:idx], `" `))
		if strings.Contains(email, "@") {
			return email, name
		}
	}
	// Plain email or unknown format
	if strings.Contains(value, "@") {
		return value, ""
	}
	return value, ""
}

func addressList(value string) []string {
	items, err := netmail.ParseAddressList(value)
	if err != nil || len(items) == 0 {
		// ParseAddressList failed — attempt RFC 2047 decode, then retry.
		decoded := decodeMIMEHeader(value)
		items, err = netmail.ParseAddressList(decoded)
		if err != nil || len(items) == 0 {
			return nil
		}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, normalizeAddressHeader(item.Address))
	}
	return out
}

func parseMailDate(value string) time.Time {
	if strings.TrimSpace(value) == "" {
		return time.Time{}
	}
	if t, err := netmail.ParseDate(value); err == nil {
		return t.UTC()
	}
	return time.Time{}
}
