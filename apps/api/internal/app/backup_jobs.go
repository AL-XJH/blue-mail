package app

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"blue-mail-api/internal/backup"
	"blue-mail-api/internal/backup/catalog"
	"blue-mail-api/internal/backup/storage"
)

const backupQueueLimit = 16
const backupRegistryKey = "backup.queue.v1"
const backupJobPrefix = "backup.job.v1."
const backupSQLTime = "2006-01-02T15:04:05.000000000Z"
const backupMaxBytes int64 = catalog.MaxArtifactBytes
const backupLeaseTTL = 30 * time.Second

var backupJobIDPattern = regexp.MustCompile(`^bkj_[a-f0-9]{32}$`)
var backupRequestPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,80}$`)
var errBackupQueue = errors.New("backup_queue_full")
var errBackupExecution = errors.New("backup_execution_unavailable")

type backupTarget struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	Fingerprint string              `json:"fingerprint,omitempty"`
	Config      storage.Destination `json:"config"`
}

type backupJob struct {
	Kind               string                            `json:"kind,omitempty"`
	Phase              string                            `json:"phase,omitempty"`
	Recipient          string                            `json:"recipient,omitempty"`
	Summary            *OnlineBackupSummary              `json:"summary,omitempty"`
	Version            int                               `json:"version"`
	ID                 string                            `json:"id"`
	Artifact           catalog.Entry                     `json:"artifact"`
	Status             string                            `json:"status"`
	CreatedAt          time.Time                         `json:"createdAt"`
	StartedAt          *time.Time                        `json:"startedAt,omitempty"`
	CompletedAt        *time.Time                        `json:"completedAt,omitempty"`
	Targets            []backupTarget                    `json:"targets"`
	Results            []storage.Result                  `json:"results"`
	CancelRequested    bool                              `json:"cancelRequested"`
	ErrorCode          string                            `json:"errorCode,omitempty"`
	RequestFingerprint string                            `json:"requestFingerprint,omitempty"`
	WorkerToken        string                            `json:"workerToken,omitempty"`
	Retention          []backupRetentionResult           `json:"retention,omitempty"`
	Pruned             map[string]backupPruned           `json:"pruned,omitempty"`
	Restore            *backupRestoreState               `json:"restore,omitempty"`
	Discovery          *backupDiscoveryState             `json:"discovery,omitempty"`
	Transfers          map[string]backupTransferProgress `json:"transfers,omitempty"`
	ResumeCount        int                               `json:"resumeCount,omitempty"`
	ResumeAudit        []backupResumeAudit               `json:"resumeAudit,omitempty"`
}

type backupLease struct {
	ID, Token string
	Until     time.Time
}
type backupSuccess struct {
	At                 time.Time
	CreatedAt          time.Time
	Fingerprint, JobID string
}
type backupRegistry struct {
	Version int                      `json:"version"`
	Pending []string                 `json:"pending"`
	Active  *backupLease             `json:"active,omitempty"`
	Success map[string]backupSuccess `json:"success"`
}

// Explicit DTOs ensure private fingerprints and fencing tokens never escape.
type backupJobView struct {
	Kind             string                            `json:"kind"`
	Phase            string                            `json:"phase"`
	Recipient        string                            `json:"recipient,omitempty"`
	Summary          *OnlineBackupSummary              `json:"summary,omitempty"`
	ID               string                            `json:"id"`
	Artifact         catalog.Entry                     `json:"artifact"`
	Status           string                            `json:"status"`
	CreatedAt        time.Time                         `json:"createdAt"`
	StartedAt        *time.Time                        `json:"startedAt,omitempty"`
	CompletedAt      *time.Time                        `json:"completedAt,omitempty"`
	DestinationNames []string                          `json:"destinationNames"`
	Locations        []backupJobLocation               `json:"locations"`
	Results          []storage.Result                  `json:"results"`
	CancelRequested  bool                              `json:"cancelRequested"`
	ErrorCode        string                            `json:"errorCode,omitempty"`
	Retention        []backupRetentionResult           `json:"retention,omitempty"`
	Pruned           map[string]backupPruned           `json:"pruned,omitempty"`
	Restore          *backupRestoreView                `json:"restore,omitempty"`
	Discovery        *backupDiscoveryView              `json:"discovery,omitempty"`
	Transfers        map[string]backupTransferProgress `json:"transfers,omitempty"`
	ResumeCount      int                               `json:"resumeCount"`
	CanResume        bool                              `json:"canResume"`
	ResumeAudit      []backupResumeAudit               `json:"resumeAudit,omitempty"`
}

type backupJobLocation struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Endpoint string `json:"endpoint"`
	Bucket   string `json:"bucket,omitempty"`
	Prefix   string `json:"prefix,omitempty"`
	Region   string `json:"region,omitempty"`
	FolderID string `json:"folderId,omitempty"`
}

// Only committed, uncancelled discovery and restore results can be used.
func (job backupJob) resultReady() bool {
	if job.Status != "succeeded" || job.CancelRequested {
		return false
	}
	switch backupJobKind(job) {
	case "restore":
		return job.Restore != nil && job.Restore.Ready
	case "discover":
		return job.Discovery != nil && job.Discovery.Ready
	}
	return false
}

func backupJobResponse(job backupJob) backupJobView {
	names := []string{}
	locations := []backupJobLocation{}
	for _, t := range job.Targets {
		names = append(names, t.Name)
		location := backupJobLocation{ID: t.ID, Name: t.Name, Type: t.Config.Type}
		if t.Config.S3 != nil {
			location.Endpoint = t.Config.S3.Endpoint
			location.Bucket = t.Config.S3.Bucket
			location.Prefix = t.Config.S3.Prefix
			location.Region = t.Config.S3.Region
		}
		if t.Config.WebDAV != nil {
			location.Endpoint = t.Config.WebDAV.URL
		}
		if t.Config.Drive != nil {
			location.FolderID = t.Config.Drive.FolderID
		}
		locations = append(locations, location)
	}
	kind, phase := backupJobKind(job), job.Phase
	if phase == "" {
		phase = "completed"
		if job.Status == "queued" {
			phase = "queued"
		}
		if job.Status == "running" {
			phase = "uploading"
		}
	}
	view := backupJobView{Kind: kind, Phase: phase, Recipient: job.Recipient, Summary: job.Summary, ID: job.ID, Artifact: job.Artifact, Status: job.Status, CreatedAt: job.CreatedAt, StartedAt: job.StartedAt, CompletedAt: job.CompletedAt, DestinationNames: names, Locations: locations, Results: job.Results, CancelRequested: job.CancelRequested, ErrorCode: job.ErrorCode, Retention: job.Retention, Pruned: job.Pruned}
	if job.Restore != nil {
		view.Restore = &backupRestoreView{SourceJobID: job.Restore.SourceJobID, DestinationID: job.Restore.DestinationID, Manifest: job.Restore.Manifest, DiscoveryEntryID: job.Restore.DiscoveryEntryID, Ready: job.resultReady()}
	}
	if job.Discovery != nil {
		view.Discovery = &backupDiscoveryView{Count: job.Discovery.Count, Ready: job.resultReady(), SourceFolderID: job.Discovery.SourceFolderID}
	}
	view.Transfers, view.ResumeCount, view.CanResume, view.ResumeAudit = job.Transfers, job.ResumeCount, canResumeBackupUpload(job), job.ResumeAudit
	return view
}

func backupJobKind(job backupJob) string {
	if job.Kind == "" {
		return "upload"
	}
	return job.Kind
}

func validBackupJob(job backupJob) bool {
	if job.Version != 1 || !backupJobIDPattern.MatchString(job.ID) || len(job.Targets) > 16 || len(job.Transfers) > 16 || job.ResumeCount < 0 || job.ResumeCount > 10 || len(job.ResumeAudit) > 10 {
		return false
	}
	switch job.Phase {
	case "", "queued", "collecting", "encrypting", "uploading", "retaining", "downloading", "decrypting", "discovering", "completed":
	default:
		return false
	}
	switch backupJobKind(job) {
	case "upload":
		return catalog.ValidID(job.Artifact.ID) && (job.Phase == "" || job.Phase == "queued" || job.Phase == "uploading" || job.Phase == "retaining" || job.Phase == "completed")
	case "snapshot":
		return job.Recipient != "" && (catalog.ValidID(job.Artifact.ID) || job.Artifact.ID == "" && job.Phase != "uploading")
	case "restore":
		return catalog.ValidID(job.Artifact.ID) && len(job.Targets) == 1 && job.Restore != nil && backupJobIDPattern.MatchString(job.Restore.SourceJobID) && job.Restore.DestinationID == job.Targets[0].ID && (job.Phase == "downloading" || job.Phase == "decrypting" || job.Phase == "completed")
	case "discover":
		return validBackupDiscoveryJob(job)
	default:
		return false
	}
}

type backupRestoreState struct {
	SourceJobID         string           `json:"sourceJobId"`
	DestinationID       string           `json:"destinationId"`
	ObjectKey           string           `json:"objectKey"`
	Root                string           `json:"root"`
	Directory           string           `json:"directory,omitempty"`
	Manifest            *backup.Manifest `json:"manifest,omitempty"`
	Ready               bool             `json:"ready"`
	ReportSHA256        string           `json:"reportSHA256,omitempty"`
	DiscoveryEntryID    string           `json:"discoveryEntryId,omitempty"`
	SourceDestinationID string           `json:"sourceDestinationId,omitempty"`
	SourceFolderID      string           `json:"sourceFolderId,omitempty"`
}

type backupRestoreView struct {
	DiscoveryEntryID string           `json:"discoveryEntryId,omitempty"`
	SourceJobID      string           `json:"sourceJobId"`
	DestinationID    string           `json:"destinationId"`
	Manifest         *backup.Manifest `json:"manifest,omitempty"`
	Ready            bool             `json:"ready"`
}

// SQLite LIKE folds ASCII case and cannot use the binary primary key for this
// prefix. Keep that matching behavior (including malformed job keys), while
// indexing only history rows and preserving binary cursor order.
const sqliteBackupJobPredicate = "substr(key,1,length('" + backupJobPrefix + "'))='" + backupJobPrefix + "' COLLATE NOCASE"
const backupJobScanSize = 100

type sealedBackupRow struct{ key, raw string }

// A zero limit reads a single snapshot for the history API. Background tasks
// release the connection between pages. Never hold it during decryption.
func (a *App) readSealedBackupJobs(ctx context.Context, cursor string, limit int) ([]sealedBackupRow, error) {
	driver := a.config().DBDriver
	column := keyColumnSQL(driver)
	query := "SELECT " + column + ",value FROM system_settings WHERE "
	var args []any
	if driver == databaseDriverSQLite {
		query += sqliteBackupJobPredicate
	} else {
		query += column + " LIKE ?"
		args = append(args, backupJobPrefix+"%")
	}
	if limit > 0 {
		query += " AND " + column + ">? ORDER BY " + column + " LIMIT ?"
		args = append(args, cursor, limit)
	}
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var page []sealedBackupRow
	for rows.Next() {
		var job sealedBackupRow
		if err := rows.Scan(&job.key, &job.raw); err != nil {
			return nil, err
		}
		page = append(page, job)
	}
	return page, rows.Err()
}

func (a *App) backupMasterKey() ([]byte, error) {
	key, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(a.config().BackupSecretKey))
	if err != nil || len(key) != 32 {
		return nil, errBackupKey
	}
	return key, nil
}

func (a *App) backupSeal(key string, value any) (string, error) {
	crypt, err := a.backupCipher()
	if err != nil {
		return "", err
	}
	plain, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, crypt.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	raw := "v1:" + base64.StdEncoding.EncodeToString(crypt.Seal(nonce, nonce, plain, []byte(key)))
	if len(raw) > maxBackupDestinationCiphertext {
		return "", errBackupLimit
	}
	return raw, nil
}

func (a *App) backupOpen(key, raw string, dst any) error {
	var decoder backupRowDecoder
	return decoder.open(a, key, raw, dst)
}

// Scoped to one sequential scan. Keep ciphertext strings intact for CAS and
// authenticate each row with its own settings key before decoding any JSON.
type backupRowDecoder struct {
	aead   cipher.AEAD
	buffer []byte
}

func (d *backupRowDecoder) open(a *App, key, raw string, dst any) error {
	if len(raw) > maxBackupDestinationCiphertext || !strings.HasPrefix(raw, "v1:") {
		return errBackupKey
	}
	if d.aead == nil {
		crypt, err := a.backupCipher()
		if err != nil {
			return errBackupKey
		}
		d.aead = crypt
	}
	size := base64.StdEncoding.DecodedLen(len(raw) - 3)
	if cap(d.buffer) < size {
		d.buffer = make([]byte, size)
	}
	data := d.buffer[:size]
	defer clear(data)
	n, err := base64.StdEncoding.Decode(data, []byte(raw[3:]))
	nonceSize := d.aead.NonceSize()
	if err != nil || n < nonceSize+d.aead.Overhead() {
		return errBackupKey
	}
	ciphertext := data[nonceSize:n]
	plain, err := d.aead.Open(ciphertext[:0], data[:nonceSize], ciphertext, []byte(key))
	if err != nil || json.Unmarshal(plain, dst) != nil {
		return errBackupKey
	}
	return nil
}

func (a *App) backupRaw(ctx context.Context, key string) (string, error) {
	var raw string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE `+keyColumnSQL(a.config().DBDriver)+`=?`, key).Scan(&raw)
	return raw, err
}

