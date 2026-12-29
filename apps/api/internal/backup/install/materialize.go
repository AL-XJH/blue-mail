// Package install prepares authenticated restore staging for a separate,
// maintenance-window installer. Prepare never opens live service directories.
package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"blue-mail-api/internal/backup"
	"blue-mail-api/internal/backup/online"
)

var errInvalid = errors.New("restore staging is unsafe, incomplete, changed, or unsupported")

// Literal, case-sensitive GLOB prefixes let SQLite use the binary primary
// key for both the preflight count and deletion, including an empty suffix.
const restoreRuntimePredicate = ` WHERE "key" IN ('backup.queue.v1','backup.schedules.v1')
 OR "key" GLOB 'backup.job.v1.*' OR "key" GLOB 'backup.drive.oauth.v1.*'
 OR "key" GLOB 'backup.transfer.v1.*' OR "key" GLOB 'backup.discovery.v1.*'`

const reportName = "data/" + backup.RestoreOnlineReportName
const sourceReportName = "data/restore-source-report.json"
const preparedMarkerName = "data/" + backup.RestoreActivationMarkerName
const preparedMarkerContent = "prepared-online-restore-v1\n"

// Prepared owns a new private tree. Path is not an active deployment location.
// INSTALL-PLAN.json contains only aggregate recovery information, not mail IDs.
type Prepared struct {
	Path  string
	close func() error
}

func (p *Prepared) Close() error {
	if p == nil || p.close == nil {
		return nil
	}
	if err := p.close(); err != nil {
		return err
	}
	p.close = nil
	return nil
}

type reportFile struct {
	Kind         string     `json:"kind"`
	MessageID    string     `json:"messageId"`
	AttachmentID string     `json:"attachmentId"`
	InternalDate *time.Time `json:"internalDate"`
	online.CollectedFile
}

type collectionReport struct {
	Version  int             `json:"version"`
	Scope    string          `json:"scope"`
	Complete bool            `json:"complete"`
	Summary  json.RawMessage `json:"summary"`
	Sources  struct {
		Data string `json:"data"`
		Mail string `json:"mail"`
	} `json:"sources"`
	Files []reportFile `json:"files"`
}

type recoveryPlan struct {
	Version                      int            `json:"version"`
	SendQueue                    map[string]int `json:"sendQueueCanceledByOriginalStatus"`
	Scheduled                    map[string]int `json:"scheduledSendsCancelledByOriginalStatus"`
	LocalDelivery                map[string]int `json:"localDeliveryPausedByOriginalStatus"`
	SessionsRevoked              int            `json:"sessionsRevoked"`
	LoginChallengesRevoked       int            `json:"loginChallengesRevoked"`
	APITokensDisabled            int            `json:"apiTokensDisabled"`
	BackupRuntimeSettingsRemoved int            `json:"backupRuntimeSettingsRemoved"`
	WebhookNotificationsHeld     int            `json:"webhookNotificationsHeld"`
	TelegramNotificationsHeld    int            `json:"telegramNotificationsHeld"`
	Unindexed                    int            `json:"quarantinedUnindexedCandidates"`
	Notice                       string         `json:"notice"`
}

