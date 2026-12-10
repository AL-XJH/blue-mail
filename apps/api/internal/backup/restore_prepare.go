package backup

import (
	"context"
	"database/sql"
	"errors"
	"runtime"
	"strings"
	"unicode/utf8"

	"lanqin-email-api/internal/backup/online"
)

// ErrUnsafeRestore marks restore staging whose references cannot be safely
// rewritten. Callers translate it to their package-specific error value.
var ErrUnsafeRestore = errors.New("restore staging is unsafe, incomplete, changed, or unsupported")

// ReferenceFile is the subset of an online backup report file needed to remap
// database paths. Both the live preparation and the maintenance installer use
// this shape so their path rules cannot drift apart.
type ReferenceFile struct {
	Kind         string
	MessageID    string
	AttachmentID string
	Destination  string
	Bytes        int64
}

// SourceRelative validates that name is below root and returns its slash
// separated relative path inside the requested data or mail scope.
func SourceRelative(root, name, scope string) (string, error) {
	if scope != "mail" && scope != "data" {
		return "", ErrUnsafeRestore
	}
	separator := "/"
	if strings.Contains(root, "\\") {
		separator = "\\"
	}
	if !strings.HasPrefix(name, root+separator) {
		return "", ErrUnsafeRestore
	}
	rel := strings.TrimPrefix(name, root+separator)
	if separator == "\\" {
		rel = strings.ReplaceAll(rel, "\\", "/")
	}
	if !utf8.ValidString(rel) || !allowed(scope+"/"+rel) {
		return "", ErrUnsafeRestore
	}
	// 反斜杠、控制字符、目录逃逸由 allowed() 兜住，剩下的冒号问题分两种：
	// 盘符式前缀（"C:/x"）在任何平台都拦；其余冒号在 Linux 上是合法文件名，
	// 备份侧本来就允许（附件名常带冒号，"Report: 2024.pdf"），恢复侧不能因为
	// 自己更严就把整份备份判成不安全。Windows 上冒号是 ADS 语法，一律拦。
	if strings.Contains(rel, ":") {
		first := rel
		if index := strings.IndexByte(rel, '/'); index >= 0 {
			first = rel[:index]
		}
		drivePrefix := len(first) == 2 && first[1] == ':' && ((first[0] >= 'A' && first[0] <= 'Z') || (first[0] >= 'a' && first[0] <= 'z'))
		if drivePrefix || runtime.GOOS == "windows" || (scope == "mail" && !online.ValidMaildirPath(rel)) {
			return "", ErrUnsafeRestore
		}
	}
	return rel, nil
}

// PauseRestoreWork cancels or pauses only active queue rows. Terminal rows are
// retained by the application's retention policy and are never rewritten here,
// so they must not consume the rewrite-entry limit.
func PauseRestoreWork(ctx context.Context, tx *sql.Tx, table string, active, terminal []string, paused string, limit int) (map[string]int, error) {
	counts := map[string]int{}
	states := map[string]bool{}
	for _, state := range active {
		states[state] = true
	}
	for _, state := range terminal {
		states[state] = false
	}
	rows, err := tx.QueryContext(ctx, "SELECT status,COUNT(*) FROM "+table+" GROUP BY status")
	if err != nil {
		return nil, ErrUnsafeRestore
	}
	total := 0
	for rows.Next() {
		var state string
		var count int
		if rows.Scan(&state, &count) != nil || count < 0 {
			rows.Close()
			return nil, ErrUnsafeRestore
		}
		enabled, ok := states[state]
		if !ok {
			rows.Close()
			return nil, ErrUnsafeRestore
		}
		if !enabled {
			continue
		}
		total += count
		if total > limit {
			rows.Close()
			return nil, ErrUnsafeRestore
		}
		counts[state] = count
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, ErrUnsafeRestore
	}
	for state := range counts {
		if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET status=? WHERE status=?", paused, state); err != nil {
			return nil, ErrUnsafeRestore
		}
	}
	return counts, nil
}