func (a *App) backupRead(ctx context.Context, key string, dst any) (string, error) {
	raw, err := a.backupRaw(ctx, key)
	if err != nil {
		return "", err
	}
	return raw, a.backupOpen(key, raw, dst)
}

func (a *App) backupRegistry(ctx context.Context) (backupRegistry, string, error) {
	raw, err := a.backupRaw(ctx, backupRegistryKey)
	if errors.Is(err, sql.ErrNoRows) {
		return newBackupRegistry(), "", nil
	}
	if err != nil {
		return backupRegistry{}, "", err
	}
	return a.openBackupRegistry(raw)
}

func newBackupRegistry() backupRegistry {
	return backupRegistry{Version: 1, Pending: []string{}, Success: map[string]backupSuccess{}}
}

func (a *App) openBackupRegistry(raw string) (backupRegistry, string, error) {
	value := newBackupRegistry()
	if err := a.backupOpen(backupRegistryKey, raw, &value); err != nil {
		return value, "", err
	}
	if value.Version != 1 || len(value.Pending) > backupQueueLimit || len(value.Success) > 64 {
		return value, "", errBackupInvalid
	}
	for _, id := range value.Pending {
		if !backupJobIDPattern.MatchString(id) {
			return value, "", errBackupInvalid
		}
	}
	if value.Active != nil && (!backupJobIDPattern.MatchString(value.Active.ID) || value.Active.Token == "" || value.Active.Until.IsZero()) {
		return value, "", errBackupInvalid
	}
	if value.Success == nil {
		value.Success = map[string]backupSuccess{}
	}
	return value, raw, nil
}