// Prepare accepts only backup.Restore's READY + snapshot container and a complete
// online collector report. Offline archives lack authoritative source mappings
// and must not be guessed. runtime roots are Linux/container paths, NEVER host
// deployment paths. The caller must provide an existing private workspace;
// Windows inherits its operator-configured ACL (0700 alone does not set a DACL).
// expectedReportSHA256 must be the trusted receipt printed by restore, not a
// digest recomputed from the untrusted container.
func Prepare(ctx context.Context, restoredContainer, workspace, runtimeDataRoot, runtimeMailRoot string, limits backup.Limits, expectedReportSHA256 string) (_ *Prepared, result error) {
	decoded, err := hex.DecodeString(expectedReportSHA256)
	if err != nil || len(decoded) != sha256.Size {
		return nil, errInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limits.MaxBytes < 1 || limits.MaxEntries < 1 || !runtimeRoot(runtimeDataRoot) || !runtimeRoot(runtimeMailRoot) || rootsOverlap(runtimeDataRoot, runtimeMailRoot) {
		return nil, errInvalid
	}
	sourcePath, err := materializeDirectory(restoredContainer)
	if err != nil {
		return nil, errInvalid
	}
	workPath, err := materializeDirectory(workspace)
	if err != nil || within(sourcePath, workPath) || within(workPath, sourcePath) {
		return nil, errInvalid
	}
	workInfo, err := os.Stat(workPath)
	if err != nil || runtime.GOOS != "windows" && workInfo.Mode().Perm()&0o077 != 0 {
		return nil, errInvalid
	}
	sourceInfo, err := os.Stat(sourcePath)
	if err != nil || !materializePrivateInfo(sourceInfo) || !materializePrivateInfo(workInfo) {
		return nil, errInvalid
	}
	container, err := os.OpenRoot(sourcePath)
	if err != nil {
		return nil, errInvalid
	}
	defer container.Close()
	containerHandle, err := container.Open(".")
	if err != nil {
		return nil, errInvalid
	}
	pinnedContainer, containerStatErr := containerHandle.Stat()
	containerCloseErr := containerHandle.Close()
	if containerStatErr != nil || containerCloseErr != nil || !pinnedContainer.IsDir() || !os.SameFile(sourceInfo, pinnedContainer) || !materializePrivateInfo(pinnedContainer) {
		return nil, errInvalid
	}
	ready, err := container.Lstat("READY")
	if err != nil || !ready.Mode().IsRegular() || ready.Size() < 1 || ready.Size() > 4096 {
		return nil, errInvalid
	}
	readyHandle, err := container.Open("READY")
	if err != nil {
		return nil, errInvalid
	}
	pinnedReady, statErr := readyHandle.Stat()
	readyCloseErr := readyHandle.Close()
	if statErr != nil || readyCloseErr != nil || !pinnedReady.Mode().IsRegular() || !os.SameFile(ready, pinnedReady) || pinnedReady.Size() != ready.Size() {
		return nil, errInvalid
	}
	ready = pinnedReady
	si, err := container.Lstat("snapshot")
	if err != nil || !si.IsDir() || si.Mode()&os.ModeSymlink != 0 || !materializePrivateInfo(si) {
		return nil, errInvalid
	}
	source, err := container.OpenRoot("snapshot")
	if err != nil {
		return nil, errInvalid
	}
	defer source.Close()
	snapshotHandle, err := source.Open(".")
	if err != nil {
		return nil, errInvalid
	}
	pinnedSnapshot, snapshotStatErr := snapshotHandle.Stat()
	snapshotCloseErr := snapshotHandle.Close()
	if snapshotStatErr != nil || snapshotCloseErr != nil || !pinnedSnapshot.IsDir() || !os.SameFile(si, pinnedSnapshot) || !materializePrivateInfo(pinnedSnapshot) {
		return nil, errInvalid
	}
	si = pinnedSnapshot
	files, dirs, err := inventory(ctx, source, limits)
	if err != nil {
		return nil, err
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, ok := files["data/blue-mail.db"+suffix]; ok {
			return nil, errInvalid
		}
	}
	if _, ok := files[reportName]; !ok || files[reportName].Size() > 64<<20 {
		return nil, errInvalid
	}
	if _, ok := files["data/blue-mail.db"]; !ok {
		return nil, errInvalid
	}
	directory, err := os.MkdirTemp(workPath, ".blue-mail-install-*")
	if err != nil {
		return nil, errInvalid
	}
	ownedDir, err := os.Open(directory)
	if err != nil {
		os.Remove(directory) // Only remove this newly allocated empty directory.
		return nil, errInvalid
	}
	owned, statErr := ownedDir.Stat()
	closeErr := ownedDir.Close()
	if statErr != nil || closeErr != nil {
		os.Remove(directory)
		return nil, errInvalid
	}
	cleanup := func() error {
		current, err := os.Lstat(directory)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !current.IsDir() || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(owned, current) {
			return errInvalid
		}
		return os.RemoveAll(directory)
	}
	defer func() {
		if result != nil {
			if err := cleanup(); err != nil {
				result = fmt.Errorf("cannot clean failed private restore preparation: %w", errors.Join(result, err))
			}
		}
	}()
	output, err := os.OpenRoot(directory)
	if err != nil {
		return nil, errInvalid
	}
	defer output.Close()
	for _, name := range dirs {
		if err := output.MkdirAll(name, 0o700); err != nil {
			return nil, errInvalid
		}
	}
	mappings := make([]online.FileMapping, 0, len(files))
	for name, info := range files {
		mappings = append(mappings, online.FileMapping{Source: name, Destination: name, ExpectedInfo: info})
	}
	// Never preserve archive modes, owners, links or executable bits. The pinned
	// copier creates independent 0600 regular files and rehashes its open input.
	copied, err := online.CopyFiles(ctx, source, output, mappings, online.FileLimits{MaxBytes: limits.MaxBytes, MaxEntries: limits.MaxEntries})
	if err != nil {
		return nil, err
	}
	content, err := output.ReadFile(reportName)
	if err != nil {
		return nil, errInvalid
	}
	digest := sha256.Sum256(content)
	if !strings.EqualFold(hex.EncodeToString(digest[:]), expectedReportSHA256) {
		return nil, errInvalid
	}
	report, _, err := validateReport(content, copied)
	if err != nil {
		return nil, err
	}
	// Revalidate the whole source after copying, including files copied before a
	// later file. No extra payload can be silently ignored or promoted.
	finalFiles, finalDirs, err := inventory(ctx, source, limits)
	if err != nil || len(finalFiles) != len(files) || len(finalDirs) != len(dirs) {
		return nil, errInvalid
	}
	for _, file := range copied {
		before, after := files[file.Destination], finalFiles[file.Destination]
		if after == nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
			return nil, errInvalid
		}
		if err := verifyFile(ctx, source, file, before); err != nil {
			return nil, err
		}
	}
	currentReady, err := container.Lstat("READY")
	currentSnapshot, snapshotErr := container.Lstat("snapshot")
	if err != nil || snapshotErr != nil || !os.SameFile(ready, currentReady) || !currentReady.Mode().IsRegular() || !os.SameFile(si, currentSnapshot) || !currentSnapshot.IsDir() || currentSnapshot.Mode()&os.ModeSymlink != 0 {
		return nil, errInvalid
	}
	plan, err := remapDatabase(ctx, filepath.Join(directory, "data", "blue-mail.db"), report, runtimeDataRoot, runtimeMailRoot, limits)
	if err != nil {
		return nil, err
	}
	for _, item := range report.Files {
		if item.InternalDate != nil {
			if err := output.Chtimes(item.Destination, *item.InternalDate, *item.InternalDate); err != nil {
				return nil, errInvalid
			}
		}
	}
	plan.Version = 1
	plan.Notice = "Prepared restore is NOT activated: use the maintenance-window installer; never mount this tree directly or skip install. Sessions and login challenges revoked; API tokens disabled with metadata retained. Send payloads retained; canceled or restore_paused work requires explicit operator review before requeue. Pending webhook and Telegram notification payloads retained with next_attempt_at held at 9999-12-31T23:59:59Z. Unindexed candidates remain quarantined. External-account synchronization is not paused by this tool. Review worker activation before starting services; this tool never starts services. Deployment secrets and live service activation are separate."
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return nil, errInvalid
	}
	data = append(data, '\n')
	// Account for rewritten SQLite growth AND all new metadata files before
	// publishing any activation metadata. Renaming the report adds no bytes.
	finalFiles, finalDirs, err = inventory(ctx, output, limits)
	if err != nil {
		return nil, err
	}
	if len(finalFiles)+len(finalDirs) > limits.MaxEntries-3 {
		return nil, errInvalid
	}
	metadataBytes := int64(2*len(data)) + int64(len(preparedMarkerContent))
	if metadataBytes > limits.MaxBytes {
		return nil, errInvalid
	}
	remaining := limits.MaxBytes - metadataBytes
	for _, file := range finalFiles {
		if file.Size() > remaining {
			return nil, errInvalid
		}
		remaining -= file.Size()
	}
	// Reserve the new name exclusively before replacing only our own empty
	// reservation. No imported destination or previous report is overwritten.
	if err := writePreparedExclusive(output, sourceReportName, nil); err != nil {
		return nil, err
	}
	if err := output.Rename(reportName, sourceReportName); err != nil {
		return nil, errInvalid
	}
	if err := writePreparedExclusive(output, preparedMarkerName, []byte(preparedMarkerContent)); err != nil {
		return nil, err
	}
	if err := writePreparedExclusive(output, "INSTALL-PLAN.json", data); err != nil {
		return nil, errInvalid
	}
	// Keep a private copy with installed data: the root plan belongs to the
	// temporary preparation tree and is deleted by Prepared.Close after Apply.
	if err := writePreparedExclusive(output, "data/restore-install-plan.json", data); err != nil {
		return nil, errInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &Prepared{Path: directory, close: cleanup}, nil
}