// MapRestoreReferences validates report references against the database and
// rewrites attachment and message paths. When prepared is true the database is
// already remapped, so it verifies idempotence instead of source paths.
func MapRestoreReferences(ctx context.Context, tx *sql.Tx, files []ReferenceFile, sourceData, sourceMail, dataRoot, mailRoot string, prepared bool, limit int) (int, error) {
	messages, attachments := map[string]ReferenceFile{}, map[string]ReferenceFile{}
	unindexed := 0
	for _, item := range files {
		switch item.Kind {
		case "message", "reconstructed-draft":
			if _, ok := messages[item.MessageID]; ok {
				return 0, ErrUnsafeRestore
			}
			messages[item.MessageID] = item
		case "attachment":
			if _, ok := attachments[item.AttachmentID]; ok {
				return 0, ErrUnsafeRestore
			}
			attachments[item.AttachmentID] = item
		case "unindexed-candidate":
			unindexed++
		}
	}
	type mapping struct{ id, target string }
	changes := []mapping{}
	rows, err := tx.QueryContext(ctx, "SELECT id,message_id,storage_path,size_bytes FROM attachments")
	if err != nil {
		return 0, ErrUnsafeRestore
	}
	for rows.Next() {
		var id, message, old string
		var size int64
		if rows.Scan(&id, &message, &old, &size) != nil || len(changes) >= limit {
			rows.Close()
			return 0, ErrUnsafeRestore
		}
		item, ok := attachments[id]
		target := dataRoot + "/" + strings.TrimPrefix(item.Destination, "data/")
		valid := prepared && old == target
		if !prepared {
			relative, err := SourceRelative(sourceData, old, "data")
			valid = err == nil && item.Destination == "data/"+relative
		}
		if !ok || !valid || item.MessageID != message || item.Bytes != size {
			rows.Close()
			return 0, ErrUnsafeRestore
		}
		changes = append(changes, mapping{id, target})
		delete(attachments, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(attachments) != 0 {
		return 0, ErrUnsafeRestore
	}
	for _, change := range changes {
		if _, err := tx.ExecContext(ctx, "UPDATE attachments SET storage_path=? WHERE id=?", change.target, change.id); err != nil {
			return 0, ErrUnsafeRestore
		}
	}
	changes = nil
	rows, err = tx.QueryContext(ctx, `SELECT m.id,m.raw_path,CASE WHEN EXISTS(SELECT 1 FROM external_imap_messages e WHERE e.local_message_id=m.id) OR EXISTS(SELECT 1 FROM external_imap_folder_states f WHERE f.local_folder_id=m.folder_id) THEN 1 ELSE 0 END FROM messages m`)
	if err != nil {
		return 0, ErrUnsafeRestore
	}
	count := 0
	for rows.Next() {
		var id, old string
		var external int
		if rows.Scan(&id, &old, &external) != nil {
			rows.Close()
			return 0, ErrUnsafeRestore
		}
		item, ok := messages[id]
		if old == "" && !ok && external != 0 {
			continue
		}
		count++
		if count > limit {
			rows.Close()
			return 0, ErrUnsafeRestore
		}
		target := mailRoot + "/" + strings.TrimPrefix(item.Destination, "mail/")
		valid := prepared && old == target
		if !prepared && old == "" {
			valid = item.Kind == "reconstructed-draft" && external == 0
		} else if !prepared {
			relative, err := SourceRelative(sourceMail, old, "mail")
			valid = err == nil && item.Destination == "mail/"+relative
		}
		if !ok || !valid {
			rows.Close()
			return 0, ErrUnsafeRestore
		}
		changes = append(changes, mapping{id, target})
		delete(messages, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(messages) != 0 {
		return 0, ErrUnsafeRestore
	}
	for _, change := range changes {
		if _, err := tx.ExecContext(ctx, "UPDATE messages SET raw_path=? WHERE id=?", change.target, change.id); err != nil {
			return 0, ErrUnsafeRestore
		}
	}
	return unindexed, nil
}