func (a *App) backupReadJob(ctx context.Context, id string) (backupJob, string, error) {
	var job backupJob
	if !backupJobIDPattern.MatchString(id) {
		return job, "", errBackupMissing
	}
	raw, err := a.backupRaw(ctx, backupJobPrefix+id)
	if errors.Is(err, sql.ErrNoRows) {
		return job, "", errBackupMissing
	}
	if err != nil {
		return job, "", err
	}
	return a.openBackupJob(id, raw)
}

func (a *App) openBackupJob(id, raw string) (backupJob, string, error) {
	var job backupJob
	if err := a.backupOpen(backupJobPrefix+id, raw, &job); err != nil {
		return job, "", err
	}
	if job.ID != id || !validBackupJob(job) {
		return job, "", errBackupInvalid
	}
	return job, raw, nil
}

// All reads finish before a Tx is reserved; no network or filesystem hashing is
// performed in a transaction or while SQLite's single connection is held.
func (a *App) backupCAS(ctx context.Context, db dbExecutor, key, previous string, value any) error {
	raw, err := a.backupSeal(key, value)
	if err != nil {
		return err
	}
	if previous == "" {
		return a.insertSealedBackupRows(ctx, db, sealedBackupRow{key, raw})
	}
	column := keyColumnSQL(a.config().DBDriver)
	result, err := db.ExecContext(ctx, `UPDATE system_settings SET value=?,updated_at=? WHERE `+column+`=? AND value=?`, raw, a.now().UTC().Format(backupSQLTime), key, previous)
	return backupAffectedRows(result, err, 1)
}