func writePreparedExclusive(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return errInvalid
	}
	_, writeErr := f.Write(data)
	syncErr, closeErr := f.Sync(), f.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return errInvalid
	}
	return nil
}

func runtimeRoot(s string) bool {
	return s != "/" && strings.HasPrefix(s, "/") && path.Clean(s) == s && utf8.ValidString(s) && !strings.ContainsAny(s, "\\:\x00") && strings.IndexFunc(s, unicode.IsControl) < 0 && len(s) <= 4096
}

func rootsOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func materializeDirectory(name string) (string, error) {
	info, err := os.Lstat(name)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errInvalid
	}
	real, err := filepath.EvalSymlinks(name)
	if err != nil {
		return "", err
	}
	return filepath.Abs(real)
}

func within(root, name string) bool {
	rel, err := filepath.Rel(root, name)
	return err == nil && filepath.IsLocal(rel)
}

func allowed(name string) bool {
	if !fs.ValidPath(name) || name == "." || !utf8.ValidString(name) || len(name) > 4096 || strings.Count(name, "/") > 64 || strings.ContainsAny(name, "\\\x00") || strings.IndexFunc(name, unicode.IsControl) >= 0 || !filepath.IsLocal(filepath.FromSlash(name)) {
		return false
	}
	// 冒号：盘符式首段（"C:"）一律拦；Windows 上其余冒号是 ADS，也拦；
	// 其余平台冒号是合法文件名（附件名常带冒号），只对 mail 作用域仍要求
	// 符合 Maildir 语法，否则 ":2,S" 之类会变成额外的目录层。
	if strings.Contains(name, ":") {
		first := strings.SplitN(name, "/", 2)[0]
		if strings.Contains(first, ":") || runtime.GOOS == "windows" {
			return false
		}
		if strings.HasPrefix(name, "mail/") && !online.ValidMaildirPath(strings.TrimPrefix(name, "mail/")) {
			return false
		}
	}
	first := strings.SplitN(name, "/", 2)[0]
	return first == "data" || first == "mail" || first == "dkim"
}

