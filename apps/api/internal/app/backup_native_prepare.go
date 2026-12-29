package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"blue-mail-api/internal/backup"
	"blue-mail-api/internal/backup/install"
)

const nativeRestoreActiveKey = "backup.native.restore.active.v1"

type nativeRestoreMarker struct {
	Version        int                     `json:"version"`
	Driver         string                  `json:"driver"`
	DatabaseSHA256 string                  `json:"databaseSHA256"`
	Operation      string                  `json:"operation"`
	CreatedAt      time.Time               `json:"createdAt"`
	Phase          string                  `json:"phase,omitempty"`
	Plan           *NativeInstallationPlan `json:"plan,omitempty"`
	PlanSHA256     string                  `json:"planSHA256,omitempty"`
	Journal        string                  `json:"journal,omitempty"`
	Transaction    string                  `json:"transaction,omitempty"`
}

type NativeInstallationPlan struct {
	Version                   int             `json:"version"`
	Driver                    string          `json:"driver"`
	Operation                 string          `json:"operation"`
	DatabaseSHA256            string          `json:"databaseSHA256"`
	ReportSHA256              string          `json:"reportSHA256"`
	RuntimeDataRoot           string          `json:"runtimeDataRoot"`
	RuntimeMailRoot           string          `json:"runtimeMailRoot"`
	Targets                   install.Targets `json:"targets"`
	SendQueue                 map[string]int  `json:"sendQueueCanceledByOriginalStatus"`
	Scheduled                 map[string]int  `json:"scheduledSendsCancelledByOriginalStatus"`
	LocalDelivery             map[string]int  `json:"localDeliveryPausedByOriginalStatus"`
	SessionsRevoked           int             `json:"sessionsRevoked"`
	LoginChallengesRevoked    int             `json:"loginChallengesRevoked"`
	APITokensDisabled         int             `json:"apiTokensDisabled"`
	ExternalAccountsDisabled  int             `json:"externalAccountsDisabled"`
	WebhookNotificationsHeld  int             `json:"webhookNotificationsHeld"`
	TelegramNotificationsHeld int             `json:"telegramNotificationsHeld"`
	BackupRuntimeRemoved      int             `json:"backupRuntimeRemoved"`
	Unindexed                 int             `json:"unindexed"`
	Notice                    string          `json:"notice"`
}

func readNativeRestoreMarker(ctx context.Context, query backupSnapshotQuery, driver, keyName string, forUpdate bool) (nativeRestoreMarker, string, error) {
	var raw string
	column, _ := nativeIdentifier(driver, "key")
	sql := "SELECT value FROM system_settings WHERE " + column + "=?"
	if forUpdate {
		sql += " FOR UPDATE"
	}
	if err := query.QueryRowContext(ctx, sql, keyName).Scan(&raw); err != nil {
		return nativeRestoreMarker{}, "", err
	}
	marker, err := decodeNativeRestoreMarker(raw, driver)
	if err != nil {
		return marker, "", err
	}
	return marker, raw, nil
}

func decodeNativeRestoreMarker(raw, driver string) (nativeRestoreMarker, error) {
	var marker nativeRestoreMarker
	if len(raw) > 60<<10 {
		return marker, errNativeDatabaseBackup
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&marker) != nil || decoder.Decode(new(any)) != io.EOF || marker.Version != 1 || marker.Driver != driver || len(marker.Operation) != 32 || marker.CreatedAt.IsZero() {
		return marker, errNativeDatabaseBackup
	}
	operation, err := hex.DecodeString(marker.Operation)
	if err != nil || len(operation) != 16 {
		return marker, errNativeDatabaseBackup
	}
	digest, err := hex.DecodeString(marker.DatabaseSHA256)
	if err != nil || len(digest) != sha256.Size {
		return marker, errNativeDatabaseBackup
	}
	if marker.Phase == "" {
		marker.Phase = "imported"
	}
	return marker, nil
}

func nativeRuntimeRoot(value string) bool {
	return value != "/" && strings.HasPrefix(value, "/") && path.Clean(value) == value && utf8.ValidString(value) && !strings.ContainsAny(value, "\\:\x00") && strings.IndexFunc(value, unicode.IsControl) < 0 && len(value) <= 4096
}