// Insert authenticated rows exactly as preflight sized them. Multi-row callers
// must roll back their transaction on any conflict, including a partial insert.
func (a *App) insertSealedBackupRows(ctx context.Context, db dbExecutor, rows ...sealedBackupRow) error {
	if len(rows) == 0 {
		return nil
	}
	driver := a.config().DBDriver
	column := keyColumnSQL(driver)
	stamp := a.now().UTC().Format(backupSQLTime)
	args := make([]any, 0, len(rows)*3)
	for _, row := range rows {
		args = append(args, row.key, row.raw, stamp)
	}
	tuples := strings.TrimSuffix(strings.Repeat("(?,?,?),", len(rows)), ",")
	query := insertIgnoreSQL(driver, "INSERT INTO system_settings("+column+",value,updated_at) VALUES"+tuples, "("+column+")")
	result, err := db.ExecContext(ctx, query, args...)
	return backupAffectedRows(result, err, int64(len(rows)))
}

func backupAffectedRows(result sql.Result, err error, want int64) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != want {
		return errBackupConflict
	}
	return nil
}

// The registry CAS (or locked comparison) pins the lease version, but a
// blocked write can outlive that version's deadline. Check again after the
// last write, while the registry is still locked, before publishing anything.
func (a *App) endBackupLeaseWrite(tx *sql.Tx, until time.Time, err error) error {
	if err == nil && !until.After(a.now()) {
		err = errBackupConflict
	}
	if err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Lock settings in the same order for schedule edits and job admissions.
// Comparing the password generation allows saving the same password again
// without invalidating an existing binding when the ciphertext changes.
func (a *App) checkBackupConfigurationTx(ctx context.Context, tx *sql.Tx, vaultRaw, recipient string) error {
	if err := a.backupCASCompare(ctx, tx, backupDestinationSetting, vaultRaw); err != nil || recipient == "" {
		return err
	}
	raw, err := a.backupSettingForUpdate(ctx, tx, backupEncryptionSetting)
	if err != nil {
		return err
	}
	var record backupEncryptionRecord
	if err := a.backupOpen(backupEncryptionSetting, raw, &record); err != nil {
		return err
	}
	if record.Version != 1 || record.Mode != "password" || !validStoredBackupPassword(record.Password) || "password:"+record.Generation != recipient {
		return errBackupConflict
	}
	return nil
}

func (a *App) backupSettingForUpdate(ctx context.Context, db *sql.Tx, key string) (string, error) {
	column := keyColumnSQL(a.config().DBDriver)
	var current string
	query := "SELECT value FROM system_settings WHERE " + column + "=?"
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		query += " FOR UPDATE"
	}
	err := db.QueryRowContext(ctx, query, key).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errBackupConflict
	}
	return current, err
}