func inventory(ctx context.Context, root *os.Root, limits backup.Limits) (map[string]os.FileInfo, []string, error) {
	files := map[string]os.FileInfo{}
	dirs := []string{}
	var total int64
	entries := 0
	for _, name := range []string{"data", "mail", "dkim"} {
		info, err := root.Lstat(name)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, nil, errInvalid
		}
	}
	err := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return errInvalid
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		entries++
		if entries > limits.MaxEntries || !allowed(name) {
			return errInvalid
		}
		info, err := root.Lstat(name)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return errInvalid
		}
		if info.IsDir() {
			dirs = append(dirs, name)
			return nil
		}
		if !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > limits.MaxBytes-total {
			return errInvalid
		}
		// Stat the open handle now (not a lazy Windows pathname identity).
		f, err := root.Open(name)
		if err != nil {
			return errInvalid
		}
		pinned, statErr := f.Stat()
		closeErr := f.Close()
		if statErr != nil || closeErr != nil || !pinned.Mode().IsRegular() || !os.SameFile(info, pinned) || info.Size() != pinned.Size() || !info.ModTime().Equal(pinned.ModTime()) {
			return errInvalid
		}
		total += pinned.Size()
		files[name] = pinned
		return nil
	})
	return files, dirs, err
}

func validateReport(data []byte, copied []online.CollectedFile, drivers ...string) (collectionReport, map[string]reportFile, error) {
	driver := "sqlite"
	version := 1
	databaseName := "data/blue-mail.db"
	if len(drivers) > 0 {
		driver = drivers[0]
	}
	if driver == "mysql" || driver == "postgres" {
		version = 2
		databaseName = "data/blue-mail-native.jsonl"
	} else if driver != "sqlite" {
		return collectionReport{}, nil, errInvalid
	}
	var report collectionReport
	decoder := json.NewDecoder(bytes.NewReader(data))
	if decoder.Decode(&report) != nil || decoder.Decode(new(any)) != io.EOF || report.Version != version || report.Scope != driver+"-reference-closure" || !report.Complete || len(bytes.TrimSpace(report.Summary)) == 0 || bytes.TrimSpace(report.Summary)[0] != '{' || report.Sources.Data == "" || report.Sources.Mail == "" || !validSourceRoot(report.Sources.Data) || !validSourceRoot(report.Sources.Mail) || report.Files == nil || len(report.Files)+1 != len(copied) {
		return report, nil, errInvalid
	}
	expected := map[string]reportFile{}
	for _, item := range report.Files {
		if !allowed(item.Destination) || item.Destination == reportName || item.Bytes < 0 {
			return report, nil, errInvalid
		}
		if _, exists := expected[item.Destination]; exists {
			return report, nil, errInvalid
		}
		hash, err := hex.DecodeString(item.SHA256)
		if err != nil || len(hash) != sha256.Size {
			return report, nil, errInvalid
		}
		switch item.Kind {
		case "database":
			if item.Destination != databaseName {
				return report, nil, errInvalid
			}
		case "attachment":
			if !strings.HasPrefix(item.Destination, "data/attachments/") || item.AttachmentID == "" || item.MessageID == "" {
				return report, nil, errInvalid
			}
		case "message", "reconstructed-draft":
			if !strings.HasPrefix(item.Destination, "mail/") || item.MessageID == "" {
				return report, nil, errInvalid
			}
		case "unindexed-candidate":
			if !strings.HasPrefix(item.Destination, "data/backup-unindexed/") || item.MessageID != "" || item.AttachmentID != "" {
				return report, nil, errInvalid
			}
		case "dkim":
			if !strings.HasPrefix(item.Destination, "dkim/") {
				return report, nil, errInvalid
			}
		case "branding":
			// 头像与站点图标随快照一起走，但不能带 ID，也必须落在 data/ 下的固定位置。
			if item.MessageID != "" || item.AttachmentID != "" {
				return report, nil, errInvalid
			}
			if item.Destination != "data/favicon.ico" && !strings.HasPrefix(item.Destination, "data/avatars/") {
				return report, nil, errInvalid
			}
		default:
			return report, nil, errInvalid
		}
		if item.InternalDate != nil && (item.InternalDate.IsZero() || item.Kind != "message" && item.Kind != "unindexed-candidate") {
			return report, nil, errInvalid
		}
		expected[item.Destination] = item
	}
	if expected[databaseName].Kind != "database" || len(expected)+1 != len(copied) {
		return report, nil, errInvalid
	}
	for _, item := range copied {
		if item.Destination == reportName {
			continue
		}
		want, ok := expected[item.Destination]
		if !ok || item.Bytes != want.Bytes || !strings.EqualFold(item.SHA256, want.SHA256) {
			return report, nil, errInvalid
		}
	}
	return report, expected, nil
}

