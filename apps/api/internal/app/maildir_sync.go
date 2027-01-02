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
	"iter"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	netmail "net/mail"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	htmlcharset "golang.org/x/net/html/charset"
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

type mimeSelection uint8

const (
	mimeFullMessage mimeSelection = iota
	mimeHTMLOnly
	mimeHTMLWithCID
)

type parsedMail struct {
	selection                     mimeSelection
	textIncomplete                bool
	htmlIncomplete                bool
	Text                          string
	HTML                          string
	Attachments                   []AttachmentInput
	discardedAlternativeResources []string
	// DroppedParts 记录超长或解码失败的部件数；正文仍可保留可读片段。
	DroppedParts int
}

const maildirFullScanEvery = 20

const (
	// 外部邮件的 MIME 结构完全不可信。限制嵌套深度和部件总数，避免
	// multipart 递归持续占用栈和内存；单个部件的读取也单独设上限。
	maxMIMEMultipartDepth = 10
	maxMIMEParts          = 1000
	maxMIMEPartBytes      = 64 << 20
	// Per-part limits alone allow a single message to retain up to 64 GiB of
	// decoded attachments. Cap aggregate decoded data before storing it in memory.
	maxMIMEMessageBytes = 128 << 20
	// Allow for transfer encoding and headers while bounding the raw file read.
	maxMaildirRawMessageBytes = 2 * maxMIMEMessageBytes
)

var errMaildirRawMessageTooLarge = errors.New("maildir message exceeds raw size limit")

func readMaildirRawMessage(root *os.Root, rel string, limit int64) ([]byte, error) {
	file, err := openMaildirMessage(root, rel)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readMaildirRawFile(file, limit)
}

func readMaildirRawFile(file *os.File, limit int64) ([]byte, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errMaildirMessageNotRegular
	}
	return readMaildirRawBytes(file, info.Size(), limit)
}

func readMaildirRawBytes(r io.Reader, size, limit int64) ([]byte, error) {
	if size > limit {
		return nil, errMaildirRawMessageTooLarge
	}
	// ReadFrom needs MinRead bytes free for the final EOF probe. Stat is only
	// a capacity hint: a delivery can still shrink or grow after the check.
	var raw bytes.Buffer
	raw.Grow(int(min(size, maxMaildirRawMessageBytes)) + bytes.MinRead + 1)
	n, err := raw.ReadFrom(io.LimitReader(r, limit+1))
	if n > limit {
		return nil, errMaildirRawMessageTooLarge
	}
	return raw.Bytes(), err
}