// Compare without re-encrypting an unchanged row and rotating its revision.
func (a *App) backupCASCompare(ctx context.Context, db *sql.Tx, key, previous string) error {
	current, err := a.backupSettingForUpdate(ctx, db, key)
	if err != nil {
		return err
	}
	if current != previous {
		return errBackupConflict
	}
	return nil
}

func backupTargetFingerprint(record backupDestinationRecord) string {
	record.KeepLast = 0 // Retention changes do not rebind credentials or disable daily schedules.
	record.Config.Name = ""
	record.Config.Disabled = false
	if record.Config.Type == "drive" && record.Credentials.DriveAuthID != "" {
		record.Credentials.DriveAccessToken = ""
		record.Credentials.DriveRefreshToken = ""
		record.Credentials.DriveTokenExpiry = time.Time{}
	}
	hash := sha256.Sum256([]byte(jsonEncode(record)))
	return hex.EncodeToString(hash[:])
}

// An identical request may have committed between the initial job lookup
// and queue admission. Preserve the admission error only if no job won.
func (a *App) replayBackupRequest(ctx context.Context, id, kind, fingerprint string, absent error) (backupJob, error) {
	existing, _, err := a.backupReadJob(ctx, id)
	if errors.Is(err, errBackupMissing) {
		return backupJob{}, absent
	}
	if err != nil {
		return backupJob{}, err
	}
	if backupJobKind(existing) != kind || existing.RequestFingerprint != fingerprint {
		return backupJob{}, errBackupConflict
	}
	return existing, nil
}

func (a *App) beginBackupArtifactAdmission() (func(), error) {
	release, err := catalog.BeginAdmission(a.config().BackupArtifactDir)
	if errors.Is(err, catalog.ErrBusy) {
		return nil, errBackupConflict
	}
	if err != nil {
		return nil, errBackupExecution
	}
	return release, nil
}