func validSourceRoot(name string) bool {
	// Collector roots may be Windows paths even though runtime roots are Linux.
	return utf8.ValidString(name) && len(name) <= 4096 && strings.IndexFunc(name, unicode.IsControl) < 0 && name != "/" && name != "\\" && strings.TrimRight(name, "/\\") == name
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func verifyFile(ctx context.Context, root *os.Root, expected online.CollectedFile, observed os.FileInfo) error {
	checkParents := func() error {
		parts := strings.Split(expected.Destination, "/")
		for i := 1; i < len(parts); i++ {
			info, err := root.Lstat(strings.Join(parts[:i], "/"))
			if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return errInvalid
			}
		}
		return nil
	}
	stable := func(info os.FileInfo) bool {
		return info != nil && info.Mode().IsRegular() && os.SameFile(observed, info) && observed.Size() == info.Size() && observed.ModTime().Equal(info.ModTime())
	}
	if err := checkParents(); err != nil {
		return err
	}
	before, err := root.Lstat(expected.Destination)
	if err != nil || !stable(before) {
		return errInvalid
	}
	f, err := root.Open(expected.Destination)
	if err != nil {
		return errInvalid
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !stable(opened) {
		return errInvalid
	}
	h := sha256.New()
	n, err := io.Copy(h, contextReader{ctx, io.LimitReader(f, expected.Bytes+1)})
	if err != nil {
		return err
	}
	if n != expected.Bytes || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), expected.SHA256) {
		return errInvalid
	}
	final, err := f.Stat()
	if err != nil || !stable(final) {
		return errInvalid
	}
	pathFinal, err := root.Lstat(expected.Destination)
	if err != nil || !stable(pathFinal) {
		return errInvalid
	}
	if err := checkParents(); err != nil {
		return err
	}
	return nil
}