func (a *App) readMaildirImportFile(mb maildirMailbox, path string) ([]byte, error) {
	file, err := a.openMaildirImportFile(mb, path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readMaildirRawFile(file, maxMaildirRawMessageBytes)
}

// 复核解析时读到的原文。逐块比较，避免大邮件在认领时再分配一份完整原文。
func (a *App) verifyMaildirCopy(mb maildirMailbox, path string, raw []byte) error {
	file, err := a.openMaildirImportFile(mb, path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errMaildirMessageNotRegular
	}
	changed := errors.New("maildir copy changed during scan")
	if info.Size() != int64(len(raw)) {
		return changed
	}
	var buf [32 << 10]byte
	for chunk := range slices.Chunk(raw, len(buf)) {
		if _, err := io.ReadFull(file, buf[:len(chunk)]); err != nil {
			return err
		}
		if !bytes.Equal(buf[:len(chunk)], chunk) {
			return changed
		}
	}
	if n, err := file.Read(buf[:1]); err != io.EOF || n != 0 {
		return changed
	}
	return nil
}

func (a *App) openMaildirImportFile(mb maildirMailbox, path string) (*os.File, error) {
	base := strings.TrimSpace(a.config().MaildirRoot)
	mailboxRel := ""
	if base == "" {
		// Standalone callers can import a file directly without a configured worker.
		base = filepath.Dir(path)
	} else if mb.Domain != "" && mb.LocalPart != "" {
		mailboxRel = filepath.Join(mb.Domain, mb.LocalPart, "Maildir")
		if !filepath.IsLocal(mailboxRel) || filepath.Base(mb.Domain) != mb.Domain || filepath.Base(mb.LocalPart) != mb.LocalPart || mb.Domain == ".." || mb.LocalPart == ".." {
			return nil, errMaildirPathOutsideRoot
		}
	}
	base, err := filepath.Abs(base)
	if err != nil {
		return nil, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(filepath.Join(base, mailboxRel), path)
	if err != nil {
		return nil, err
	}
	if rel == "." || !filepath.IsLocal(rel) {
		return nil, errMaildirPathOutsideRoot
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if mailboxRel != "" {
		root, err = root.OpenRoot(mailboxRel)
		if err != nil {
			return nil, err
		}
		defer root.Close()
	}
	return openMaildirMessage(root, rel)
}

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
			a.maildirHealth.markWorkerWaiting(lastRun)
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
		// Audience lookup still needs a live connection after a canceled scan.
		publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		a.publishSyncEventForCounts(publishCtx, counts)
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
	targets, directorySnapshots, err := a.maildirScanTargets(ctx, root, mailboxes)
	if err != nil {
		return maildirSyncCounts{}, err
	}
	// 来回切换根目录写法也需要重扫，不能复用上一次同名目录的旧签名。
	if a.maildirDirs == nil || a.maildirScanRoot != root {
		a.maildirDirs = make(map[string]maildirDirectorySignature)
		a.maildirScanRoot = root
	}
	a.maildirRuns++
	fullScan := a.maildirRuns == 1 || a.maildirRuns%maildirFullScanEvery == 0
	type pendingDirectory struct {
		target    maildirScanTarget
		signature maildirDirectorySignature
	}
	pending := make([]pendingDirectory, 0, len(targets))
	unchanged := make(map[maildirCheck]bool)
	unscannedDirs := make(map[string]struct{})
	counts := maildirSyncCounts{}
	var directoryErr error
	for _, target := range targets {
		select {
		case <-ctx.Done():
			return counts, ctx.Err()
		default:
		}
		counts.DirectoriesChecked++
		signature, err := statMaildirDirectory(target.Directory)
		if !target.Mailbox.Unregistered {
			directorySnapshots[target.Mailbox.ID][target.Directory] = signature
		}
		if err != nil {
			// 单个目录 stat 失败后继续检查其他邮箱，最后报告本轮不完整。
			a.log.Warn("maildir directory stat failed", "dir", target.Directory, "error", err)
			if directoryErr == nil {
				directoryErr = fmt.Errorf("stat maildir directory %s: %w", target.Directory, err)
			}
			// 目录 stat 失败时也不能让本轮的 cleanup 动它：文件 stat 可能报
			// ErrNotExist 而父目录仍可见，那样会把活邮件当成已删除。
			unscannedDirs[target.Directory] = struct{}{}
			delete(a.maildirDirs, target.Directory)
			continue
		}
		if previous, known := a.maildirDirs[target.Directory]; !fullScan && known && previous == signature {
			unchanged[maildirCheck{target.Folder.ID, target.Directory}] = true
		}
		pending = append(pending, pendingDirectory{target: target, signature: signature})
	}
	if len(unchanged) > 0 {
		if err := a.checkMaildirFiles(ctx, unchanged, targets); err != nil {
			return counts, err
		}
		// 保持原扫描顺序，目录签名变化或查到文件消失时才重扫。
		pending = slices.DeleteFunc(pending, func(item pendingDirectory) bool {
			return unchanged[maildirCheck{item.target.Folder.ID, item.target.Directory}]
		})
	}
	// Only put a directory back in the cache after finishing its scan. An
	// interrupted full scan can otherwise leave even an old signature valid.
	for _, item := range pending {
		delete(a.maildirDirs, item.target.Directory)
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
	var catchAllDirs []string
	for _, item := range pending {
		if item.target.Mailbox.Unregistered {
			catchAllDirs = append(catchAllDirs, item.target.Directory)
		}
	}
	if len(catchAllDirs) > 0 {
		// catch-all 邮件没有 folder_id，单独按待扫描的目录取已知路径。
		query, args := a.catchAllPathsSQL(catchAllDirs, false)
		rows, err := a.db.QueryContext(ctx, query, args...)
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
	aliases, err := maildirScanAliases(root, knownFiles)
	if err != nil {
		return counts, err
	}
	seenFiles := make(map[string]struct{}, len(knownFiles))
	scannedDirs := make(map[string]string, len(pending))
	type failedImportKey struct{ mailboxID, name string }
	failedImports := make(map[failedImportKey][]string)
	for _, item := range pending {
		if err := ctx.Err(); err != nil {
			return counts, err
		}
		target := item.target
		dir := target.Directory
		scannedDirs[dir] = target.Mailbox.ID
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			// 单个目录读不了（权限、NFS 抖动、目录被删）不能让整轮同步失败，
			// 更不能把它算作「已扫过」——否则 cleanup 会把里面所有邮件当成
			// 磁盘上已消失而删掉。
			delete(scannedDirs, dir)
			unscannedDirs[dir] = struct{}{}
			delete(a.maildirDirs, dir)
			a.log.Warn("skip unreadable maildir directory", "dir", dir, "error", err)
			if directoryErr == nil {
				directoryErr = fmt.Errorf("read maildir directory %s: %w", dir, err)
			}
			continue
		}
		counts.DirectoriesScanned++
		retryMove := false
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return counts, err
			}
			if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			seenFiles[path] = struct{}{}
			counts.FilesScanned++
			stored := aliases[path]
			handled, changed, err := a.syncKnownMaildirFileState(ctx, target.Mailbox, target.Folder, path, stored, knownFiles)
			if err != nil {
				if err := ctx.Err(); err != nil {
					return counts, err
				}
				if stored != "" {
					retryMove = true
				}
				counts.recordFileError(fmt.Sprintf("%s: %v", path, err))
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
			if target.Mailbox.Unregistered {
				ok, err := a.syncUnregisteredMaildirFile(ctx, target.Mailbox, path)
				if err != nil {
					if err := ctx.Err(); err != nil {
						return counts, err
					}
					counts.recordFileError(fmt.Sprintf("%s: %v", path, err))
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
			ok, changedExisting, err := a.syncMaildirFile(ctx, target.Mailbox, target.Folder, path)
			if err != nil {
				if err := ctx.Err(); err != nil {
					return counts, err
				}
				counts.recordFileError(fmt.Sprintf("%s: %v", path, err))
				// 新文件已找到，认领失败时不能把消失的旧路径当成外部删除。
				// 只保护相关候选，并强制下一轮重扫目标目录，否则源目录
				// 会先因缺文件而重扫，目标目录却因签名未变被跳过。
				var moveErr *maildirMoveSyncError
				if errors.As(err, &moveErr) {
					seenFiles[moveErr.previousPath] = struct{}{}
					for _, candidate := range moveErr.otherCandidates {
						seenFiles[candidate.RawPath] = struct{}{}
					}
					retryMove = true
				} else if name := maildirUniqueName(path); name != "" {
					// 打开文件或解析 MIME 失败时尚未查到旧行。记下不随标记变化的文件名。
					key := failedImportKey{target.Mailbox.ID, name}
					failedImports[key] = append(failedImports[key], dir)
				}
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
		if !retryMove && after == item.signature {
			a.maildirDirs[dir] = after
		} else {
			delete(a.maildirDirs, dir)
		}
	}
	if len(failedImports) > 0 {
		// 客户端改名后若新文件暂时不可读，不能把旧路径消失当成删除。
		// 只保护同一邮箱内可能被改名的行，其他坏文件仍由周期性全扫重试。
		for path, state := range knownFiles {
			if _, seen := seenFiles[path]; seen || state.MailboxID == "" {
				continue
			}
			dirs := failedImports[failedImportKey{state.MailboxID, maildirUniqueName(path)}]
			if len(dirs) == 0 {
				continue
			}
			seenFiles[path] = struct{}{}
			for _, dir := range dirs {
				delete(a.maildirDirs, dir)
			}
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
	for _, detail := range backfillErrors {
		counts.recordFileError(detail)
	}
	cleaned, cleanedMailboxIDs, err := a.cleanupMissingMaildirMessages(ctx, seenFiles, scannedDirs, unscannedDirs, fullScan, directorySnapshots)
	// cleanup 可能已经提交了部分 DELETE 才报错，这些删除同样要计数并通知
	// 客户端，否则界面会一直显示已经不存在的邮件。
	counts.Cleaned += cleaned
	for _, mailboxID := range cleanedMailboxIDs {
		counts.markMailbox(mailboxID)
	}
	return counts, errors.Join(directoryErr, err, backfillErr)
}

// legacyExternalMirrorFolderPattern matches mirror names written before .134:
// "External <account key> <remote-folder hash>". A name match alone does not prove ownership.
var legacyExternalMirrorFolderPattern = regexp.MustCompile(`^External [A-Za-z0-9_-]+ [0-9a-f]{12}(/|$)`)

func maildirFolderIsExternalMirror(name string) bool {
	name = strings.TrimSpace(name)
	return strings.HasPrefix(name, "外部 · ") || legacyExternalMirrorFolderPattern.MatchString(name)
}

// 按批读取扫描目标。已入库的空目录可能是用户自建的，即使名字与镜像完全相同、
// 磁盘目录还不存在也要保留。外部账号清理由删除流程根据实际映射处理。
func (a *App) maildirScanFolders(ctx context.Context, mailboxes []maildirMailbox) (map[string][]maildirFolder, error) {
	ids := make([]any, 0, len(mailboxes))
	for _, mb := range mailboxes {
		if !mb.Unregistered {
			ids = append(ids, mb.ID)
		}
	}
	byMailbox := make(map[string][]maildirFolder, len(ids))
	for batch := range slices.Chunk(ids, 128) {
		rows, err := a.db.QueryContext(ctx, `SELECT f.mailbox_id,f.id,f.name,f.role
			FROM folders f WHERE f.mailbox_id IN (?`+strings.Repeat(",?", len(batch)-1)+") ORDER BY f.mailbox_id,f.name", batch...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var mailboxID string
			var f maildirFolder
			if err := rows.Scan(&mailboxID, &f.ID, &f.Name, &f.Role); err != nil {
				rows.Close()
				return nil, err
			}
			byMailbox[mailboxID] = append(byMailbox[mailboxID], f)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return byMailbox, nil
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
	_, empty := emptyMaildirEntries(dir)
	return empty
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
	// ReadDir 只列出顶层目录。一次记录带 / 的已知路径的首段，避免每个
	// 目录都遍历全部文件夹并反复转换大小写。Maildir++ 的 Parent.Child 仍是扁平名。
	parents := make(map[string]bool)
	for _, folder := range known {
		key := strings.ToLower(strings.TrimSpace(folder.Name))
		existing[strings.TrimPrefix(key, ".")] = true
		if parent, _, nested := strings.Cut(key, "/"); nested && parent != "" {
			parents[parent] = true
		}
	}
	out := known
	for _, entry := range entries {
		name := entry.Name()
		// Maildir++ folders are dot directories, unlike cur/new/tmp and files such as .subscriptions.
		if !entry.IsDir() || !strings.HasPrefix(name, ".") {
			continue
		}
		name = strings.TrimSpace(strings.TrimPrefix(name, "."))
		key := strings.ToLower(name)
		if name == "" {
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
		// 嵌套镜像的上级路径不应被新采纳，但同名的既有本地目录仍需扫描。
		if parents[key] || existing[key] {
			continue
		}
		// Dovecot also stores metadata here. Accept names like "Dovecot Notes"
		// only when the folder has an actual message directory, even if empty.
		if strings.HasPrefix(key, "dovecot") && !hasMaildirMessageDirectory(filepath.Join(base, entry.Name())) {
			continue
		}
		// 外部 IMAP 镜像目录由账号同步创建，不是 IMAP 客户端新建的个人文件夹。
		// 旧版本删账号时可能留下空目录；这里必须跳过，否则每轮扫描都会把
		// `.External …` / `.外部 · Gmail（旧账号） · …` 重新 ensureFolder 回来。
		// 空目录顺手清掉；非空目录保留，避免误删尚未入库的用户数据。
		if maildirFolderIsExternalMirror(name) {
			if a.externalMirrorMaildirFolderEmpty(ctx, mailboxID, name) {
				a.removeMaildirFolderIfEmpty(mailboxID, name)
			}
			continue
		}
		id, err := a.ensureFolder(ctx, mailboxID, name)
		if err != nil {
			a.log.Warn("failed to adopt imap-created maildir folder", "mailbox", mailboxID, "folder", name, "error", err)
			continue
		}
		existing[key] = true
		out = append(out, maildirFolder{ID: id, Name: name, Role: key})
	}
	return out, nil
}

func hasMaildirMessageDirectory(folder string) bool {
	for _, sub := range []string{"cur", "new"} {
		if info, err := os.Lstat(filepath.Join(folder, sub)); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

func (a *App) maildirScanTargets(ctx context.Context, root string, mailboxes []maildirMailbox) ([]maildirScanTarget, map[string]map[string]maildirDirectorySignature, error) {
	byMailbox, err := a.maildirScanFolders(ctx, mailboxes)
	if err != nil {
		return nil, nil, err
	}
	targets := make([]maildirScanTarget, 0, len(mailboxes)*2)
	snapshots := make(map[string]map[string]maildirDirectorySignature, len(mailboxes))
	for _, mb := range mailboxes {
		base := filepath.Join(root, mb.Domain, mb.LocalPart, "Maildir")
		if mb.Unregistered {
			for _, sub := range []string{"new", "cur"} {
				targets = append(targets, maildirScanTarget{Mailbox: mb, Directory: filepath.Clean(filepath.Join(base, sub))})
			}
			continue
		}
		// Snapshot the parent before listing folders. A client can create a new
		// destination outside the selected new/cur directories during this scan.
		signature, err := statMaildirDirectory(base)
		if err != nil {
			a.log.Warn("maildir folder discovery stat failed", "mailbox", mb.ID, "dir", base, "error", err)
		}
		snapshots[mb.ID] = map[string]maildirDirectorySignature{base: signature}
		folders, err := a.discoverMaildirFolders(ctx, mb.ID, base, byMailbox[mb.ID])
		if err != nil {
			return nil, nil, err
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
	return targets, snapshots, nil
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

// SQLite 的 catch-all 唯一路径索引按二进制排序。只查询目录分隔符对应的
// 半开区间，避免每个变化的目录都读入其它域的历史路径。大范围扫描和
// 使用路径哈希索引的数据库保留一次全查，避免生成过长的参数列表。
func (a *App) catchAllPathsSQL(dirs []string, checkUnchanged bool) (string, []any) {
	columns, where := "raw_path", " WHERE mailbox_id IS NULL AND raw_path<>''"
	if checkUnchanged {
		columns = "'',raw_path"
		where += " AND folder_id IS NULL"
	}
	if len(dirs) == 0 || len(dirs) > 128 || a.config().DBDriver != databaseDriverSQLite {
		return "SELECT " + columns + " FROM messages" + where, nil
	}
	// Catch-all 没有 folder_id。扫描待处理目录时同时查另一种路径写法，
	// 在解析 MIME 和匹配占位行之前找回已知文件。缓存命中时无需额外范围。
	if !checkUnchanged {
		if cwd, err := os.Getwd(); err == nil {
			dirs = slices.Clone(dirs)
			for _, dir := range dirs {
				if !filepath.IsAbs(dir) {
					dirs = append(dirs, filepath.Join(cwd, dir))
				} else if rel, err := filepath.Rel(cwd, dir); err == nil {
					dirs = append(dirs, rel)
				}
			}
		}
	}
	args := make([]any, 0, len(dirs)*2)
	for _, dir := range dirs {
		args = append(args, dir+string(filepath.Separator), dir+string(filepath.Separator+1))
	}
	ranges := strings.TrimSuffix(strings.Repeat("(?,?),", len(dirs)), ",")
	return "WITH dirs(lo,hi) AS (VALUES " + ranges + ") SELECT " + columns + " FROM dirs CROSS JOIN messages ON raw_path>=dirs.lo AND raw_path<dirs.hi" + where, args
}

// 仅在根目录写法切换时建立扫描路径到原路径的映射，避免每次扫描都为每封
// 邮件额外保存一个路径。已存在两种写法的历史数据优先精确命中，不合并行。
func maildirScanAliases(root string, files map[string]knownMaildirFile) (map[string]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	var aliases map[string]string
	absRoot := filepath.IsAbs(root)
	base, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	for path := range files {
		if filepath.IsAbs(path) == absRoot {
			continue
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(base, abs)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		key := filepath.Join(root, rel)
		if _, exists := files[key]; !exists {
			if aliases == nil {
				aliases = make(map[string]string)
			}
			aliases[key] = path
		}
	}
	return aliases, nil
}

// 扫描目录多时分批绑定文件夹 ID。增量扫描也可能超过 64 个文件夹，
// 不能因此把未扫描邮箱和 catch-all 的全部原文路径载入内存。
func (a *App) knownMaildirFilesInFolders(ctx context.Context, folderIDs []string) (map[string]knownMaildirFile, error) {
	files := make(map[string]knownMaildirFile)
	for batch := range slices.Chunk(folderIDs, 128) {
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := a.db.QueryContext(ctx, `SELECT COALESCE(mailbox_id,''),folder_id,raw_path,is_read,is_starred
			FROM messages WHERE raw_path<>'' AND folder_id IN (?`+strings.Repeat(",?", len(batch)-1)+")", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var path string
			var state knownMaildirFile
			var read, starred int
			if err := rows.Scan(&state.MailboxID, &state.FolderID, &path, &read, &starred); err != nil {
				rows.Close()
				return nil, err
			}
			state.IsRead = intBool(read)
			state.IsStarred = intBool(starred)
			files[path] = state
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// syncKnownMaildirFileState 同步一个已知文件（路径已在库里）的状态。
// handled 表示这封邮件已被此函数处理完，调用方不必再导入；
// changed 表示库里的标记确实被改写了（需要通知客户端）。
func (a *App) syncKnownMaildirFileState(ctx context.Context, mb maildirMailbox, folder maildirFolder, path, stored string, knownFiles map[string]knownMaildirFile) (handled bool, changed bool, err error) {
	if stored == "" {
		stored = path
	}
	state, ok := knownFiles[stored]
	if !ok || state.MailboxID != mb.ID {
		return false, false, nil
	}
	read, starred := maildirFlagsFromPath(path, folder.Name)
	if stored != path {
		old, err := a.maildirCandidateByPath(ctx, mb, stored)
		if err != nil {
			return true, false, err
		}
		defer a.lockMaildirMessage(old.ID)()
		changed, err := a.syncMaildirPathAliasLocked(ctx, old, mb, folder.ID, path, read, starred)
		return true, changed, err
	}
	if mb.Unregistered || (state.FolderID == folder.ID && state.IsRead == read && state.IsStarred == starred) {
		return true, false, nil
	}
	msg := storedMessage{MailboxID: mb.ID, FolderID: folder.ID, RawPath: path, IsRead: read, IsStarred: starred}
	updated, err := a.syncExistingMaildirMessageState(ctx, mb, &msg, nil, nil)
	return true, updated, err
}

type maildirCheck struct {
	folderID, dir string
}

// 外部客户端在同一时钟刻度内改名时，目录签名可能不变。按文件夹成批查询，
// new 和 cur 共用一遍路径扫描。发现缺失后从可跳过的目录中移除，继续核对其它目录。
func (a *App) checkMaildirFiles(ctx context.Context, unchanged map[maildirCheck]bool, targets []maildirScanTarget) error {
	// 跨文件夹移动也可能命中目录签名缓存。即使源文件夹的 new 和 cur 都已
	// 排入扫描，只要邮箱内仍有跳过的目录，就要检查源路径是否消失。
	cached := map[string][]maildirCheck{}
	var catchAllDirs []string
	active := make(map[maildirCheck]bool, len(targets))
	for _, target := range targets {
		key := maildirCheck{target.Folder.ID, target.Directory}
		active[key] = true
		if target.Mailbox.Unregistered && unchanged[key] {
			catchAllDirs = append(catchAllDirs, target.Directory)
		}
		if unchanged[key] && a.maildirDirs[key.dir].Exists && !target.Mailbox.Unregistered {
			cached[target.Mailbox.ID] = append(cached[target.Mailbox.ID], key)
		}
	}
	owners := map[string]string{}
	var ids []any
	for _, target := range targets {
		id := target.Folder.ID
		if _, seen := owners[id]; seen {
			continue
		}
		if !unchanged[maildirCheck{id, target.Directory}] && len(cached[target.Mailbox.ID]) == 0 {
			continue
		}
		owners[id] = target.Mailbox.ID
		if id != "" {
			ids = append(ids, id)
		}
	}
	check := func(query string, args ...any) error {
		rows, err := a.db.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var folderID, path string
			if err := rows.Scan(&folderID, &path); err != nil {
				return err
			}
			key := maildirCheck{folderID, filepath.Dir(path)}
			mailbox := owners[folderID]
			if !active[key] || (!unchanged[key] && len(cached[mailbox]) == 0) {
				continue
			}
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				delete(unchanged, key)
				// 客户端跨目录移动时还可能重命名文件。按邮箱重扫已有目录，
				// 让正常认领流程在 cleanup 之前按 Message-ID 和文件名匹配。
				for _, dest := range cached[mailbox] {
					delete(unchanged, dest)
				}
				delete(cached, mailbox)
			}
		}
		return rows.Err()
	}
	for batch := range slices.Chunk(ids, 128) {
		if err := check(`SELECT folder_id,raw_path FROM messages WHERE raw_path<>'' AND folder_id IN (?`+strings.Repeat(",?", len(batch)-1)+")", batch...); err != nil {
			return err
		}
	}
	if len(catchAllDirs) > 0 {
		query, args := a.catchAllPathsSQL(catchAllDirs, true)
		return check(query, args...)
	}
	return nil
}

func (a *App) maildirMailboxes(ctx context.Context) ([]maildirMailbox, error) {
	// Keep only a bounded count from the previous successful read. Returned
	// rows always have their own storage, and an empty result allocates none.
	const maxCapacityHint = 16 * 1024
	capacityHint := int(a.maildirMailboxCount.Load())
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
		if out == nil && capacityHint > 0 {
			out = make([]maildirMailbox, 0, capacityHint)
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
			if out == nil && capacityHint > 0 {
				out = make([]maildirMailbox, 0, capacityHint)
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
	a.maildirMailboxCount.Store(int64(min(len(out), maxCapacityHint)))
	return out, nil
}

func (a *App) syncUnregisteredMaildirFile(ctx context.Context, mb maildirMailbox, path string) (bool, error) {
	raw, err := a.readMaildirImportFile(mb, path)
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
	if exists, err := a.unregisteredMaildirMessageExists(ctx, &msg); err != nil {
		return false, err
	} else if exists {
		return false, nil
	}
	_, err = a.insertMessage(ctx, msg, attachments)
	return err == nil, err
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
	raw, err := a.readMaildirImportFile(mb, path)
	if err != nil {
		return false, false, err
	}
	// 尚未填写收件人的草稿不能套用入站邮件的地址回退，否则下次发送会多投给自己。
	fallbackTo := mb.Address
	if strings.EqualFold(folder.Name, "Drafts") || strings.EqualFold(folder.Role, "drafts") {
		fallbackTo = ""
	}
	msg, attachments, err := a.parseMaildirMessage(raw, fallbackTo)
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
	if handled, changed, err := a.handleOwnOrphanedMaildirFile(ctx, mb, folder.ID, path, msg.MessageID, msg.IsRead, msg.IsStarred, raw); err != nil {
		return false, false, err
	} else if handled {
		return false, changed, nil
	}
	// 路径、占位行和改名候选由同一次匹配决定。没有可认领的行才导入新副本。
	if handled, err := a.syncExistingMaildirMessageState(ctx, mb, &msg, attachments, raw); err != nil {
		return false, false, err
	} else if handled {
		return false, true, nil
	}
	// 仅新邮件使用接收时间补全缺失的 Date，避免改名核对时比较两次扫描的时间。
	if msg.SentAt.IsZero() {
		msg.SentAt = msg.ReceivedAt
	}
	if msg.Snippet == "" {
		msg.Snippet = snippetFrom(msg.BodyText, msg.BodyHTML)
	}
	id, err := a.insertMessage(ctx, msg, attachments)
	if err == nil && msg.SpamVerdict {
		// 保留 Rspamd 判定原因，供「邮件拦截」统计汇总。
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
			if strings.EqualFold(folder.Name, "Inbox") {
				a.maybeReplyVacation(ctx, id, msg, mb.Address, "")
			}
		}
	}
	return err == nil, false, err
}

// ownMaildirMessageIDPattern 匹配我们自己的写入路径生成的文件名：
//
//	{nanos}.{mail_xxx}.{header-message-id}:2,FLAGS
//
// 只认时间戳紧随的第二段。客户端复制时可能在原名之前加自己的投递标识，
// 后缀里保留的内部 ID 不能用作清理副本的依据。
var ownMaildirMessageIDPattern = regexp.MustCompile(`^[0-9]+\.(mail_[A-Za-z0-9_-]+)\.`)

// 本地投递任务按 local-<内部 ID> 写稳定文件名，允许随后由客户端添加标志。
var localDeliveryMaildirIDPattern = regexp.MustCompile(`^local-(mail_[A-Za-z0-9_-]{22})(?:[!:]2,.*)?$`)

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
func (a *App) handleOwnOrphanedMaildirFile(ctx context.Context, mb maildirMailbox, folderID, path, messageID string, read, starred bool, raw []byte) (handled bool, changed bool, err error) {
	mailboxID := mb.ID
	name := filepath.Base(path)
	match := ownMaildirMessageIDPattern.FindStringSubmatch(name)
	if match == nil && strings.HasPrefix(name, "local-") {
		match = localDeliveryMaildirIDPattern.FindStringSubmatch(name)
	}
	if len(match) != 2 {
		return false, false, nil
	}
	id := match[1]
	// 写入方先 rename 再更新 raw_path。必须等它提交后再判断哪份是副本，
	// 否则可能把刚发布的新原文当作重复文件删除。
	defer a.lockMaildirMessage(id)()
	var old maildirSyncCandidate
	var headerID string
	err = a.db.QueryRowContext(ctx, `SELECT id,COALESCE(folder_id,''),raw_path,imap_uid,imap_modseq,is_read,is_starred,message_id
 FROM messages WHERE id=? AND mailbox_id=?`, id, mailboxID).Scan(&old.ID, &old.FolderID, &old.RawPath, &old.UID, &old.ModSeq, &old.Read, &old.Starred, &headerID)
	if errors.Is(err, sql.ErrNoRows) {
		// 等锁期间整封邮件可能已删除，不能用扫描时缓存的原文把它重新导入。
		if _, statErr := os.Stat(path); statErr != nil {
			return true, false, statErr
		}
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	tracked := old.RawPath
	if sameMaildirPath(tracked, path) {
		if tracked != path {
			changed, err = a.syncMaildirPathAliasLocked(ctx, old, mb, folderID, path, read, starred)
			return true, changed, err
		}
		if old.FolderID == folderID && old.Read == boolInt(read) && old.Starred == boolInt(starred) {
			return true, false, nil
		}
		changed, err = a.applyMaildirSyncCandidateLocked(ctx, old, mailboxID, folderID, path, read, starred)
		return true, changed, err
	}
	// 认领和清理都必须在锁内复核扫描到的原文。两份文件沿用导入时的邮箱范围、
	// 普通文件检查和大小上限，不能用另一个邮箱的同内容文件作为删除依据。
	if tracked != "" {
		ok, rootErr := a.pathIsUnderMaildirRoot(tracked)
		if rootErr != nil {
			return true, false, rootErr
		}
		if ok {
			trackedRaw, readErr := a.readMaildirImportFile(mb, tracked)
			switch {
			case errors.Is(readErr, os.ErrNotExist), errors.Is(readErr, errMaildirPathOutsideRoot):
				// 旧文件已丢失或路径不属于本邮箱，继续认领本次扫描到的文件。
			case readErr != nil:
				return true, false, readErr
			case !bytes.Equal(trackedRaw, raw):
				a.log.Warn("maildir copy with our message id differs from the tracked file; leaving it in place", "path", path, "tracked", tracked, "message", id)
				return true, false, nil
			default:
				if err := a.verifyMaildirCopy(mb, path, raw); err != nil {
					return true, false, err
				}
				if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					a.log.Warn("failed to remove duplicated maildir copy", "path", path, "error", removeErr)
				} else {
					a.log.Info("removed duplicated maildir copy left by interrupted write", "path", path, "message", id)
				}
				return true, false, nil
			}
		}
	}
	// RFC Message-ID 可以重复。文件名已经确定内部 ID，不能再按头字段
	// 查找第一封缺失的邮件，否则会把路径和标记写给同一邮箱的另一封信。
	if headerID != "" && headerID != messageID {
		err = errors.New("maildir copy has a different Message-ID")
	} else if err = a.verifyMaildirCopy(mb, path, raw); err == nil {
		changed, err = a.applyMaildirSyncCandidateLocked(ctx, old, mailboxID, folderID, path, read, starred)
	}
	if err != nil && old.RawPath != "" {
		err = &maildirMoveSyncError{previousPath: old.RawPath, err: err}
	}
	if changed {
		a.log.Info("adopted maildir copy left by interrupted write", "path", path, "message", id)
	}
	return true, changed, err
}

// new/x → cur/x:2,S 只改了目录和标志。多封同 Message-ID 的邮件同时改名时，
// 优先按不变的文件名部分认领，避免把正文和标签关联到另一封原文。
func maildirUniqueName(path string) string {
	if path == "" {
		return ""
	}
	name, _, _, _ := splitMaildirName(filepath.Base(path))
	return name
}

func (a *App) unregisteredMaildirMessageExists(ctx context.Context, msg *storedMessage) (bool, error) {
	rawPath, messageID := msg.RawPath, msg.MessageID
	var count int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM messages WHERE mailbox_id IS NULL AND raw_path<>'' AND raw_path=?`, rawPath).Scan(&count); err != nil {
		return false, err
	}
	if count > 0 {
		return true, nil
	}
	if strings.TrimSpace(messageID) == "" {
		return false, nil
	}
	// 与 missingCatchAllRecipients 一致，允许不同发件人向同一收件人投递相同的 Message-ID。
	const identity = "mailbox_id IS NULL AND recipient_addr=? AND message_id=? AND from_addr=?"
	recipient, sender := msg.RecipientAddr, validUTF8(msg.From)
	// MUA/MDA 把 new/x 改名成 cur/x:2,S 后路径变了，但仍是同一封邮件。
	// 只认「占位行」或「旧文件已经不在」的行；同 Message-ID 的两个真实
	// 文件（重复投递/手工复制）必须各自保留，不能合并。
	rows, err := a.db.QueryContext(ctx, `SELECT id,COALESCE(raw_path,'') FROM messages
 WHERE `+identity+` AND message_id <> ''`, recipient, messageID, sender)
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
	name := maildirUniqueName(rawPath)
	// 同一原文的另一种路径写法优先于占位行和仅同名的改名候选。
	if i := slices.IndexFunc(candidates, func(c candidate) bool {
		return sameMaildirPath(c.path, rawPath)
	}); i >= 0 {
		candidates = candidates[i : i+1]
	} else if i := slices.IndexFunc(candidates, func(c candidate) bool {
		return name != "" && maildirUniqueName(c.path) == name
	}); i > 0 {
		match := candidates[i]
		copy(candidates[1:i+1], candidates[:i])
		candidates[0] = match
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	for _, item := range candidates {
		if item.path != "" {
			// raw_path 是库里的值，历史数据里可能有绝对路径或越界路径；
			// 直接 os.Stat 等于让库内容决定我们去看哪个文件。
			ok, rootErr := a.pathIsUnderMaildirRoot(item.path)
			if rootErr != nil {
				return false, rootErr
			}
			if !ok {
				continue
			}
			if _, statErr := os.Stat(item.path); statErr == nil && !sameMaildirPath(item.path, rawPath) {
				continue
			} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
				return false, statErr
			}
		}
		// 同一收件人可能有多个相同 Message-ID 的占位行。只认领一个，且不能
		// 覆盖查询后已绑定的路径。更新落空时交给下轮扫描重新匹配。
		result, err := a.db.ExecContext(ctx, `UPDATE messages SET raw_path=?,updated_at=?
 WHERE id=? AND `+identity+` AND raw_path=?`, rawPath, now, item.id, recipient, messageID, sender, item.path)
		if err != nil {
			return false, err
		}
		if n, err := result.RowsAffected(); err != nil {
			return false, err
		} else if n != 1 {
			return false, sql.ErrNoRows
		}
		return true, nil
	}
	return false, nil
}

func (a *App) maildirCandidateByPath(ctx context.Context, mb maildirMailbox, path string) (maildirSyncCandidate, error) {
	// 显式排除空路径，使 SQLite 能用 (mailbox_id,raw_path) 部分唯一索引。
	var chosen maildirSyncCandidate
	if mb.Unregistered {
		err := a.db.QueryRowContext(ctx, `SELECT id,raw_path FROM messages WHERE mailbox_id IS NULL AND raw_path<>'' AND raw_path=?`, path).Scan(&chosen.ID, &chosen.RawPath)
		return chosen, err
	}
	err := a.db.QueryRowContext(ctx, `SELECT id,COALESCE(folder_id,''),raw_path,imap_uid,imap_modseq,is_read,is_starred FROM messages WHERE mailbox_id=? AND raw_path<>'' AND raw_path=?`, mb.ID, path).Scan(&chosen.ID, &chosen.FolderID, &chosen.RawPath, &chosen.UID, &chosen.ModSeq, &chosen.Read, &chosen.Starred)
	return chosen, err
}

func (a *App) syncExistingMaildirMessageState(ctx context.Context, mb maildirMailbox, msg *storedMessage, attachments []AttachmentInput, raw []byte) (bool, error) {
	mailboxID, folderID, rawPath, messageID := mb.ID, msg.FolderID, msg.RawPath, msg.MessageID
	chosen, err := a.maildirCandidateByPath(ctx, mb, rawPath)
	if err == nil {
		return a.applyMaildirSyncCandidate(ctx, chosen, mb, msg, attachments, raw)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if strings.TrimSpace(messageID) == "" {
		return false, nil
	}
	// 空路径只允许同目录的本地邮件参与内容比对，避免挪走草稿或并入外部镜像。
	// 带内部 ID 的投递和崩溃恢复已在 handleOwnOrphanedMaildirFile 中处理。
	rows, err := a.db.QueryContext(ctx, `SELECT id,COALESCE(folder_id,''),raw_path,imap_uid,imap_modseq,is_read,is_starred FROM messages
 WHERE mailbox_id=? AND message_id=? AND message_id <> ''
 AND (raw_path<>'' OR (folder_id=? AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=messages.id)))
 ORDER BY CASE WHEN folder_id=? THEN 0 ELSE 1 END, created_at`, mailboxID, messageID, folderID, folderID)
	if err != nil {
		return false, err
	}
	name := maildirUniqueName(rawPath)
	var candidates []maildirSyncCandidate
	for rows.Next() {
		var c maildirSyncCandidate
		if err := rows.Scan(&c.ID, &c.FolderID, &c.RawPath, &c.UID, &c.ModSeq, &c.Read, &c.Starred); err != nil {
			rows.Close()
			return false, err
		}
		if sameMaildirPath(c.RawPath, rawPath) {
			chosen = c
			break
		}
		missing, err := a.maildirSourceMissing(c.RawPath)
		if err != nil {
			rows.Close()
			return false, err
		}
		if !missing {
			continue
		}
		if name != "" && maildirUniqueName(c.RawPath) == name {
			chosen = c
			break
		}
		// 站内投递已入库但还未写盘时，同 Message-ID 的文件也可能是另一封来信。
		c.localPlaceholder = c.RawPath == ""
		c.checkContent = true
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	if chosen.ID == "" {
		if len(candidates) == 0 {
			return false, nil
		}
		chosen, err = a.selectMaildirContentMatch(ctx, candidates, msg, attachments)
		if err == nil && chosen.ID == "" {
			// 多条旧记录的内容相同，不能任意继承其中一封的标签。
			err = a.verifyMaildirCopy(mb, rawPath, raw)
		}
		if err != nil {
			// 尚不能确定哪条旧路径对应当前文件，留到下一轮重新核对。
			return false, &maildirMoveSyncError{previousPath: candidates[0].RawPath, otherCandidates: candidates[1:], err: err}
		}
		if chosen.ID == "" {
			return false, nil
		}
	}
	changed, err := a.applyMaildirSyncCandidate(ctx, chosen, mb, msg, attachments, raw)
	if err != nil && chosen.RawPath != "" && chosen.RawPath != rawPath {
		return false, &maildirMoveSyncError{previousPath: chosen.RawPath, err: err}
	}
	return changed, err
}

type maildirMoveSyncError struct {
	previousPath    string
	otherCandidates []maildirSyncCandidate
	err             error
}

func (e *maildirMoveSyncError) Error() string { return e.err.Error() }
func (e *maildirMoveSyncError) Unwrap() error { return e.err }

type maildirSyncCandidate struct {
	ID, FolderID, RawPath string
	UID, ModSeq           int64
	Read, Starred         int
	localPlaceholder      bool
	checkContent          bool
}

// 占位行和旧路径已消失的邮件中，只有内容唯一匹配的行可以沿用原 ID 和标签。
// 游标已关闭，每次只持有一把邮件锁。写回前仍在选中行的锁内复核内容和路径。
func (a *App) selectMaildirContentMatch(ctx context.Context, candidates []maildirSyncCandidate, msg *storedMessage, attachments []AttachmentInput) (maildirSyncCandidate, error) {
	var match maildirSyncCandidate
	for i, c := range candidates {
		// 只剩一个可能的候选时，直接留给写回前的比对，避免重复读取正文和附件。
		if i == len(candidates)-1 && match.ID == "" {
			return c, nil
		}
		unlock := a.lockMaildirMessage(c.ID)
		same, err := a.maildirContentMatches(ctx, c, msg, attachments)
		unlock()
		if err != nil {
			return maildirSyncCandidate{}, err
		}
		if same {
			if match.ID != "" {
				return maildirSyncCandidate{}, nil
			}
			match = c
		}
	}
	return match, nil
}

// 占位行和根目录外的历史脏路径都允许修复，绝不访问根目录外的文件。
func (a *App) maildirSourceMissing(path string) (bool, error) {
	if path == "" {
		return true, nil
	}
	ok, err := a.pathIsUnderMaildirRoot(path)
	if err != nil {
		return false, err
	}
	if !ok {
		return true, nil
	}
	_, err = os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	return false, err
}

// 只有无法按文件名确定身份时才读取旧正文。复用本轮已经解析的 MIME，
// 忽略文件夹、标志和接收时间等会随移动或扫描变化的字段。
func (a *App) maildirContentMatches(ctx context.Context, old maildirSyncCandidate, msg *storedMessage, attachments []AttachmentInput) (bool, error) {
	row := a.db.QueryRowContext(ctx, `SELECT `+storedMessageColumns+`,reply_to,in_reply_to,msg_references,has_attachments
 FROM messages WHERE id=? AND mailbox_id=? AND raw_path=?`, old.ID, msg.MailboxID, old.RawPath)
	var saved storedMessage
	var hasAttachments int
	if err := scanStoredMessage(row, &saved, &saved.ReplyTo, &saved.InReplyTo, &saved.References, &hasAttachments); err != nil {
		return false, err
	}
	if saved.MessageID != msg.MessageID || saved.Subject != validUTF8(msg.Subject) ||
		saved.From != validUTF8(msg.From) || saved.FromName != validUTF8(msg.FromName) ||
		!slices.Equal(saved.To, msg.To) || !slices.Equal(saved.CC, msg.CC) || !slices.Equal(saved.BCC, msg.BCC) ||
		saved.ReplyTo != validUTF8(msg.ReplyTo) || saved.InReplyTo != validUTF8(msg.InReplyTo) || saved.References != validUTF8(msg.References) ||
		(!msg.SentAt.IsZero() && !saved.SentAt.Truncate(time.Second).Equal(msg.SentAt)) ||
		intBool(hasAttachments) != (len(attachments) > 0) {
		return false, nil
	}
	// 本地写出的纯文本邮件在解析时会补出 HTML，反向也可能从 HTML 提取纯文本。
	text, html := validUTF8(msg.BodyText), validUTF8(msg.BodyHTML)
	if saved.BodyText != text || saved.BodyHTML != html {
		oldText, oldHTML := maildirMessageBodies(saved.BodyText, saved.BodyHTML)
		if oldText != text || oldHTML != html {
			return false, nil
		}
	}
	if len(attachments) == 0 {
		return true, nil
	}
	return a.maildirAttachmentsMatch(ctx, old.ID, attachments)
}

// 附件没有可靠的入库顺序。同名、等长的附件按内容摘要计数，避免反复读取同一文件。
func (a *App) maildirAttachmentsMatch(ctx context.Context, id string, attachments []AttachmentInput) (bool, error) {
	type key struct {
		name, mediaType, cid string
		size                 int64
		digest               [sha256.Size]byte
	}
	type storedFile struct {
		key
		path string
	}
	rows, err := a.db.QueryContext(ctx, `SELECT filename,content_type,COALESCE(content_id,''),size_bytes,storage_path FROM attachments WHERE message_id=?`, id)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	files := make([]storedFile, 0, len(attachments))
	for rows.Next() {
		var f storedFile
		if err := rows.Scan(&f.name, &f.mediaType, &f.cid, &f.size, &f.path); err != nil {
			return false, err
		}
		files = append(files, f)
	}
	if err := rows.Err(); err != nil || len(files) != len(attachments) {
		return false, err
	}
	want := make(map[key]int, len(attachments))
	var remaining int64
	for _, att := range attachments {
		data, err := att.contentBytes()
		if err != nil {
			return false, err
		}
		k := key{name: sanitizeAttachmentFilename(att.Filename), mediaType: safeOutboundAttachmentContentType(att.ContentType), cid: att.ContentID, size: int64(len(data))}
		if len(files) == 1 {
			if files[0].key != k {
				return false, nil
			}
			same, err := a.attachmentFileMatchesBytes(files[0].path, data)
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return same, err
		}
		k.digest = sha256.Sum256(data)
		want[k]++
		remaining += k.size
	}
	root := filepath.Join(a.config().DataDir, "attachments")
	buf := make([]byte, 32<<10)
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if f.size < 0 || f.size > remaining {
			return false, nil
		}
		file, _, err := openRegularMailFile(root, f.path)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		h := sha256.New()
		n, err := io.CopyBuffer(h, io.LimitReader(file, f.size+1), buf)
		file.Close()
		if err != nil || n != f.size {
			return false, err
		}
		h.Sum(f.digest[:0])
		if want[f.key] == 0 {
			return false, nil
		}
		want[f.key]--
		remaining -= n
	}
	return true, nil
}

// 必须先关闭候选行游标再拿邮件锁，否则持锁的写入方可能正在等 SQLite 的唯一连接。
// 锁内复核扫描文件，写回时核对选中时的状态，避免覆盖并发移动或标记。
func (a *App) applyMaildirSyncCandidate(ctx context.Context, old maildirSyncCandidate, mb maildirMailbox, msg *storedMessage, attachments []AttachmentInput, raw []byte) (bool, error) {
	defer a.lockMaildirMessage(old.ID)()
	if old.RawPath != msg.RawPath {
		if sameMaildirPath(old.RawPath, msg.RawPath) {
			_, err := a.syncMaildirPathAliasLocked(ctx, old, mb, msg.FolderID, msg.RawPath, msg.IsRead, msg.IsStarred)
			return err == nil, err
		}
		// 仅凭 Message-ID 不能把新信绑定到旧正文。
		same := true
		if old.checkContent {
			var err error
			same, err = a.maildirContentMatches(ctx, old, msg, attachments)
			if err != nil {
				return false, err
			}
		}
		// 等锁或比对附件期间原文件可能因写入回滚而恢复，目标也可能被替换。
		if err := a.verifyMaildirCopy(mb, msg.RawPath, raw); err != nil {
			return false, err
		}
		missing, err := a.maildirSourceMissing(old.RawPath)
		if err != nil {
			return false, err
		}
		if !missing {
			return false, errors.New("maildir source reappeared during scan")
		}
		if !same {
			return false, nil
		}
	}
	return a.applyMaildirSyncCandidateLocked(ctx, old, mb.ID, msg.FolderID, msg.RawPath, msg.IsRead, msg.IsStarred)
}

// 根目录写法改变不会产生新的邮件版本。持有消息锁时从同一邮箱打开两条路径，
// 只有目录项和文件身份都一致才改写 raw_path，不触发移动、收信规则或通知。
func (a *App) syncMaildirPathAliasLocked(ctx context.Context, old maildirSyncCandidate, mb maildirMailbox, folderID, path string, read, starred bool) (bool, error) {
	if !sameMaildirPath(old.RawPath, path) {
		return false, errors.New("maildir path changed during scan")
	}
	stat := func(name string) (os.FileInfo, error) {
		file, err := a.openMaildirImportFile(mb, name)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return file.Stat()
	}
	source, err := stat(old.RawPath)
	if err != nil {
		return false, err
	}
	target, err := stat(path)
	if err != nil {
		return false, err
	}
	if !source.Mode().IsRegular() || !os.SameFile(source, target) {
		return false, errors.New("maildir file changed during scan")
	}
	var result sql.Result
	if mb.Unregistered {
		result, err = a.db.ExecContext(ctx, `UPDATE messages SET raw_path=? WHERE id=? AND mailbox_id IS NULL AND raw_path=?`, path, old.ID, old.RawPath)
	} else if old.FolderID != folderID || old.Read != boolInt(read) || old.Starred != boolInt(starred) {
		return a.applyMaildirSyncCandidateLocked(ctx, old, mb.ID, folderID, path, read, starred)
	} else {
		result, err = a.db.ExecContext(ctx, `UPDATE messages SET raw_path=?
 WHERE id=? AND mailbox_id=? AND folder_id=? AND raw_path=? AND imap_uid=? AND imap_modseq=? AND is_read=? AND is_starred=?`,
			path, old.ID, mb.ID, folderID, old.RawPath, old.UID, old.ModSeq, old.Read, old.Starred)
	}
	if err != nil {
		return false, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return false, err
	} else if n != 1 {
		return false, sql.ErrNoRows
	}
	return false, nil
}

func (a *App) applyMaildirSyncCandidateLocked(ctx context.Context, old maildirSyncCandidate, mailboxID, folderID, path string, read, starred bool) (bool, error) {
	if _, err := os.Stat(path); err != nil {
		return false, err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	meta := imapMetadata{UID: old.UID, ModSeq: old.ModSeq}
	if old.FolderID != folderID {
		if _, err := a.bumpFolderModSeqWithDB(ctx, tx, old.FolderID); err != nil {
			return false, err
		}
		meta, err = a.nextIMAPMetadata(ctx, tx, mailboxID, folderID)
	} else if old.RawPath != path || old.Read != boolInt(read) || old.Starred != boolInt(starred) {
		// 同一文件夹内改名或改标记时保留 UID。
		meta.ModSeq, err = a.bumpFolderModSeqWithDB(ctx, tx, folderID)
	}
	if err != nil {
		return false, err
	}
	query := `UPDATE messages SET folder_id=?,raw_path=?,is_read=?,is_starred=?,imap_uid=?,imap_modseq=?,updated_at=?
 WHERE id=? AND mailbox_id=? AND COALESCE(folder_id,'')=? AND raw_path=? AND imap_uid=? AND imap_modseq=? AND is_read=? AND is_starred=?
 AND EXISTS(SELECT 1 FROM folders WHERE id=? AND mailbox_id=?)`
	if old.localPlaceholder {
		query += ` AND NOT EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=messages.id)`
	}
	result, err := tx.ExecContext(ctx, query, folderID, path, boolInt(read), boolInt(starred), meta.UID, meta.ModSeq, a.now().UTC().Format(time.RFC3339Nano),
		old.ID, mailboxID, old.FolderID, old.RawPath, old.UID, old.ModSeq, old.Read, old.Starred, folderID, mailboxID)
	if err != nil {
		return false, err
	}
	if n, err := result.RowsAffected(); err != nil {
		return false, err
	} else if n != 1 {
		return false, sql.ErrNoRows
	}
	if old.FolderID != folderID {
		if err := a.cancelSchedulesAfterMove(ctx, tx, old.ID); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// cleanupMissingMaildirMessages removes rows whose Maildir file is gone. It also
// returns the mailboxes it touched, so the resulting sync event only wakes the clients
// that can actually see the deletion.
func (a *App) cleanupMissingMaildirMessages(ctx context.Context, seenFiles map[string]struct{}, scannedDirs map[string]string, unscannedDirs map[string]struct{}, fullScan bool, directorySnapshots map[string]map[string]maildirDirectorySignature) (int, []string, error) {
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
	const selectFiles = `SELECT id,mailbox_id,raw_path,COALESCE(folder_id,'') FROM `
	const eligible = ` WHERE mailbox_id IS NOT NULL AND mailbox_id<>'' AND raw_path<>'' AND updated_at<?`
	query := selectFiles + "messages" + eligible
	var args []any
	if !fullScan && len(scannedDirs) <= 128 && a.config().DBDriver == databaseDriverSQLite {
		// SQLite 的 (mailbox_id, raw_path) 部分索引按二进制排序。目录加分隔符后的
		// 半开区间只取本轮扫描的路径，避免新邮件到达时遍历全部邮箱。大批量时限制参数数目。
		for dir, mailboxID := range scannedDirs {
			if mailboxID != "" { // catch-all 不参与删除
				args = append(args, mailboxID, dir+string(filepath.Separator), dir+string(filepath.Separator+1))
			}
		}
		if len(args) == 0 {
			return 0, nil, nil
		}
		ranges := strings.TrimSuffix(strings.Repeat("(?,?,?),", len(args)/3), ",")
		query = `WITH dirs(mb,lo,hi) AS (VALUES ` + ranges + `) ` + selectFiles +
			`dirs CROSS JOIN messages INDEXED BY idx_messages_mailbox_raw_path ON mailbox_id=dirs.mb AND raw_path>=dirs.lo AND raw_path<dirs.hi` + eligible
	}
	rows, err := a.db.QueryContext(ctx, query, append(args, cutoff)...)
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
		dir := filepath.Clean(filepath.Dir(it.RawPath))
		if _, bad := unscannedDirs[dir]; bad {
			// 这轮压根没读成这个目录（权限/NFS/挂载），里面所有文件都会
			// 报 ErrNotExist；全量扫描也必须跳过，否则一次抖动清空整个邮箱。
			continue
		}
		// 全扫也只处理实际扫描的目录。停用的邮箱和域不会出现在目标中，
		// 旧路径缺失可能只是客户端移动，不能在未扫描目标目录时删除原行。
		if (!fullScan || scannedDirs != nil) && scannedDirs[dir] != it.MailboxID {
			continue
		}
		if _, seen := seenFiles[it.RawPath]; seen {
			continue
		}
		ok, err := a.pathIsUnderMaildirRoot(it.RawPath)
		if err != nil {
			rows.Close()
			return 0, nil, err
		}
		if !ok {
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
	unstableMailboxes := make(map[string]bool)
	deleted := 0
	for _, it := range missing {
		if unstableMailboxes[it.MailboxID] {
			continue
		}
		stillStable := func() bool {
			// Recheck under the message lock, close to commit. A move can land
			// in a directory already scanned or a folder created during the scan.
			stable := true
			for dir, before := range directorySnapshots[it.MailboxID] {
				_, unscanned := unscannedDirs[dir]
				if after, err := statMaildirDirectory(dir); unscanned || err != nil || after != before {
					stable = false
					delete(a.maildirDirs, dir)
				}
			}
			unstableMailboxes[it.MailboxID] = !stable
			return stable
		}
		// 条件删除：扫描开始到这行之间的几秒里，用户可能刚把这封邮件移动/改名，
		// raw_path 已经变了。以前只按 id 删，会把「已经搬走的活邮件」连附件一起删掉。
		removed, err := a.deleteMissingMaildirMessage(ctx, it.ID, it.MailboxID, it.FolderID, it.RawPath, cutoff, stillStable)
		if err != nil {
			return deleted, mailboxIDs, err
		}
		if !removed {
			continue
		}
		mailboxIDs = append(mailboxIDs, it.MailboxID)
		deleted++
		a.deleteMessageFiles(context.WithoutCancel(ctx), it.ID)
	}
	return deleted, mailboxIDs, nil
}

// 复核扫描时的归属、路径和更新时间。删除、取消排期、映射墓碑与文件夹版本同时提交。
func (a *App) deleteMissingMaildirMessage(ctx context.Context, id, mailboxID, folderID, path, cutoff string, stillStable func() bool) (bool, error) {
	defer a.lockMaildirMessage(id)()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		return false, nil
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := a.cancelDraftSchedules(ctx, tx, id, "草稿文件已删除，定时发送已取消"); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE id=? AND mailbox_id=? AND COALESCE(folder_id,'')=? AND raw_path=? AND updated_at<?
 AND EXISTS(SELECT 1 FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id
 WHERE mb.id=messages.mailbox_id AND mb.status='active' AND d.status='active')`, id, mailboxID, folderID, path, cutoff)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	// 同步清理也要原子地记录远端 UID，避免摘映射失败导致旧邮件重新导入。
	if err := a.tombstoneMessageMappings(ctx, tx, id); err != nil {
		return false, err
	}
	if _, err := a.bumpFolderModSeqWithDB(ctx, tx, folderID); err != nil {
		return false, err
	}
	if !stillStable() {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func maildirFlagsFromPath(path, folderName string) (bool, bool) {
	_, sep, flags, _ := splitMaildirName(filepath.Base(path))
	if sep != "" {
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

func messageHeaderSubject(header netmail.Header) string {
	subject := decodeMIMEHeader(header.Get("Subject"))
	if strings.TrimSpace(subject) == "" {
		return "(no subject)"
	}
	return subject
}

func maildirMessageBodies(text, html string) (string, string) {
	// 无纯文本或误将 CSS 填进 text/plain 时，从清洗后的 HTML 提取可见文字。
	if strings.TrimSpace(text) == "" || (strings.TrimSpace(html) != "" && looksLikeStyleSheet(text)) {
		if visible := mailHTMLText(html, false); visible != "" || strings.TrimSpace(text) == "" {
			text = visible
		}
	}
	if strings.TrimSpace(html) == "" && strings.TrimSpace(text) != "" {
		html = plainMailHTML(text)
	}
	return text, html
}

func (a *App) parseMaildirMessage(raw []byte, fallbackTo string) (storedMessage, []AttachmentInput, error) {
	m, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return storedMessage{}, nil, err
	}
	subject := messageHeaderSubject(m.Header)
	from, fromName := firstAddressParts(m.Header.Get("From"))
	to := recipientAddresses(m.Header["To"])
	cc := recipientAddresses(m.Header["Cc"])
	bcc := recipientAddresses(m.Header["Bcc"])
	// 收件人回退只用于展示，不能据此对密送、统一收件或列表副本自动回复。
	suppressVacation := len(to)+len(cc) == 0 || vacationHeadersSuppressed(m.Header, from)
	if len(to) == 0 && len(cc) == 0 && len(bcc) == 0 && strings.TrimSpace(fallbackTo) != "" {
		// Cc-only and Bcc-only drafts have no explicit To address.
		// Adding the mailbox owner here would silently copy them on the next send.
		to = []string{fallbackTo}
	}
	sentAt := parseMailDate(m.Header.Get("Date"))
	parsed, err := a.readMaildirParts(m, mimeFullMessage)
	if err != nil {
		return storedMessage{}, nil, err
	}
	bodyText, bodyHTML := maildirMessageBodies(parsed.Text, parsed.HTML)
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

		SuppressVacation: suppressVacation,

		discardedMIMEAlternativeResources: parsed.discardedAlternativeResources,
	}, parsed.Attachments, nil
}

// Image repair only uses original HTML. The escaped plain text fallback cannot
// supply image elements, and repairing CID mappings also needs attachment bytes.
func (a *App) imageRepairParts(raw []byte, selection mimeSelection) (parsedMail, error) {
	m, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return parsedMail{}, err
	}
	return a.readMaildirParts(m, selection)
}

func (a *App) readMaildirParts(m *netmail.Message, selection mimeSelection) (parsedMail, error) {
	parsed := parsedMail{selection: selection}
	if err := parseMailPart(textproto.MIMEHeader(m.Header), m.Body, &parsed); err != nil {
		return parsedMail{}, err
	}
	if parsed.DroppedParts > 0 && a.log != nil {
		a.log.Warn("oversized or incompletely decoded MIME parts", "count", parsed.DroppedParts, "limit_bytes", maxMIMEPartBytes)
	}
	parsed.HTML = a.policy.Sanitize(parsed.HTML)
	return parsed, nil
}

func parseMailPart(header textproto.MIMEHeader, body io.Reader, parsed *parsedMail) error {
	partsRemaining := maxMIMEParts
	bytesRemaining := int64(maxMIMEMessageBytes)
	return parseMailPartDepth(header, body, parsed, 0, &partsRemaining, &bytesRemaining, false, true)
}

// 同名参数取值冲突时 ParseMediaType 连主类型也会丢弃。只重新验证分号前
// 的类型，避免把附件当作正文，也不采信有歧义的文件名、边界或字符集。
func parseMailPartType(value string) (string, map[string]string) {
	kind, params, err := mime.ParseMediaType(value)
	if err != nil && kind == "" {
		if base, _, ok := strings.Cut(value, ";"); ok {
			kind, _, _ = mime.ParseMediaType(base)
		}
	}
	return kind, params
}

// ParseMediaType 会丢弃冲突参数、非法转义或不支持的扩展字符集。
// 仅识别文件名参数是否存在，不从损坏的头中提取路径。引号内的分号不分隔参数。
func hasMIMEFilenameHint(header, key string) bool {
	for name, value := range mailPartParameters(header) {
		name, _, _ = strings.Cut(name, "*")
		if strings.EqualFold(name, key) && value != "" && value != `""` {
			return true
		}
	}
	return false
}

func mailPartParameters(header string) iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		_, params, ok := strings.Cut(header, ";")
		if !ok {
			return
		}
		start, quoted := 0, false
		for i := 0; i <= len(params); i++ {
			if i == len(params) || (!quoted && params[i] == ';') {
				name, value, found := strings.Cut(params[start:i], "=")
				if found && !yield(strings.TrimSpace(name), strings.TrimSpace(value)) {
					return
				}
				start = i + 1
			} else if params[i] == '"' {
				quoted = !quoted
			} else if quoted && params[i] == '\\' && i+1 < len(params) {
				i++
			}
		}
	}
}

// Unnamed data parts can be the only copy of an exported report. Keep the
// decoded original bytes for download, separate from display and snippets.
func unnamedTextAttachment(mediaType string) string {
	switch mediaType {
	case "text/csv":
		return "report.csv"
	case "text/tab-separated-values":
		return "report.tsv"
	case "text/vcard", "text/x-vcard":
		return "contact.vcf"
	case "text/rfc822-headers":
		return "original-headers.txt"
	}
	return ""
}

func parseMailPartDepth(header textproto.MIMEHeader, body io.Reader, parsed *parsedMail, depth int, partsRemaining *int, bytesRemaining *int64, resourcePart, namedBodyAllowed bool) error {
	var path [maxMIMEMultipartDepth]int
	return parseMIMEPart(header, body, parsed, path[:0], depth, partsRemaining, bytesRemaining, mimePartContext{
		resourcePart: resourcePart, namedBodyAllowed: namedBodyAllowed,
	})
}

type mimePartContext struct {
	resourcePart      bool
	namedBodyAllowed  bool
	insideAlternative bool
	relatedResource   bool
	relatedRoot       bool
}

func parseMIMEPart(header textproto.MIMEHeader, body io.Reader, parsed *parsedMail, path []int, depth int, partsRemaining *int, bytesRemaining *int64, partContext mimePartContext) error {
	if depth >= maxMIMEMultipartDepth {
		return nil
	}
	typeHeader, dispositionHeader := header.Get("Content-Type"), header.Get("Content-Disposition")
	mediaType, params := parseMailPartType(typeHeader)
	if mediaType == "" {
		mediaType = "text/plain"
	}
	disposition, dispositionParams := parseMailPartType(dispositionHeader)
	filename := mailPartFilename(dispositionHeader, "filename", dispositionParams)
	if filename == "" {
		filename = mailPartFilename(typeHeader, "name", params)
	}
	isBodyType := mediaType == "text/html" || mediaType == "text/plain"
	isMultipart := strings.HasPrefix(mediaType, "multipart/")
	// RFC 2387 gives the selected root's role precedence over its disposition.
	// Keep unsupported root media types and containers without a boundary on
	// the existing path, which can preserve them as downloads.
	relatedBody := partContext.relatedRoot && (isBodyType || (isMultipart && params["boundary"] != ""))
	// A filename on a mixed part can be the only attachment marker. Keep
	// accepting named text at the message root and in explicit body slots.
	namedBody := isBodyType && partContext.namedBodyAllowed
	if !relatedBody && !namedBody && filename == "" && (hasMIMEFilenameHint(dispositionHeader, "filename") || hasMIMEFilenameHint(typeHeader, "name")) {
		filename = "attachment.bin"
	}
	isAttachment := partContext.resourcePart || (!relatedBody && (disposition == "attachment" || (filename != "" && !namedBody)))
	if !isAttachment && isMultipart {
		boundary := params["boundary"]
		if boundary == "" {
			return nil
		}
		mr := multipart.NewReader(body, boundary)
		if mediaType == "multipart/alternative" {
			return parseMIMEAlternatives(mr, parsed, path, depth, partsRemaining, bytesRemaining)
		}
		// Each mixed child contributes independent content. Clear only the
		// slots owned by this container between siblings so a nested alternative
		// selects its own body and resources. Join once in wire order.
		collectText := mediaType == "multipart/mixed" && parsed.Text == ""
		collectHTML := mediaType == "multipart/mixed" && parsed.HTML == ""
		var texts, htmls []string
		var textIncomplete, htmlIncomplete bool
		start := normalizeContentID(params["start"])
		firstPart, foundRoot := true, false
		for partNumber := 1; *partsRemaining > 0; partNumber++ {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			*partsRemaining = *partsRemaining - 1
			// multipart/digest 中无类型的直接子部件默认是完整邮件。
			// 复用 message/rfc822 的原文附件路径和现有解码预算。
			if mediaType == "multipart/digest" && part.Header.Get("Content-Type") == "" {
				part.Header.Set("Content-Type", "message/rfc822")
			}
			// RFC 2387 selects one root. Sibling resources can be downloaded,
			// but must never contribute text or HTML to the message body.
			// multipart/report 只有首部件供阅读，后续诊断和退回原文
			// 都是独立附件，不能占用缺失的另一种正文格式。
			isRelated := mediaType == "multipart/related"
			resource := mediaType == "multipart/report" && !firstPart
			if isRelated {
				root := firstPart
				if start != "" {
					root = normalizeContentID(part.Header.Get("Content-ID")) == start
				}
				resource = foundRoot || !root
				foundRoot = foundRoot || root
			}
			firstPart = false
			if err := parseMIMEPart(part.Header, part, parsed, append(path, partNumber), depth+1, partsRemaining, bytesRemaining, mimePartContext{
				resourcePart:      resource,
				namedBodyAllowed:  mediaType == "multipart/report" && !resource,
				insideAlternative: partContext.insideAlternative,
				relatedResource:   isRelated && resource,
				relatedRoot:       isRelated && !resource,
			}); err != nil {
				return err
			}
			if collectText && parsed.Text != "" {
				texts = append(texts, parsed.Text)
				textIncomplete = textIncomplete || parsed.textIncomplete
				parsed.Text = ""
				parsed.textIncomplete = false
			}
			if collectHTML && parsed.HTML != "" {
				htmls = append(htmls, parsed.HTML)
				htmlIncomplete = htmlIncomplete || parsed.htmlIncomplete
				parsed.HTML = ""
				parsed.htmlIncomplete = false
			}
		}
		if len(texts) > 0 {
			parsed.Text = strings.Join(texts, "\r\n")
			parsed.textIncomplete = textIncomplete
		}
		if len(htmls) > 0 {
			parsed.HTML = strings.Join(htmls, "<br>")
			parsed.htmlIncomplete = htmlIncomplete
		}
		return nil
	}
	// A body already chosen outside this alternative occupies its slot. Skipped
	// parts still consume the same decoded budget and count decoding failures.
	isBody := !isAttachment && isBodyType
	discardBody := isBody && ((mediaType == "text/html" && parsed.HTML != "") || (mediaType == "text/plain" && parsed.Text != ""))
	// 未命名且不会生成附件名的其它 text/* 部件只消耗解码预算。
	// related 资源、显式附件和带文件名的文本仍需保留原字节。
	discardText := !isAttachment && !isBody && strings.HasPrefix(mediaType, "text/") &&
		mediaType != "text/calendar" && unnamedTextAttachment(mediaType) == ""
	// Stream skipped parts through the same decoder and size limits. Otherwise
	// repair could select HTML beyond the original message's decoded budget.
	discard := discardBody || discardText
	var contentID string
	if !discard && !isBody && parsed.selection != mimeHTMLOnly {
		contentID = normalizeContentID(header.Get("Content-ID"))
	}
	var alternativeResource string
	if partContext.insideAlternative && parsed.selection != mimeHTMLOnly && (partContext.relatedResource || (contentID != "" && disposition != "attachment")) {
		alternativeResource = encodeExternalIMAPPartID(path)
		// Keep the section even if decoding rejects the resource. A remote
		// BODYSTRUCTURE listing can still include it and reuse its Content-ID.
		start := len(parsed.Attachments)
		defer func() {
			if len(parsed.Attachments) == start {
				parsed.Attachments = append(parsed.Attachments, AttachmentInput{mimeAlternativeResource: alternativeResource})
			}
		}()
	}
	if parsed.selection != mimeFullMessage {
		keepHTML := isBody && mediaType == "text/html"
		discard = discard || (!keepHTML && contentID == "")
	}
	readLimit := min(int64(maxMIMEPartBytes), *bytesRemaining)
	limited := io.LimitReader(transferReader(header.Get("Content-Transfer-Encoding"), body), readLimit+1)
	var decoded []byte
	var size int64
	var decodeErr error
	if discard {
		size, decodeErr = io.Copy(io.Discard, limited)
	} else {
		decoded, decodeErr = io.ReadAll(limited)
		size = int64(len(decoded))
	}
	*bytesRemaining = max(0, *bytesRemaining-size)
	if size > readLimit || (decodeErr != nil && size == 0) {
		// Oversized or undecodable parts do not enter the body or attachment list.
		parsed.DroppedParts++
		return nil
	}
	if decodeErr != nil && isBody {
		parsed.DroppedParts++
	}
	if discard {
		if decodeErr != nil && !isBody && !discardText {
			parsed.DroppedParts++
		}
		return nil
	}
	if isBody {
		value := decodeMIMEBody(decoded, params["charset"], mediaType)
		if mediaType == "text/plain" && strings.EqualFold(params["format"], "flowed") {
			value = decodeFlowedText(value, strings.EqualFold(params["delsp"], "yes"))
		}
		// 空白占位部件也要计入解码预算，但不能提前占用正文位置。
		// 只在判空时忽略 BOM 和空白，保留实际正文的缩进和换行。
		if strings.TrimSpace(strings.TrimPrefix(value, "\ufeff")) == "" {
			return nil
		}
		if mediaType == "text/html" {
			parsed.HTML = value
			parsed.htmlIncomplete = decodeErr != nil
		} else {
			parsed.Text = value
			parsed.textIncomplete = decodeErr != nil
		}
		return nil
	}
	if filename == "" && len(decoded) > 0 {
		// 会议邀请常作为 multipart/alternative 的第三个部件，没有文件名或
		// disposition。保留原字节，便于下载导入，不能把它当成正文丢弃。
		switch mediaType {
		case "text/calendar", "application/ics", "application/icalendar":
			// 只规范化用于识别的首行。保留原始 BOM、大小写和换行供下载。
			calendar := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(decoded), []byte("\ufeff")))
			firstLine, _, _ := bytes.Cut(calendar, []byte("\n"))
			if bytes.EqualFold(bytes.TrimSpace(firstLine), []byte("BEGIN:VCALENDAR")) {
				filename = "invite.ics"
			}
		case "message/rfc822", "message/global":
			filename = "message.eml"
		case "message/delivery-status", "message/global-delivery-status":
			filename = "delivery-status.txt"
		case "message/disposition-notification", "message/global-disposition-notification":
			filename = "disposition-notification.txt"
		case "message/feedback-report":
			filename = "feedback-report.txt"
		case "message/global-headers":
			filename = "original-headers.txt"
		default:
			filename = unnamedTextAttachment(mediaType)
		}
	}
	if disposition != "attachment" && filename == "" && ((!partContext.resourcePart && strings.HasPrefix(mediaType, "text/")) || len(decoded) == 0) {
		return nil
	}
	if decodeErr != nil {
		// 单个部件 base64 坏掉不该让整封邮件永不入库（用户会完全看不到这封信）。
		// 附件跳过，正文已在上面按可读部分保留。
		parsed.DroppedParts++
		return nil
	}
	// 独立日历供下载导入，Content-ID 不使其从属于某个正文版本。
	// multipart/related 中的资源仍随所属正文选择。
	if !partContext.relatedResource {
		switch mediaType {
		case "text/calendar", "application/ics", "application/icalendar":
			alternativeResource = ""
		}
	}
	if filename == "" {
		filename = "attachment.bin"
	}
	parsed.Attachments = append(parsed.Attachments, AttachmentInput{
		Filename:                filename,
		ContentType:             mediaType,
		ContentID:               contentID,
		decodedContent:          decoded,
		contentDecoded:          true,
		mimeAlternativeResource: alternativeResource,
	})
	return nil
}

// RFC 2046 orders alternatives by increasing preference. Pick the last
// completely decoded representation of each type, falling back to readable
// fragments only when none is complete. Keep plain text for fallback.
// Only the displayed representation supplies inline resources. Standalone
// downloads and calendar invitations remain in their original order.
func parseMIMEAlternatives(mr *multipart.Reader, parsed *parsedMail, path []int, depth int, partsRemaining *int, bytesRemaining *int64) error {
	type attachmentRange struct{ branch, start, end int }
	var ranges []attachmentRange
	var text, html string
	var textIncomplete, htmlIncomplete bool
	var textBranch, htmlBranch int
	firstAttachment := len(parsed.Attachments)
	for branch := 1; *partsRemaining > 0; branch++ {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		*partsRemaining = *partsRemaining - 1
		start := len(parsed.Attachments)
		candidate := parsedMail{
			selection: parsed.selection, Text: parsed.Text, HTML: parsed.HTML,
			textIncomplete: parsed.textIncomplete, htmlIncomplete: parsed.htmlIncomplete,
			Attachments: parsed.Attachments, discardedAlternativeResources: parsed.discardedAlternativeResources,
		}
		if err := parseMIMEPart(part.Header, part, &candidate, append(path, branch), depth+1, partsRemaining, bytesRemaining, mimePartContext{
			namedBodyAllowed: true, insideAlternative: true,
		}); err != nil {
			return err
		}
		if parsed.Text == "" && candidate.Text != "" && (text == "" || textIncomplete || !candidate.textIncomplete) {
			text, textBranch, textIncomplete = candidate.Text, branch, candidate.textIncomplete
		}
		if parsed.HTML == "" && candidate.HTML != "" && (html == "" || htmlIncomplete || !candidate.htmlIncomplete) {
			html, htmlBranch, htmlIncomplete = candidate.HTML, branch, candidate.htmlIncomplete
		}
		parsed.DroppedParts += candidate.DroppedParts
		parsed.discardedAlternativeResources = candidate.discardedAlternativeResources
		parsed.Attachments = candidate.Attachments
		if start != len(candidate.Attachments) {
			ranges = append(ranges, attachmentRange{branch, start, len(candidate.Attachments)})
		}
	}
	winner := htmlBranch
	if parsed.HTML == "" && html == "" {
		winner = textBranch
	}
	if text != "" {
		parsed.Text = text
		parsed.textIncomplete = textIncomplete
	}
	if html != "" {
		parsed.HTML = html
		parsed.htmlIncomplete = htmlIncomplete
	}
	kept := parsed.Attachments[:firstAttachment]
	for _, span := range ranges {
		for _, att := range parsed.Attachments[span.start:span.end] {
			if att.mimeAlternativeResource != "" && (span.branch != winner || att.Filename == "") {
				parsed.discardedAlternativeResources = append(parsed.discardedAlternativeResources, att.mimeAlternativeResource)
				continue
			}
			kept = append(kept, att)
		}
	}
	clear(parsed.Attachments[len(kept):])
	parsed.Attachments = kept
	return nil
}

func decodeMIMEBody(body []byte, charset, mediaType string) string {
	charset = strings.TrimSpace(charset)
	if charset == "" {
		// 仅在 MIME 未指定字符集时使用 BOM 或 HTML 内的声明。已转换成
		// UTF-8 的转发邮件常残留原 meta，不能再按旧编码转一次。
		switch {
		case bytes.HasPrefix(body, []byte{0xff, 0xfe}), bytes.HasPrefix(body, []byte{0xfe, 0xff}):
			charset = "utf-16"
		case mediaType == "text/html":
			validUTF8 := utf8.Valid(body)
			if validUTF8 && !bytes.ContainsRune(body, '\x1b') {
				return string(body)
			}
			enc, name, _ := htmlcharset.DetermineEncoding(body, "")
			// ISO-2022-JP 的七位编码也满足 UTF-8，但需要先解码切换序列。
			// 已有非 ASCII 的 UTF-8 正文仍优先于过时的 HTML 声明。
			if validUTF8 && (name != "iso-2022-jp" || bytes.ContainsFunc(body, func(r rune) bool { return r >= utf8.RuneSelf })) {
				return string(body)
			}
			decoded, err := enc.NewDecoder().Bytes(body)
			if err != nil || (validUTF8 && bytes.ContainsRune(decoded, utf8.RuneError)) {
				return string(body)
			}
			return string(decoded)
		default:
			return string(body)
		}
	}
	if strings.EqualFold(charset, "utf-8") || strings.EqualFold(charset, "us-ascii") {
		return string(body)
	}
	reader, err := charsetReader(charset, bytes.NewReader(body))
	if err != nil {
		return string(body)
	}
	if len(body) >= 32<<10 {
		// 大正文直接积累为字符串，避免转码完再复制整份字节切片。
		var decoded strings.Builder
		decoded.Grow(min(len(body), 1<<20))
		if _, err := io.Copy(&decoded, reader); err != nil {
			return string(body)
		}
		return decoded.String()
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		return string(body)
	}
	return string(decoded)
}

// encoding/base64 already handles CRLF. Some mail transports also add spaces
// and tabs to wrapped lines. Strip only that padding in place, preserving
// decoder errors for corrupt data and the decoded-byte limit above.
type mimeBase64Reader struct{ io.Reader }

func (r mimeBase64Reader) Read(p []byte) (int, error) {
	for {
		n, err := r.Reader.Read(p)
		// Wrapped base64 normally has CRLF only. IndexByte lets both checks
		// use optimized byte searches without constructing a character set.
		out := bytes.IndexByte(p[:n], ' ')
		if out < 0 {
			out = n
		}
		if tab := bytes.IndexByte(p[:out], '\t'); tab >= 0 {
			out = tab
		}
		if out == n {
			return n, err
		}
		for _, b := range p[out+1 : n] {
			if b != ' ' && b != '\t' {
				p[out] = b
				out++
			}
		}
		if out != 0 || err != nil {
			return out, err
		}
	}
}

func transferReader(encoding string, r io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, mimeBase64Reader{r})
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
	// 去掉所有控制字符（CR/LF/TAB 等）与 Unicode 双向控制符，防止多余日志行和伪装扩展名（BUG-001/010/026/033）。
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
	if name == "." || !filepath.IsLocal(name) {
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

// ParseMediaType 只识别 UTF-8 和 US-ASCII 扩展值，未知编码的分段名甚至会
// 仅剩后缀。保留普通参数作为回退，先拼接原始字节再解码跨段的多字节字符。
func mailPartFilename(header, key string, params map[string]string) string {
	// 原始参数冲突或语法错误时，不从残缺的头中恢复文件名。
	if params == nil {
		return ""
	}
	name := params[key]
	if strings.Contains(header, "*") {
		var fallback string
		var pieces map[string]string
		for attr, raw := range mailPartParameters(header) {
			base, index, extended := strings.Cut(attr, "*")
			if !strings.EqualFold(base, key) {
				continue
			}
			if strings.HasPrefix(raw, `"`) {
				_, quoted, err := mime.ParseMediaType("x; p=" + raw)
				if err != nil {
					return ""
				}
				raw = quoted["p"]
			}
			if !extended {
				fallback = raw
				continue
			}
			if pieces == nil {
				pieces = make(map[string]string)
			}
			pieces[index] = raw
		}
		if len(pieces) > 0 {
			if decoded := extendedMailFilename(pieces); decoded != "" {
				// 已解码的扩展参数中类似 RFC 2047 的字面文本不能再解码一次。
				return sanitizeAttachmentFilename(decoded)
			}
			name = fallback
		}
	}
	if strings.TrimSpace(name) == "" {
		return ""
	}
	return sanitizeAttachmentFilename(decodeMIMEHeader(name))
}

func extendedMailFilename(pieces map[string]string) string {
	if single, found := pieces[""]; found {
		if len(pieces) != 1 {
			return ""
		}
		pieces = map[string]string{"0*": single}
	}
	var charset string
	var omittedCharset bool
	var data strings.Builder
	for i := 0; i < len(pieces); i++ {
		key := strconv.Itoa(i)
		if raw, ok := pieces[key]; ok {
			if _, conflict := pieces[key+"*"]; conflict {
				return ""
			}
			data.WriteString(raw)
			continue
		}
		raw, ok := pieces[key+"*"]
		if !ok {
			return ""
		}
		if i == 0 {
			charset, raw, ok = strings.Cut(raw, "'")
			if !ok {
				return ""
			}
			omittedCharset = charset == ""
			_, raw, ok = strings.Cut(raw, "'")
			if !ok {
				return ""
			}
		}
		part, err := url.PathUnescape(raw)
		if err != nil {
			return ""
		}
		data.WriteString(part)
	}
	if charset == "" {
		if omittedCharset {
			// An explicit empty charset still has an encoded parameter value.
			// ASCII needs no charset conversion or second encoded-word pass.
			value := data.String()
			for i := range len(value) {
				if value[i] >= utf8.RuneSelf {
					return ""
				}
			}
			return value
		}
		// 没有字符集前缀的普通分段仍可能使用 RFC 2047 编码词。
		return decodeMIMEHeader(data.String())
	}
	if strings.EqualFold(charset, "utf-8") && utf8.ValidString(data.String()) {
		return data.String()
	}
	reader, err := charsetReader(charset, strings.NewReader(data.String()))
	if err != nil {
		return ""
	}
	decoded, err := io.ReadAll(reader)
	if err != nil || !utf8.Valid(decoded) {
		return ""
	}
	return string(decoded)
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
	if len(value) <= 512 {
		return value
	}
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

// 在解析地址结构时解码显示名。若先解码整个头，GBK 等编码词中的逗号
// 会被当成地址分隔符，可能使整组收件人解析失败。
func parseAddressHeader(value string) ([]*netmail.Address, error) {
	var words addressHeaderCharsetReader
	parser := netmail.AddressParser{WordDecoder: &mime.WordDecoder{CharsetReader: words.read}}
	return parser.ParseList(value)
}

func firstAddressParts(value string) (string, string) {
	items, err := parseAddressHeader(value)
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
	// AddressParser 已处理编码词。再次解码会改变引号内的字面量和解码后恰似编码词的名字。
	return normalizeAddressHeader(item.Address), strings.TrimSpace(item.Name)
}

// decodeMIMEHeader decodes all RFC 2047 encoded words (=?charset?encoding?data?=)
// in the given header value. Falls back to the original value on any error.
// Supports non-UTF-8 charsets (e.g. GBK, GB2312, Shift_JIS) via x/text.
// Per RFC 2047 §6.2, linear whitespace between adjacent encoded words is
// stripped before decoding.
func decodeMIMEHeader(value string) string {
	// WordDecoder 只在相邻两个词都解码成功时移除折行空白。普通文本也可能以 ?= 结尾。
	decoder := mime.WordDecoder{CharsetReader: headerCharsetReader}
	decoded, err := decoder.DecodeHeader(value)
	if err != nil {
		return value
	}
	return decoded
}

// WordDecoder 给每个编码词传入独立的 bytes.Reader。短词直接转换，避免为每个词
// 分配流式转换缓冲区和 io.Copy 的临时缓冲区。超长词和未知长度仍走流式路径。
func headerCharsetReader(charset string, input io.Reader) (io.Reader, error) {
	// RFC 2231 §5 允许编码词使用 charset*language，只有星号前的字符集参与解码。
	charset, _, _ = strings.Cut(charset, "*")
	src, ok := input.(*bytes.Reader)
	if !ok || src.Len() > 1024 {
		return charsetReader(charset, input)
	}
	decoder, err := mailCharsetDecoder(charset)
	if err != nil || decoder == nil {
		return input, err
	}
	word := make([]byte, src.Len())
	if _, err := io.ReadFull(src, word); err != nil {
		return nil, err
	}
	decoded, err := decoder.Bytes(word)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(decoded), nil
}

func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	decoder, err := mailCharsetDecoder(charset)
	if err != nil || decoder == nil {
		return input, err
	}
	return decoder.Reader(input), nil
}

// UTF-8 和 ASCII 的原始字节可直接读取，无需转换。
func mailCharsetDecoder(charset string) (*encoding.Decoder, error) {
	charset = strings.ToLower(strings.TrimSpace(charset))
	if charset == "utf-8" || charset == "us-ascii" {
		return nil, nil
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
	return enc.NewDecoder(), nil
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

// Some clients emit a separate field for each recipient. Parse independently
// so a broken field cannot invalidate another field's address list.
func recipientAddresses(fields []string) []string {
	if len(fields) == 0 {
		return nil
	}
	out := addressList(fields[0])
	for _, field := range fields[1:] {
		out = append(out, addressList(field)...)
	}
	return out
}

func addressList(value string) []string {
	items, err := parseAddressHeader(value)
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
	if t, err := netmail.ParseDate(value); err == nil && mailTimeInRange(t) {
		return t.UTC()
	}
	return time.Time{}
}