func (a *App) enqueueBackupUpload(ctx context.Context, actorID, requestID, artifactID string, ids []string, expectedRevision ...string) (backupJob, error) {
	return a.enqueueBackupJob(ctx, actorID, requestID, artifactID, ids, "upload", "", expectedRevision...)
}

func (a *App) enqueueBackupSnapshot(ctx context.Context, actorID, requestID string, ids []string, revision, expectedRecipient string) (backupJob, error) {
	return a.enqueueBackupJob(ctx, actorID, requestID, "", ids, "snapshot", expectedRecipient, revision)
}

func (a *App) enqueueBackupJob(ctx context.Context, actorID, requestID, artifactID string, ids []string, kind, expectedRecipient string, expectedRevision ...string) (backupJob, error) {
	return a.enqueueBackupJobGuarded(ctx, actorID, requestID, artifactID, ids, kind, expectedRecipient, expectedRevision, nil)
}

// guard participates in the same transaction as the queue/job insertion. Daily
// schedule cursors must never advance separately from their durable work item.
func (a *App) enqueueBackupJobGuarded(ctx context.Context, actorID, requestID, artifactID string, ids []string, kind, expectedRecipient string, expectedRevision []string, guard func(dbExecutor) error) (backupJob, error) {
	var empty backupJob
	if a.config().BackupArtifactDir == "" {
		return empty, errBackupExecution
	}
	if (kind != "upload" && kind != "snapshot") || !backupRequestPattern.MatchString(requestID) || kind == "upload" && !catalog.ValidID(artifactID) || kind == "snapshot" && expectedRecipient == "" || len(ids) < 1 || len(ids) > 16 {
		return empty, errBackupInvalid
	}
	ids = append([]string(nil), ids...)
	sort.Strings(ids)
	for i, id := range ids {
		if id == "" || i > 0 && ids[i-1] == id {
			return empty, errBackupInvalid
		}
	}
	identity := sha256.Sum256([]byte(actorID + "\x00" + requestID))
	id := "bkj_" + hex.EncodeToString(identity[:16])
	fingerprintInput := artifactID + "\x00" + strings.Join(ids, "\x00")
	if kind == "snapshot" {
		fingerprintInput = "snapshot\x00" + expectedRecipient + "\x00" + fingerprintInput
	}
	fingerprint := sha256.Sum256([]byte(fingerprintInput))
	requestFingerprint := hex.EncodeToString(fingerprint[:])
	replay := func(absent error) (backupJob, error) {
		return a.replayBackupRequest(ctx, id, kind, requestFingerprint, absent)
	}
	if existing, err := replay(errBackupMissing); !errors.Is(err, errBackupMissing) {
		return existing, err
	}
	registry, registryRaw, err := a.backupRegistry(ctx)
	if err != nil {
		return empty, err
	}
	if len(registry.Pending) >= backupQueueLimit {
		return replay(errBackupQueue)
	}
	var entry catalog.Entry
	recipient := ""
	if kind == "snapshot" {
		recipient, err = a.backupCaptureConfigurationFor(ctx)
		if err != nil {
			return empty, err
		}
		if recipient != expectedRecipient {
			return empty, errBackupConflict
		}
	} else {
		key, err := a.backupMasterKey()
		if err != nil {
			return empty, err
		}
		defer clear(key)
		release, err := a.beginBackupArtifactAdmission()
		if err != nil {
			return empty, err
		}
		defer release()
		file, opened, err := catalog.Open(a.config().BackupArtifactDir, artifactID, key, backupMaxBytes)
		if err != nil {
			return empty, errBackupExecution
		}
		file.Close()
		entry = opened
	}
	vault, vaultRaw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return empty, err
	}
	if len(expectedRevision) > 0 && expectedRevision[0] != backupRevision(vaultRaw) {
		return empty, errBackupConflict
	}
	byID := map[string]backupDestinationRecord{}
	for _, record := range vault.Items {
		byID[record.Config.ID] = record
	}
	job := backupJob{Kind: kind, Phase: "queued", Recipient: recipient, Version: 1, ID: id, Artifact: entry, Status: "queued", CreatedAt: a.now().UTC(), Targets: []backupTarget{}, Results: []storage.Result{}, RequestFingerprint: requestFingerprint}
	var drive backupDriveGuard
	for _, id := range ids {
		record, ok := byID[id]
		if !ok || record.Config.Disabled {
			return empty, errBackupInvalid
		}
		if !drive.accepts(ctx, a, record) {
			return empty, errBackupAuth
		}
		job.Targets = append(job.Targets, backupTarget{ID: id, Name: record.Config.Name, Fingerprint: backupTargetFingerprint(record), Config: record.Config})
	}
	registry.Pending = append(registry.Pending, job.ID)
	// Reserve room for terminal per-target reports so a large metadata snapshot
	// cannot make cancellation or completion impossible under the row limit.
	sealed, err := a.backupSeal(backupJobPrefix+job.ID, job)
	if err != nil {
		return empty, err
	}
	if len(sealed) > 32<<10 {
		return empty, errBackupLimit
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	// 幂等预读在事务外；并发同 requestId 时 CAS 失败方应复用已提交的任务，
	// 而不是把重试判成冲突。
	replayConflict := func() (backupJob, error) {
		// SQLite 只有一条连接，必须先释放当前事务再读，否则复核会等待自己。
		tx.Rollback()
		return replay(errBackupConflict)
	}
	if err := a.backupCAS(ctx, tx, backupRegistryKey, registryRaw, registry); err != nil {
		if errors.Is(err, errBackupConflict) {
			return replayConflict()
		}
		return empty, err
	}
	if err := a.checkBackupConfigurationTx(ctx, tx, vaultRaw, recipient); err != nil {
		return empty, err
	}
	if err := drive.checkTx(ctx, a, tx); err != nil {
		return empty, err
	}
	if guard != nil {
		if err := guard(tx); err != nil {
			return empty, err
		}
	}
	if err := a.insertSealedBackupRows(ctx, tx, sealedBackupRow{backupJobPrefix + job.ID, sealed}); err != nil {
		if errors.Is(err, errBackupConflict) {
			return replayConflict()
		}
		return empty, err
	}
	if err := tx.Commit(); err != nil {
		return empty, err
	}
	if a.backupWake != nil {
		select {
		case a.backupWake <- struct{}{}:
		default:
		}
	}
	return job, nil
}