func remapDatabase(ctx context.Context, database string, report collectionReport, dataRoot, mailRoot string, limits backup.Limits) (plan recoveryPlan, result error) {
	name := filepath.ToSlash(database)
	if !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	// Never activate imported ON UPDATE cascades while rewriting paths. Validate
	// all foreign keys before and after instead, rejecting any resulting orphan.
	u := url.URL{Scheme: "file", Path: name, RawQuery: "mode=rw&_pragma=trusted_schema(OFF)&_pragma=foreign_keys(OFF)&_pragma=busy_timeout(100)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return plan, errInvalid
	}
	db.SetMaxOpenConns(1)
	defer func() {
		if err := db.Close(); err != nil && result == nil {
			result = errInvalid
		}
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if _, err := os.Lstat(database + suffix); !errors.Is(err, fs.ErrNotExist) && result == nil {
				result = errInvalid
			}
		}
		if info, err := os.Stat(database); (err != nil || info.Size() > limits.MaxBytes) && result == nil {
			result = errInvalid
		}
	}()
	var journal string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journal); err != nil || journal != "delete" {
		return plan, errInvalid
	}
	if err := checkDatabase(ctx, db); err != nil {
		return plan, err
	}
	tables, err := restoreTables(ctx, db)
	if err != nil {
		return plan, err
	}
	if err := checkTriggers(ctx, db); err != nil {
		return plan, err
	}
	files := make([]backup.ReferenceFile, 0, len(report.Files))
	for _, item := range report.Files {
		files = append(files, backup.ReferenceFile{Kind: item.Kind, MessageID: item.MessageID, AttachmentID: item.AttachmentID, Destination: item.Destination, Bytes: item.Bytes})
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return plan, errInvalid
	}
	defer tx.Rollback()
	unindexed, err := backup.MapRestoreReferences(ctx, tx, files, report.Sources.Data, report.Sources.Mail, dataRoot, mailRoot, false, limits.MaxEntries)
	if err != nil {
		return plan, errInvalid
	}
	plan.Unindexed += unindexed
	// Startup loads this setting over the deployment configuration. Keep
	// it aligned with the rewritten message paths in the private copy.
	if tables["system_settings"] {
		if _, err := tx.ExecContext(ctx, `UPDATE system_settings SET value=? WHERE "key"='maildirRoot'`, mailRoot); err != nil {
			return plan, errInvalid
		}
	}
	plan.SendQueue, err = pauseWork(ctx, tx, "send_queue", []string{"queued", "sending", "failed", "pending"}, []string{"delivered", "canceled"}, "canceled", limits.MaxEntries)
	if err != nil {
		return plan, err
	}
	plan.Scheduled, err = pauseWork(ctx, tx, "scheduled_sends", []string{"pending", "sending"}, []string{"sent", "failed", "canceled", "cancelled"}, "cancelled", limits.MaxEntries)
	if err != nil {
		return plan, err
	}
	if tables["local_delivery_jobs"] {
		plan.LocalDelivery, err = pauseWork(ctx, tx, "local_delivery_jobs", []string{"queued", "sending"}, []string{"delivered", "failed", "canceled", "restore_paused"}, "restore_paused", limits.MaxEntries)
		if err != nil {
			return plan, err
		}
	}
	for _, change := range []struct {
		table, predicate, statement string
		count                       *int
	}{
		{"sessions", "", "DELETE FROM sessions", &plan.SessionsRevoked},
		{"login_challenges", "", "DELETE FROM login_challenges", &plan.LoginChallengesRevoked},
		{"api_tokens", " WHERE disabled IS NOT 1", "UPDATE api_tokens SET disabled=1 WHERE disabled IS NOT 1", &plan.APITokensDisabled},
		{"system_settings", restoreRuntimePredicate, "DELETE FROM system_settings" + restoreRuntimePredicate, &plan.BackupRuntimeSettingsRemoved},
		{"status_webhook_outbox", " WHERE delivered_at IS NULL", "UPDATE status_webhook_outbox SET next_attempt_at='9999-12-31T23:59:59Z' WHERE delivered_at IS NULL", &plan.WebhookNotificationsHeld},
		{"telegram_notification_outbox", " WHERE delivered_at IS NULL", "UPDATE telegram_notification_outbox SET next_attempt_at='9999-12-31T23:59:59Z' WHERE delivered_at IS NULL", &plan.TelegramNotificationsHeld},
	} {
		if !tables[change.table] {
			continue
		}
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+change.table+change.predicate).Scan(change.count); err != nil || *change.count < 0 || *change.count > limits.MaxEntries {
			return plan, errInvalid
		}
		if _, err := tx.ExecContext(ctx, change.statement); err != nil {
			return plan, errInvalid
		}
	}
	// No payload, audit history, timestamps, attempt counts or leases are removed.
	// Existing canceled/cancelled states are excluded by the workers' due queries.
	if err := tx.Commit(); err != nil {
		return plan, errInvalid
	}
	if err := checkDatabase(ctx, db); err != nil {
		return plan, err
	}
	return plan, nil
}