func PrepareNativeInstallation(ctx context.Context, cfg Config, staged, workspace, runtimeData, runtimeMail string, targets install.Targets, expectedReportSHA256 string, limits backup.Limits) (*install.Prepared, error) {
	cfg = normalizeDatabaseConfig(cfg)
	if !nativeRuntimeRoot(runtimeData) || !nativeRuntimeRoot(runtimeMail) || runtimeData == runtimeMail || strings.HasPrefix(runtimeData, runtimeMail+"/") || strings.HasPrefix(runtimeMail, runtimeData+"/") {
		return nil, errNativeDatabaseBackup
	}
	if _, err := install.CheckTargets(targets); err != nil {
		return nil, err
	}
	return install.PrepareNativeFiles(ctx, staged, workspace, cfg.DBDriver, expectedReportSHA256, limits, func(ctx context.Context, snapshot string, reportBytes []byte) (json.RawMessage, error) {
		return prepareNativeDatabaseInstallation(ctx, cfg, snapshot, reportBytes, runtimeData, runtimeMail, targets, limits)
	})
}

func prepareNativeDatabaseInstallation(ctx context.Context, cfg Config, snapshot string, reportBytes []byte, runtimeData, runtimeMail string, targets install.Targets, limits backup.Limits) (json.RawMessage, error) {
	var report OnlineBackupReport
	if json.Unmarshal(reportBytes, &report) != nil || report.Version != 2 || report.Scope != cfg.DBDriver+"-reference-closure" || !report.Complete {
		return nil, errNativeDatabaseBackup
	}
	reportDigest := sha256.Sum256(reportBytes)
	reportSHA := hex.EncodeToString(reportDigest[:])
	databaseSHA := ""
	for _, item := range report.Files {
		if item.Kind == "database" && item.Destination == "data/blue-mail-native.jsonl" {
			databaseSHA = item.SHA256
		}
	}
	file, err := os.Open(filepath.Join(snapshot, "data", "blue-mail-native.jsonl"))
	if err != nil {
		return nil, errNativeDatabaseBackup
	}
	digest := sha256.New()
	_, copyErr := io.Copy(digest, io.LimitReader(file, limits.MaxBytes+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || hex.EncodeToString(digest.Sum(nil)) != databaseSHA {
		return nil, errNativeDatabaseBackup
	}
	db, err := openNativeBackupDatabase(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, errNativeDatabaseBackup
	}
	defer conn.Close()
	unlock, err := lockExternalSchema(ctx, conn, cfg.DBDriver)
	if err != nil {
		return nil, errNativeDatabaseBackup
	}
	defer unlock()
	if _, err := nativeSchemaHeader(ctx, conn, cfg.DBDriver); err != nil {
		return nil, err
	}
	keys, err := readNativeForeignKeys(ctx, conn, cfg.DBDriver)
	if err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, errNativeDatabaseBackup
	}
	defer tx.Rollback()
	marker, raw, err := readNativeRestoreMarker(ctx, tx, cfg.DBDriver, nativeRestorePendingKey, true)
	if err != nil || marker.DatabaseSHA256 != databaseSHA || marker.Phase != "imported" && marker.Phase != "prepared" {
		return nil, errNativeDatabaseBackup
	}
	plan := NativeInstallationPlan{Version: 1, Driver: cfg.DBDriver, Operation: marker.Operation, DatabaseSHA256: databaseSHA, ReportSHA256: reportSHA, RuntimeDataRoot: runtimeData, RuntimeMailRoot: runtimeMail, Targets: targets}
	prepared := marker.Phase == "prepared"
	if prepared {
		previous := marker.Plan
		if previous == nil || previous.ReportSHA256 != reportSHA || previous.RuntimeDataRoot != runtimeData || previous.RuntimeMailRoot != runtimeMail || previous.Targets != targets {
			return nil, errNativeDatabaseBackup
		}
		plan = *previous
	}
	if err := mapNativeReferences(ctx, tx, report, runtimeData, runtimeMail, limits, prepared, &plan); err != nil {
		return nil, err
	}
	if !prepared {
		plan.SendQueue, err = pauseNativeWork(ctx, tx, "send_queue", []string{"queued", "sending", "failed", "pending"}, []string{"delivered", "canceled"}, "canceled", limits.MaxEntries)
		if err != nil {
			return nil, err
		}
		// scheduled_sends 的取消状态同时存在 canceled（发送循环/手动取消）与
		// cancelled（早期写法与恢复准备写入的暂停值）两种拼写，两者都必须
		// 视为终态：任何未识别的状态都会让 pauseNativeWork 直接拒绝准备，
		// 只要有一行 canceled 就再也无法生成原生备份/恢复。
		plan.Scheduled, err = pauseNativeWork(ctx, tx, "scheduled_sends", []string{"pending", "sending"}, []string{"sent", "failed", "canceled", "cancelled"}, "cancelled", limits.MaxEntries)
		if err != nil {
			return nil, err
		}
		plan.LocalDelivery, err = pauseNativeWork(ctx, tx, "local_delivery_jobs", []string{"queued", "sending"}, []string{"delivered", "failed", "canceled", "restore_paused"}, "restore_paused", limits.MaxEntries)
		if err != nil {
			return nil, err
		}
		if err := disableNativeRuntime(ctx, tx, cfg.DBDriver, limits.MaxEntries, &plan); err != nil {
			return nil, err
		}
	}
	if validateNativeForeignKeys(ctx, tx, cfg.DBDriver, keys) != nil {
		return nil, errNativeDatabaseBackup
	}
	if err := checkNativePreparedWork(ctx, tx); err != nil {
		return nil, err
	}
	plan.Notice = "Native restore prepared but NOT activated. Old sending canceled, local delivery paused, sessions/challenges revoked, API tokens disabled, external accounts disabled and pending notifications held. Original database and archive remain unchanged. Explicit maintenance directory switching and journal-bound activation are required; services are never started by this tool."
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil || len(data)+1 > 32<<10 {
		return nil, errNativeDatabaseBackup
	}
	data = append(data, '\n')
	planDigest := sha256.Sum256(data)
	marker.Phase, marker.Plan, marker.PlanSHA256 = "prepared", &plan, hex.EncodeToString(planDigest[:])
	value, err := json.Marshal(marker)
	if err != nil || len(value) > 60<<10 {
		return nil, errNativeDatabaseBackup
	}
	key, _ := nativeIdentifier(cfg.DBDriver, "key")
	result, err := tx.ExecContext(ctx, "UPDATE system_settings SET value=?,updated_at=? WHERE "+key+"=? AND value=?", string(value), time.Now().UTC().Format(time.RFC3339Nano), nativeRestorePendingKey, raw)
	if err != nil {
		return nil, errNativeDatabaseBackup
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return nil, errNativeDatabaseBackup
	}
	if tx.Commit() != nil {
		return nil, errNativeDatabaseBackup
	}
	return data, nil
}

func mapNativeReferences(ctx context.Context, tx *sql.Tx, report OnlineBackupReport, dataRoot, mailRoot string, limits backup.Limits, prepared bool, plan *NativeInstallationPlan) error {
	files := make([]backup.ReferenceFile, 0, len(report.Files))
	for _, item := range report.Files {
		files = append(files, backup.ReferenceFile{Kind: item.Kind, MessageID: item.MessageID, AttachmentID: item.AttachmentID, Destination: item.Destination, Bytes: item.Bytes})
	}
	unindexed, err := backup.MapRestoreReferences(ctx, tx, files, report.Sources.Data, report.Sources.Mail, dataRoot, mailRoot, prepared, limits.MaxEntries)
	if err != nil {
		return errNativeDatabaseBackup
	}
	// The settings loader overrides the configured Maildir after startup
	// validation. Rewrite only an existing override on first preparation.
	column := keyColumnSQL(plan.Driver)
	if !prepared {
		if _, err := tx.ExecContext(ctx, "UPDATE system_settings SET value=? WHERE "+column+"=?", mailRoot, "maildirRoot"); err != nil {
			return errNativeDatabaseBackup
		}
		plan.Unindexed += unindexed
		return nil
	}
	var saved string
	err = tx.QueryRowContext(ctx, "SELECT value FROM system_settings WHERE "+column+"=?", "maildirRoot").Scan(&saved)
	if err != sql.ErrNoRows && (err != nil || saved != mailRoot) {
		return errNativeDatabaseBackup
	}
	return nil
}

func pauseNativeWork(ctx context.Context, tx *sql.Tx, table string, active, terminal []string, paused string, limit int) (map[string]int, error) {
	counts, err := backup.PauseRestoreWork(ctx, tx, table, active, terminal, paused, limit)
	if err != nil {
		return nil, errNativeDatabaseBackup
	}
	return counts, nil
}

// Use the same exclusion list for export, cleanup and the final activation
// check. Qualifying key keeps the predicate portable to MySQL.
const nativeBackupRuntimePredicate = `system_settings.key IN ('` + backupRegistryKey + `','` + backupSchedulesKey + `')
 OR system_settings.key LIKE '` + backupJobPrefix + `%'
 OR system_settings.key LIKE '` + backupTransferPrefix + `%'
 OR system_settings.key LIKE '` + backupDiscoveryPrefix + `%'
 OR system_settings.key LIKE '` + backupDriveOAuthPrefix + `%'`

// Preparation and activation both require a clean snapshot. Only the
// existence of unsafe rows matters here. Keep exact counts in the plan.
func checkNativePreparedWork(ctx context.Context, db backupSnapshotQuery) error {
	const query = `SELECT EXISTS(SELECT 1 FROM sessions)
  OR EXISTS(SELECT 1 FROM login_challenges)
  OR EXISTS(SELECT 1 FROM system_settings WHERE ` + nativeBackupRuntimePredicate + `)
  OR EXISTS(SELECT 1 FROM api_tokens WHERE disabled<>1 OR disabled IS NULL)
  OR EXISTS(SELECT 1 FROM external_imap_accounts WHERE enabled<>0)
  OR EXISTS(SELECT 1 FROM send_queue WHERE status NOT IN ('delivered','canceled'))
  OR EXISTS(SELECT 1 FROM scheduled_sends WHERE status NOT IN ('sent','failed','canceled','cancelled'))
  OR EXISTS(SELECT 1 FROM local_delivery_jobs WHERE status NOT IN ('delivered','failed','canceled','restore_paused'))
  OR EXISTS(SELECT 1 FROM status_webhook_outbox WHERE delivered_at IS NULL AND next_attempt_at<>'9999-12-31T23:59:59Z')
  OR EXISTS(SELECT 1 FROM telegram_notification_outbox WHERE delivered_at IS NULL AND next_attempt_at<>'9999-12-31T23:59:59Z')`
	var unsafe bool
	if err := db.QueryRowContext(ctx, query).Scan(&unsafe); err != nil || unsafe {
		return errNativeDatabaseBackup
	}
	return nil
}

// Count all affected rows in the serializable restore transaction before
// making changes. MySQL RowsAffected would omit already-held notifications.
func disableNativeRuntime(ctx context.Context, tx *sql.Tx, driver string, maxEntries int, plan *NativeInstallationPlan) error {
	if _, err := nativeIdentifier(driver, "key"); err != nil {
		return errNativeDatabaseBackup
	}
	runtimeSettings := " WHERE " + nativeBackupRuntimePredicate
	changes := []struct {
		table, predicate, assignment string
		count                        *int
	}{
		{"sessions", "", "", &plan.SessionsRevoked},
		{"login_challenges", "", "", &plan.LoginChallengesRevoked},
		{"api_tokens", " WHERE disabled<>1 OR disabled IS NULL", "disabled=1", &plan.APITokensDisabled},
		{"external_imap_accounts", " WHERE enabled<>0", "enabled=0", &plan.ExternalAccountsDisabled},
		{"status_webhook_outbox", " WHERE delivered_at IS NULL", "next_attempt_at='9999-12-31T23:59:59Z'", &plan.WebhookNotificationsHeld},
		{"telegram_notification_outbox", " WHERE delivered_at IS NULL", "next_attempt_at='9999-12-31T23:59:59Z'", &plan.TelegramNotificationsHeld},
		{"system_settings", runtimeSettings, "", &plan.BackupRuntimeRemoved},
	}
	counts := make([]string, len(changes))
	dest := make([]any, len(changes))
	for i, c := range changes {
		counts[i] = "(SELECT COUNT(*) FROM " + c.table + c.predicate + ")"
		dest[i] = c.count
	}
	if err := tx.QueryRowContext(ctx, "SELECT "+strings.Join(counts, ",")).Scan(dest...); err != nil {
		return errNativeDatabaseBackup
	}
	for _, c := range changes {
		if *c.count < 0 || *c.count > maxEntries {
			return errNativeDatabaseBackup
		}
	}
	for _, c := range changes {
		if *c.count == 0 {
			continue
		}
		stmt := "DELETE FROM " + c.table
		if c.assignment != "" {
			stmt = "UPDATE " + c.table + " SET " + c.assignment
		}
		if _, err := tx.ExecContext(ctx, stmt+c.predicate); err != nil {
			return errNativeDatabaseBackup
		}
	}
	return nil
}