func (a *App) claimBackupUpload(ctx context.Context) (*backupLease, error) {
	registry, raw, err := a.backupRegistry(ctx)
	if err != nil {
		return nil, err
	}
	if registry.Active != nil {
		if registry.Active.Until.After(a.now()) {
			return nil, nil
		}
		job, jobRaw, err := a.backupReadJob(ctx, registry.Active.ID)
		if err != nil {
			// A transient read failure must leave the lease for the next claim.
			// Clearing it alone would strand a recoverable job in running forever.
			if !errors.Is(err, errBackupMissing) && !errors.Is(err, errBackupInvalid) && !errors.Is(err, errBackupKey) {
				return nil, err
			}
			// The registry decrypted successfully but this job cannot be recovered.
			// Release only the expired reference, preserving the row for inspection.
			a.log.Warn("clearing unreadable expired backup lease", "job", registry.Active.ID, "error", err)
			registry.Active = nil
			return nil, a.backupCAS(ctx, a.db, backupRegistryKey, raw, registry)
		}
		// A stale registry reference does not own a completed job or a different
		// attempt. Release only the expired slot, just as for an unreadable row.
		if job.Status != "running" || job.WorkerToken != registry.Active.Token {
			a.log.Warn("clearing stale expired backup lease", "job", job.ID)
			registry.Active = nil
			return nil, a.backupCAS(ctx, a.db, backupRegistryKey, raw, registry)
		}
		now := a.now().UTC()
		job.Status, job.ErrorCode, job.CompletedAt, job.WorkerToken = "interrupted", "lease_expired", &now, ""
		if job.Restore != nil {
			job.Restore.Ready = false
		}
		job.Phase = "completed"
		if job.Discovery != nil {
			job.Discovery.Ready = false
		}
		registry.Active = nil
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		if err := a.backupCAS(ctx, tx, backupRegistryKey, raw, registry); err != nil {
			return nil, err
		}
		if err := a.backupCAS(ctx, tx, backupJobPrefix+job.ID, jobRaw, job); err != nil {
			return nil, err
		}
		return nil, tx.Commit() // Never automatically replay an uncertain upload.
	}
	if len(registry.Pending) == 0 {
		return nil, nil
	}
	head := registry.Pending[0]
	job, jobRaw, err := a.backupReadJob(ctx, head)
	// 缺失或已终结的任务不能再执行。每次只移除一个失效引用，下一轮
	// 重新读取队列。入队、取消和续传都会更新 registry，CAS 冲突时不丢新任务。
	if errors.Is(err, errBackupMissing) || (err == nil && backupJobTerminal(job.Status)) {
		registry.Pending = registry.Pending[1:]
		if err := a.backupCAS(ctx, a.db, backupRegistryKey, raw, registry); err != nil {
			return nil, err
		}
		a.log.Warn("removed stale pending backup reference", "job", head, "status", job.Status)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if job.Status != "queued" {
		return nil, errBackupInvalid
	}
	now := a.now().UTC()
	lease := &backupLease{ID: job.ID, Token: newID("bkl"), Until: now.Add(backupLeaseTTL)}
	job.Status, job.StartedAt, job.WorkerToken = "running", &now, lease.Token
	job.Phase = "uploading"
	if backupJobKind(job) == "snapshot" {
		if job.Artifact.ID == "" {
			job.Phase = "collecting"
		}
	}
	if backupJobKind(job) == "discover" {
		job.Phase = "discovering"
	}
	registry.Pending, registry.Active = registry.Pending[1:], lease
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := a.backupCAS(ctx, tx, backupRegistryKey, raw, registry); err != nil {
		return nil, err
	}
	if err := a.backupCAS(ctx, tx, backupJobPrefix+job.ID, jobRaw, job); err != nil {
		return nil, err
	}
	if err := a.endBackupLeaseWrite(tx, lease.Until, nil); err != nil {
		return nil, err
	}
	return lease, nil
}

// Keep only the identity when scanning history. A deleted request can reuse
// its ID, and resuming a failed job starts a new attempt.
type backupAttempt struct {
	JobID, Kind, RequestFingerprint string
	CreatedAt                       time.Time
	ResumeCount                     int
}

func (job backupJob) attempt() backupAttempt {
	return backupAttempt{JobID: job.ID, Kind: job.Kind, RequestFingerprint: job.RequestFingerprint,
		CreatedAt: job.CreatedAt, ResumeCount: job.ResumeCount}
}

func (planned backupAttempt) matches(current backupJob) bool {
	return current.ID == planned.JobID && current.Kind == planned.Kind &&
		current.CreatedAt.Equal(planned.CreatedAt) && current.RequestFingerprint == planned.RequestFingerprint &&
		current.ResumeCount == planned.ResumeCount
}

func sameBackupAttempt(planned, current backupJob) bool {
	return planned.attempt().matches(current)
}

func (a *App) cancelBackupUpload(ctx context.Context, id string) error {
	var original backupJob
	for attempt := range 5 {
		job, raw, err := a.backupReadJob(ctx, id)
		if err != nil {
			return err
		}
		if attempt == 0 {
			original = job
		} else if !sameBackupAttempt(original, job) {
			return errBackupConflict
		}
		if job.Status != "queued" && job.Status != "running" {
			// Completion may race the cancel click. Cancellation is idempotent;
			// never rewrite a terminal result or misreport a config conflict.
			return nil
		}
		if job.CancelRequested {
			return nil
		}
		job.CancelRequested = true
		registry, registryRaw, err := a.backupRegistry(ctx)
		if err != nil {
			return err
		}
		registryChanged := job.Status == "queued"
		if job.Status == "queued" {
			now := a.now().UTC()
			job.Status, job.CompletedAt = "cancelled", &now
			job.Phase = "completed"
			pending := []string{}
			for _, v := range registry.Pending {
				if v != id {
					pending = append(pending, v)
				}
			}
			registry.Pending = pending
		}
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if registryChanged {
			err = a.backupCAS(ctx, tx, backupRegistryKey, registryRaw, registry)
		} else {
			err = a.backupCASCompare(ctx, tx, backupRegistryKey, registryRaw)
		}
		if err == nil {
			err = a.backupCAS(ctx, tx, backupJobPrefix+id, raw, job)
		}
		if err == nil {
			err = tx.Commit()
		} else {
			tx.Rollback()
		}
		if !errors.Is(err, errBackupConflict) {
			return err
		}
	}
	return errBackupConflict
}