func pauseWork(ctx context.Context, tx *sql.Tx, table string, active, terminal []string, canceled string, maxEntries int) (map[string]int, error) {
	counts, err := backup.PauseRestoreWork(ctx, tx, table, active, terminal, canceled, maxEntries)
	if err != nil {
		return nil, errInvalid
	}
	return counts, nil
}

// Inspect the catalog once. NOCASE also finds differently cased aliases
// that SQLite would resolve during writes. Require the canonical name and
// an ordinary table even for optional runtime data from older snapshots.
func restoreTables(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name,type,substr(sql,1,13) FROM sqlite_schema
  WHERE name COLLATE NOCASE IN ('messages','attachments','send_queue','scheduled_sends',
    'sessions','login_challenges','api_tokens','local_delivery_jobs',
    'status_webhook_outbox','telegram_notification_outbox','system_settings')`)
	if err != nil {
		return nil, errInvalid
	}
	defer rows.Close()
	found := make(map[string]bool, 11)
	for rows.Next() {
		var name, kind, prefix string
		if rows.Scan(&name, &kind, &prefix) != nil || name != strings.ToLower(name) || found[name] || kind != "table" || strings.ToLower(prefix) != "create table " {
			return nil, errInvalid
		}
		found[name] = true
	}
	if rows.Err() != nil || !found["messages"] || !found["attachments"] || !found["send_queue"] || !found["scheduled_sends"] {
		return nil, errInvalid
	}
	return found, nil
}

func checkDatabase(ctx context.Context, db *sql.DB) error {
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&result); err != nil || result != "ok" {
		return errInvalid
	}
	return checkForeignKeys(ctx, db)
}

// checkForeignKeys 只校验外键引用。需要同时执行 integrity_check 的调用方
// 应使用本函数，避免 quick_check 与 integrity_check 对同一文件重复全量扫描。
func checkForeignKeys(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return errInvalid
	}
	hasViolation := rows.Next()
	err = rows.Err()
	rows.Close()
	if err != nil || hasViolation {
		return errInvalid
	}
	return nil
}

func normalizedSQL(s string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(strings.ToLower(s)), " "), "create trigger if not exists ", "create trigger ")
}

// Keep these definitions synchronized with internal/app/message_search.go,
// app.go, and queue_leases.go. FTS updates only named content columns.
// Names alone are not authority: every imported trigger body must match too.
var knownTriggers = map[string]string{
	"messages_fts_ai": `CREATE TRIGGER messages_fts_ai AFTER INSERT ON messages BEGIN
	INSERT INTO messages_fts(rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
	VALUES(new.rowid,new.subject,new.from_addr,new.from_name,new.to_addrs,new.cc_addrs,new.bcc_addrs,new.recipient_addr,new.snippet,new.body_text); END`,
	"messages_fts_ad": `CREATE TRIGGER messages_fts_ad AFTER DELETE ON messages BEGIN
	INSERT INTO messages_fts(messages_fts,rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
	VALUES('delete',old.rowid,old.subject,old.from_addr,old.from_name,old.to_addrs,old.cc_addrs,old.bcc_addrs,old.recipient_addr,old.snippet,old.body_text); END`,
	"messages_fts_au": `CREATE TRIGGER messages_fts_au AFTER UPDATE OF subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text ON messages BEGIN
	INSERT INTO messages_fts(messages_fts,rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
	VALUES('delete',old.rowid,old.subject,old.from_addr,old.from_name,old.to_addrs,old.cc_addrs,old.bcc_addrs,old.recipient_addr,old.snippet,old.body_text);
	INSERT INTO messages_fts(rowid,subject,from_addr,from_name,to_addrs,cc_addrs,bcc_addrs,recipient_addr,snippet,body_text)
	VALUES(new.rowid,new.subject,new.from_addr,new.from_name,new.to_addrs,new.cc_addrs,new.bcc_addrs,new.recipient_addr,new.snippet,new.body_text); END`,
	"trg_mailbox_delete_telegram_outbox": `CREATE TRIGGER trg_mailbox_delete_telegram_outbox AFTER DELETE ON mailboxes BEGIN
	DELETE FROM telegram_notification_outbox WHERE mailbox_id=OLD.id; END`,
	"trg_mailbox_delete_status_webhook_outbox": `CREATE TRIGGER trg_mailbox_delete_status_webhook_outbox AFTER DELETE ON mailboxes BEGIN
	DELETE FROM status_webhook_outbox WHERE mailbox_id=OLD.id; END`,
	"trg_send_queue_delete_delivery_events": `CREATE TRIGGER trg_send_queue_delete_delivery_events AFTER DELETE ON send_queue BEGIN DELETE FROM delivery_events WHERE queue_id=OLD.id; END`,
	"trg_local_submission_cleanup": `CREATE TRIGGER trg_local_submission_cleanup AFTER DELETE ON local_delivery_jobs
   WHEN NOT EXISTS (SELECT 1 FROM local_delivery_jobs WHERE source_id=OLD.source_id)
   BEGIN DELETE FROM local_submission_envelopes WHERE source_id=OLD.source_id; END`,
}

func checkTriggers(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT tbl_name,name,sql FROM sqlite_schema WHERE type='trigger'`)
	if err != nil {
		return errInvalid
	}
	defer rows.Close()
	for rows.Next() {
		var table, name, stmt string
		if rows.Scan(&table, &name, &stmt) != nil {
			return errInvalid
		}
		if !knownTriggerTable(table) {
			return errInvalid
		}
		want, ok := knownTriggers[name]
		if !ok || normalizedSQL(want) != normalizedSQL(stmt) {
			return errInvalid
		}
	}
	if rows.Err() != nil {
		return errInvalid
	}
	return nil
}

func knownTriggerTable(table string) bool {
	switch strings.ToLower(table) {
	case "messages", "attachments", "send_queue", "scheduled_sends", "sessions", "login_challenges", "api_tokens", "local_delivery_jobs", "status_webhook_outbox", "telegram_notification_outbox", "system_settings", "mailboxes":
		return true
	default:
		return false
	}
}
