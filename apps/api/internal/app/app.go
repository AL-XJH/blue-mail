package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"blue-mail-api/internal/backup/storage"
	"golang.org/x/crypto/bcrypt"
)

// config 返回当前配置快照。配置在运行期只有「管理员改设置」这一处会整体替换，
// 用 atomic.Pointer 发布新快照，读方永远拿到一个完整、不可变的 Config，
// 不会出现「新 SMTPHost + 旧 SMTPPort」这种撕裂读（以前的 a.cfg = next 是裸写，
// -race 直接报数据竞争，极端情况还会因为 string 头被撕裂而 panic）。
func (a *App) config() *Config {
	if ptr := a.cfgPtr.Load(); ptr != nil {
		return ptr
	}
	return &Config{}
}

// now 返回当前时间。用 atomic 指针发布，测试里换时钟（a.setNow）不会和
// 后台 worker 的读取撞成数据竞争（-race 以前会在这里报 24 个测试失败）。
func (a *App) now() time.Time {
	if f := a.nowFn.Load(); f != nil {
		return (*f)()
	}
	return time.Now()
}

// setNow 替换时钟，主要用于测试。
func (a *App) setNow(f func() time.Time) {
	a.nowFn.Store(&f)
}

// setConfig 发布一份新配置。传进来的是值，内部取地址保存，调用方之后改局部变量不会影响它。
func (a *App) setConfig(cfg Config) {
	a.cfgPtr.Store(&cfg)
}

// updateConfig 复制当前配置、改一份、再原子发布（测试和少量内部场景用）。
func (a *App) updateConfig(mutate func(cfg *Config)) {
	next := *a.config()
	mutate(&next)
	a.setConfig(next)
}

// newAppWithConfigOnly builds an App shell for offline restore helpers that
// need config and clock but must not start workers or open the main database.
func newAppWithConfigOnly(cfg Config) *App {
	a := &App{}
	a.setConfig(cfg)
	a.setNow(time.Now)
	return a
}

type App struct {
	collectionMu                   sync.Mutex
	settingsUpdateMu               sync.Mutex
	certRenewMu                    sync.Mutex
	cfgPtr                         atomic.Pointer[Config]
	db                             *sql.DB
	log                            *slog.Logger
	nowFn                          atomic.Pointer[func() time.Time]
	policy                         *HTMLPolicy
	workerCancel                   context.CancelFunc
	workerWG                       sync.WaitGroup
	health                         *appHealthState
	maildirHealth                  *maildirSyncHealthTracker
	maildirSyncMu                  sync.Mutex
	maildirMailboxCount            atomic.Int64
	maildirMessageLocksMu          sync.Mutex
	maildirMessageLocks            map[string]*maildirMessageLock
	maildirScanRoot                string
	maildirDirs                    map[string]maildirDirectorySignature
	maildirSkippedFolders          map[string]bool
	maildirRuns                    uint64
	syncEventsMu                   sync.Mutex
	syncEventClients               map[chan struct{}]string
	sseConnections                 map[string]int
	eventStreamCtx                 context.Context
	eventStreamCancel              context.CancelFunc
	externalIMAP                   externalIMAPClientFactory
	externalIMAPFolderMu           sync.Mutex
	externalIMAPSyncLocksMu        sync.Mutex
	externalIMAPSyncLocks          map[string]*sync.Mutex
	linuxDoOAuth                   linuxDoOAuthClient
	outboundWebhookRestoreID       string
	telegramAPIBaseURL             string
	messageSearchFTS               bool
	reauthInFlightMu               sync.Mutex
	reauthInFlight                 map[string]int
	workerID                       string
	backupWake                     chan struct{}
	backupRestoreMu                sync.Mutex
	backupRestoreClosed            bool
	backupRestoreRequests          chan backupRestoreExecution
	backupDownloadFile             func(context.Context, storage.Destination, string, string, string, storage.Options, storage.Credentials) (storage.DownloadReceipt, error)
	backupDiscoverIndexes          func(context.Context, storage.Destination, []byte, storage.Credentials) ([]storage.RecoveryIndexEntry, error)
	backupDriveOAuthClient         *http.Client
	statusWebhookClientMu          sync.Mutex
	statusWebhookClient            *http.Client
	backupPrepareSnapshot          func(context.Context, Config, string, OnlineBackupOptions) (*PreparedOnlineBackup, error)
	backupUploadFile               func(context.Context, *os.File, string, storage.Config, storage.Options, func(string) (storage.Credentials, error)) (storage.Report, error)
	backupVerifyRemote             func(context.Context, storage.Destination, string, string, int64, storage.Credentials) error
	backupDeleteRemote             func(context.Context, storage.Destination, string, string, int64, storage.Credentials, func(context.Context) error) error
	backupAbortTransfer            func(context.Context, storage.Destination, storage.Checkpoint, string, int64, storage.Credentials) error
	backupMaintenanceClientFactory func(string) backupMaintenanceClient
	backupMaintenanceClientMu      sync.Mutex
	backupMaintenanceSocket        string
	backupMaintenanceCached        backupMaintenanceClient
}

// refs 包括持锁者和等待者。只有发生竞争时才分配交接锁的通道。
type maildirMessageLock struct {
	ready chan struct{}
	refs  int
}

func (a *App) lockMaildirMessage(messageID string) func() {
	unlock, _ := a.lockMaildirMessageContext(context.Background(), messageID)
	return unlock
}

func (a *App) lockMaildirMessageContext(ctx context.Context, messageID string) (func(), error) {
	a.maildirMessageLocksMu.Lock()
	if a.maildirMessageLocks == nil {
		a.maildirMessageLocks = map[string]*maildirMessageLock{}
	}
	entry := a.maildirMessageLocks[messageID]
	if entry == nil {
		entry = &maildirMessageLock{}
		a.maildirMessageLocks[messageID] = entry
	} else if entry.ready == nil {
		entry.ready = make(chan struct{}, 1)
	}
	entry.refs++
	wait := entry.ready
	a.maildirMessageLocksMu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
			a.releaseMaildirMessage(messageID, entry, false)
			return nil, context.Cause(ctx)
		}
	}
	if ctx.Err() != nil {
		a.releaseMaildirMessage(messageID, entry, true)
		return nil, context.Cause(ctx)
	}
	return func() { a.releaseMaildirMessage(messageID, entry, true) }, nil
}

func (a *App) releaseMaildirMessage(messageID string, entry *maildirMessageLock, held bool) {
	a.maildirMessageLocksMu.Lock()
	entry.refs--
	if entry.refs == 0 {
		delete(a.maildirMessageLocks, messageID)
	} else if held {
		// 取消等待只移除自己的引用，不能替持锁者唤醒下一位。
		entry.ready <- struct{}{}
	}
	a.maildirMessageLocksMu.Unlock()
}

func New(cfg Config, logger *slog.Logger) (*App, error) {
	if logger == nil {
		logger = slog.Default()
	}
	cfg = normalizeDatabaseConfig(cfg)
	if err := checkRestoreActivation(cfg.DataDir); err != nil {
		return nil, err
	}

	cfg.SiteTitle = siteTitleOrDefault(cfg.SiteTitle)
	// 规则「日期」条件的解释时区：容器里进程时区多为 UTC，不显式指定就会
	// 把用户本地凌晨的邮件算到前一天。空值表示跟随进程时区。
	if zone := strings.TrimSpace(cfg.RuleTimezone); zone == "" {
		ruleDateZone.Store(nil)
	} else if location, err := time.LoadLocation(zone); err != nil {
		logger.Warn("ignoring invalid BLUE_MAIL_RULE_TIMEZONE; falling back to the process time zone", "value", zone, "err", err)
		ruleDateZone.Store(nil)
	} else {
		ruleDateZone.Store(location)
	}
	if cfg.AllowInsecureHTTP {
		// Session and OAuth state cookies lose their Secure attribute in this mode,
		// so anyone on the path can lift a login. It exists for local development.
		logger.Warn("BLUE_MAIL_ALLOW_INSECURE_HTTP is enabled: session cookies are sent without Secure and non-HTTPS callbacks are accepted; do not use this in production")
	}
	if err := os.MkdirAll(filepath.Dir(cfg.DBPath), 0o755); err != nil {
		return nil, fmt.Errorf("create db dir: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "attachments"), 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}

	db, err := openDatabase(context.Background(), cfg)
	if err != nil {
		return nil, err
	}

	a := &App{db: db, log: logger, policy: NewHTMLPolicy(), health: &appHealthState{}, maildirHealth: newMaildirSyncHealthTracker(), telegramAPIBaseURL: defaultTelegramAPIBaseURL, workerID: newID("worker")}
	a.setConfig(cfg)
	a.setNow(time.Now)
	a.externalIMAP = a
	a.backupWake = make(chan struct{}, 1)
	a.backupRestoreRequests = make(chan backupRestoreExecution, 1)
	a.backupDownloadFile = storage.Download
	a.backupDiscoverIndexes = storage.DiscoverRecoveryIndexes
	a.backupUploadFile = storage.UploadFile
	a.backupVerifyRemote = storage.VerifyRemote
	a.backupDeleteRemote = storage.DeleteVerifiedGuarded
	a.backupAbortTransfer = storage.AbortCheckpoint
	a.backupPrepareSnapshot = PrepareOnlineBackup
	a.linuxDoOAuth = newLinuxDoHTTPClient()
	// 只对 SQLite 执行 PRAGMA：openDatabase 支持 mysql/postgres，这里无条件跑
	// 会在其它后端上直接失败的 SQL。
	if cfg.DBDriver == databaseDriverSQLite {
		if err := a.configureSQLite(context.Background()); err != nil {
			db.Close()
			return nil, err
		}
		if err := a.migrate(context.Background()); err != nil {
			db.Close()
			return nil, err
		}
	} else if err := initializeExternalSchema(context.Background(), db, cfg.DBDriver); err != nil {
		db.Close()
		return nil, err
	}
	a.warnMailboxLocalPartsWithRecipientDelimiter(context.Background())
	if cfg.DBDriver != databaseDriverSQLite {
		if err := checkNativeRestoreActivation(context.Background(), db, cfg.DBDriver, cfg.DataDir, cfg.MaildirRoot); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err := a.pauseRestoredOutboundWebhooks(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	if err := a.ensureDefaultMailTemplates(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	if err := a.loadPersistedSystemSettings(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	if err := a.sealPersistedSettingSecrets(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	if err := a.seed(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	a.health.schemaInitialized.Store(true)
	workerCtx, cancel := context.WithCancel(context.Background())
	a.workerCancel = cancel
	a.startWorker(func() { a.scheduledSendWorker(workerCtx) })
	if strings.TrimSpace(a.config().MaildirRoot) != "" {
		a.startWorker(func() { a.maildirWorker(workerCtx) })
	}
	a.startWorker(func() { a.sendQueueWorker(workerCtx) })
	a.startWorker(func() { a.localDeliveryWorker(workerCtx) })
	a.startWorker(func() { a.externalIMAPWorker(workerCtx) })
	a.startWorker(func() { a.smtpEventsCleanupWorker(workerCtx) })
	a.startWorker(func() { a.notificationRetentionWorker(workerCtx) })
	a.startWorker(func() { a.sessionCleanupWorker(workerCtx) })
	a.startWorker(func() { a.domainCertificateWorker(workerCtx) })
	if _, err := a.backupCipher(); err != nil {
		// 静默跳过会让「备份计划从此不执行」变成没人发现的故障。
		if a.log != nil {
			a.log.Error("backup workers not started: backup cipher unavailable", "error", err)
		}
	} else {
		a.startWorker(func() { a.backupUploadWorker(workerCtx) })
		a.startWorker(func() { a.backupScheduleWorker(workerCtx) })
	}
	if strings.TrimSpace(a.config().StatusWebhookURL) != "" {
		a.startWorker(func() { a.statusWebhookWorker(workerCtx) })
	}
	if strings.TrimSpace(a.config().NotificationSecretKey) != "" {
		a.startWorker(func() { a.telegramNotificationWorker(workerCtx) })
	}
	return a, nil
}

func (a *App) startWorker(fn func()) {
	a.health.workersExpected.Add(1)
	a.workerWG.Add(1)
	started := make(chan struct{})
	go func() {
		defer a.workerWG.Done()
		a.health.workersRunning.Add(1)
		close(started)
		defer a.health.workersRunning.Add(-1)
		// 后台循环里任何一次 panic 都会直接带走整个进程（SMTP/IMAP/网页全断），
		// 而循环体里的空指针/切片越界并不罕见。这里兜住，至少让其它 worker
		// 和服务继续活着，并把堆栈打进日志。
		defer func() {
			if recovered := recover(); recovered != nil {
				a.log.Error("background worker panicked", "panic", recovered, "stack", string(debug.Stack()))
			}
		}()
		fn()
	}()
	<-started
}

func (a *App) Close() error {
	if a == nil {
		return nil
	}
	a.StopEventStreams()
	if a.db == nil {
		return nil
	}
	a.backupRestoreMu.Lock()
	a.backupRestoreClosed = true
	a.backupRestoreMu.Unlock()
	if a.workerCancel != nil {
		a.workerCancel()
	}
	// 有上限地等：worker 里可能正卡在对端不回包的 SMTP/IMAP 读写上，
	// 无限等会让整个进程停不下来（docker stop 最后只能 SIGKILL）。
	done := make(chan struct{})
	go func() {
		a.workerWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		a.log.Warn("timed out waiting for background workers to stop", "timeout", "15s")
	}
	for a.backupRestoreRequests != nil {
		select {
		case execution := <-a.backupRestoreRequests:
			execution.clearSecrets()
		default:
			return a.db.Close()
		}
	}
	return a.db.Close()
}

func (a *App) configureSQLite(ctx context.Context) error {
	pragmas := []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA journal_mode = WAL",
		"PRAGMA busy_timeout = 5000",
		// 默认缓存只有 2MB，邮件正文+索引很容易把它冲掉；给 64MB。
		"PRAGMA cache_size = -65536",
		// 只读页走 mmap，省掉一次内核态拷贝。
		"PRAGMA mmap_size = 268435456",
		// 排序/临时表放内存，列表分页和搜索都受益。
		"PRAGMA temp_store = MEMORY",
	}
	for _, q := range pragmas {
		if _, err := a.db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// SQLite autocommits each standalone DDL statement, including a WAL sync
// for every new table or index. Group static DDL only. Data backfills and
// migrations that inspect the schema keep their own transaction boundaries.
func (a *App) execSQLiteDDL(ctx context.Context, statements []string) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, strings.Join(statements, ";\n")); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) migrate(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS users (
			id TEXT PRIMARY KEY,
			email TEXT NOT NULL UNIQUE,
			display_name TEXT NOT NULL,
			role TEXT NOT NULL CHECK(role IN ('admin','user')),
			password_hash TEXT NOT NULL,
			two_factor_secret TEXT NOT NULL DEFAULT '',
			two_factor_enabled INTEGER NOT NULL DEFAULT 0,
			two_factor_last_counter INTEGER NOT NULL DEFAULT 0,
			disabled INTEGER NOT NULL DEFAULT 0,
			mailboxes_created_total INTEGER NOT NULL DEFAULT 0,
			mailbox_quota_bonus INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS permission_groups (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			description TEXT NOT NULL DEFAULT '',
			permissions_json TEXT NOT NULL DEFAULT '[]',
			limits_json TEXT NOT NULL DEFAULT '{"maxAttachmentMb":25,"smtpDailyLimit":200,"smtpMinuteLimit":20,"imapMinuteLimit":200,"pop3MinuteLimit":150}',
			system INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS user_permission_groups (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			group_id TEXT NOT NULL REFERENCES permission_groups(id) ON DELETE CASCADE,
			created_at TEXT NOT NULL,
			PRIMARY KEY(user_id, group_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_user_permission_groups_group ON user_permission_groups(group_id, user_id)`,
		`CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			token_hash TEXT NOT NULL UNIQUE,
			expires_at TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions(expires_at)`,
		`CREATE TABLE IF NOT EXISTS login_challenges (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			token_hash TEXT NOT NULL UNIQUE,
			expires_at TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_login_challenges_expires ON login_challenges(expires_at)`,
		loginChallengeUserIndex,
		`CREATE TABLE IF NOT EXISTS login_rate_limits (
			scope TEXT NOT NULL CHECK(scope IN ('account','ip')),
			subject_hash TEXT NOT NULL,
			failure_count INTEGER NOT NULL CHECK(failure_count > 0),
			window_started_at TEXT NOT NULL,
			blocked_until TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL,
			PRIMARY KEY(scope, subject_hash)
		)`,
		// Match the cleanup expression. An index on the raw RFC3339Nano text
		// cannot support this range scan. Keep the old index until its replacement exists.
		`CREATE INDEX IF NOT EXISTS idx_login_rate_limits_julian ON login_rate_limits(julianday(updated_at))`,
		`DROP INDEX IF EXISTS idx_login_rate_limits_updated`,
		`CREATE TABLE IF NOT EXISTS oauth_identities (
			provider TEXT NOT NULL,
			subject TEXT NOT NULL,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			username TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY(provider, subject),
			UNIQUE(user_id, provider)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_oauth_identities_user ON oauth_identities(user_id, provider)`,
		`CREATE TABLE IF NOT EXISTS oauth_login_states (
			token_hash TEXT PRIMARY KEY,
			purpose TEXT NOT NULL CHECK(purpose IN ('login','link')),
			user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
			expires_at TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_oauth_login_states_expires ON oauth_login_states(expires_at)`,
		oauthStateUserIndex,
		`CREATE TABLE IF NOT EXISTS oauth_registration_challenges (
			token_hash TEXT PRIMARY KEY,
			provider TEXT NOT NULL,
			subject TEXT NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			display_name TEXT NOT NULL DEFAULT '',
			expires_at TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_oauth_registration_challenges_expires ON oauth_registration_challenges(expires_at)`,
		`CREATE TABLE IF NOT EXISTS registration_invites (
			id TEXT PRIMARY KEY,
			code TEXT NOT NULL UNIQUE,
			max_uses INTEGER NOT NULL CHECK(max_uses > 0),
			used_count INTEGER NOT NULL DEFAULT 0 CHECK(used_count >= 0),
			permission_group_ids_json TEXT NOT NULL DEFAULT '[]',
			created_by TEXT REFERENCES users(id) ON DELETE SET NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			CHECK(used_count <= max_uses)
		)`,
		"CREATE INDEX IF NOT EXISTS " + inviteCreatorIndex,
		`CREATE INDEX IF NOT EXISTS idx_registration_invites_created_id ON registration_invites(created_at DESC,id DESC)`,
		`DROP INDEX IF EXISTS idx_registration_invites_created`,
		// mailbox_id deliberately has no foreign key: deleting a mailbox must not
		// erase the creation record, otherwise create-delete-create would reset the
		// per-day rate limit.
		`CREATE TABLE IF NOT EXISTS mailbox_creation_events (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_mailbox_creation_events_user ON mailbox_creation_events(user_id,created_at)`,
		`CREATE TABLE IF NOT EXISTS api_tokens (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			token_hash TEXT NOT NULL UNIQUE,
			last_used_at TEXT,
			expires_at TEXT NOT NULL,
			disabled INTEGER NOT NULL DEFAULT 0,
			scopes_json TEXT NOT NULL DEFAULT '["*"]',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS send_idempotency_keys (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			idempotency_key TEXT NOT NULL,
			request_hash TEXT NOT NULL,
			sent_message_id TEXT NOT NULL DEFAULT '',
			queue_id TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			PRIMARY KEY(user_id, idempotency_key)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_send_idempotency_created ON send_idempotency_keys(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_api_tokens_user ON api_tokens(user_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_api_tokens_hash ON api_tokens(token_hash)`,
		`CREATE TABLE IF NOT EXISTS system_settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		"CREATE INDEX IF NOT EXISTS idx_settings_backup_jobs ON system_settings(key) WHERE " + sqliteBackupJobPredicate,
		"CREATE INDEX IF NOT EXISTS idx_settings_backup_children ON system_settings(key COLLATE NOCASE) WHERE " + sqliteBackupChildPredicate,
		`CREATE TABLE IF NOT EXISTS mail_templates (
			key TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			subject TEXT NOT NULL,
			body_text TEXT NOT NULL,
			body_html TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS domains (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			status TEXT NOT NULL DEFAULT 'active',
			dkim_selector TEXT NOT NULL,
			dkim_public_key TEXT NOT NULL,
			dkim_private_key TEXT NOT NULL,
			dns_status TEXT NOT NULL DEFAULT 'unchecked',
			dns_checked_at TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS mailboxes (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			domain_id TEXT NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
			local_part TEXT NOT NULL,
			address TEXT NOT NULL UNIQUE,
			display_name TEXT NOT NULL,
			password_hash TEXT NOT NULL,
			quota_mb INTEGER NOT NULL DEFAULT 1024,
			status TEXT NOT NULL DEFAULT 'active',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(domain_id, local_part)
		)`,
		"CREATE INDEX IF NOT EXISTS " + mailboxDomainIndex,
		"CREATE INDEX IF NOT EXISTS " + mailboxUserIndex,
		`CREATE TABLE IF NOT EXISTS mailbox_shares (
			id TEXT PRIMARY KEY,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			owner_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			shared_with_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			scope TEXT NOT NULL CHECK(scope IN ('all','custom')),
			include_starred INTEGER NOT NULL DEFAULT 0,
			allow_attachments INTEGER NOT NULL DEFAULT 1,
			version INTEGER NOT NULL DEFAULT 1,
			expires_at TEXT,
			last_accessed_at TEXT,
			revoked_at TEXT,
			left_at TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			CHECK(owner_user_id <> shared_with_user_id),
			UNIQUE(mailbox_id, shared_with_user_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_mailbox_shares_recipient ON mailbox_shares(shared_with_user_id, expires_at, mailbox_id)`,
		"CREATE INDEX IF NOT EXISTS " + shareOwnerIndex,
		`CREATE TABLE IF NOT EXISTS mailbox_share_audit_events (
			id TEXT PRIMARY KEY,
			share_id TEXT NOT NULL REFERENCES mailbox_shares(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			actor_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
			actor_email TEXT NOT NULL DEFAULT '',
			event TEXT NOT NULL,
			details_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_mailbox_share_audit_share ON mailbox_share_audit_events(share_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS user_notifications (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			type TEXT NOT NULL,
			title TEXT NOT NULL,
			body TEXT NOT NULL,
			data_json TEXT NOT NULL DEFAULT '{}',
			dedupe_key TEXT UNIQUE,
			read_at TEXT,
			created_at TEXT NOT NULL
		)`,
		// Match the normalized UTC cursor order. The unread subset also serves the badge count.
		`CREATE INDEX IF NOT EXISTS idx_user_notifications_page ON user_notifications(user_id, ` + notificationSortTime + ` DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_user_notifications_unread ON user_notifications(user_id, ` + notificationSortTime + ` DESC, id DESC) WHERE read_at IS NULL`,
		`DROP INDEX IF EXISTS idx_user_notifications_user`,
		`CREATE TABLE IF NOT EXISTS mailbox_push_requests (
			id TEXT PRIMARY KEY, mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			from_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			to_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			status TEXT NOT NULL CHECK(status IN ('pending','accepted','rejected','cancelled','expired')),
			expires_at TEXT NOT NULL, version INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL, resolved_at TEXT, resolved_by TEXT
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_mailbox_push_one_pending ON mailbox_push_requests(mailbox_id) WHERE status='pending'`,
		`CREATE INDEX IF NOT EXISTS idx_mailbox_push_recipient ON mailbox_push_requests(to_user_id,status,created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS telegram_notification_settings (
			user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
			bot_token_ciphertext TEXT NOT NULL,
			bot_username TEXT NOT NULL DEFAULT '',
			chat_id TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			last_test_at TEXT,
			last_delivered_at TEXT,
			last_error TEXT NOT NULL DEFAULT '',
			webhook_secret TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS telegram_miniapp_replays (
			token_hash TEXT PRIMARY KEY,
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS telegram_notification_outbox (
			id TEXT PRIMARY KEY,
			event_key TEXT NOT NULL UNIQUE,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL,
			message_id TEXT NOT NULL,
			rule_id TEXT NOT NULL,
			payload_json TEXT NOT NULL,
			attempt_count INTEGER NOT NULL DEFAULT 0,
			delivered_parts INTEGER NOT NULL DEFAULT 0,
			next_attempt_at TEXT NOT NULL,
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			delivered_at TEXT,
			telegram_message_id INTEGER NOT NULL DEFAULT 0,
			chat_id TEXT NOT NULL DEFAULT '',
			lease_owner TEXT NOT NULL DEFAULT '',
			lease_token TEXT NOT NULL DEFAULT '',
			lease_until TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS idx_telegram_notification_outbox_due ON telegram_notification_outbox(delivered_at,next_attempt_at,created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_telegram_notification_outbox_user ON telegram_notification_outbox(user_id,created_at)`,
		`CREATE TRIGGER IF NOT EXISTS trg_mailbox_delete_telegram_outbox
			AFTER DELETE ON mailboxes BEGIN
				DELETE FROM telegram_notification_outbox WHERE mailbox_id=OLD.id;
			END`,
		`CREATE TABLE IF NOT EXISTS aliases (
			id TEXT PRIMARY KEY,
			domain_id TEXT NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
			source TEXT NOT NULL UNIQUE,
			destination TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		"CREATE INDEX IF NOT EXISTS " + aliasDomainIndex,
		`CREATE TABLE IF NOT EXISTS folders (
			id TEXT PRIMARY KEY,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			role TEXT NOT NULL,
			sort_order INTEGER NOT NULL DEFAULT 0,
			uid_validity INTEGER NOT NULL DEFAULT 0,
			uid_next INTEGER NOT NULL DEFAULT 1,
			highest_modseq INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			UNIQUE(mailbox_id, name)
		)`,
		`CREATE TABLE IF NOT EXISTS messages (
			id TEXT PRIMARY KEY,
			mailbox_id TEXT REFERENCES mailboxes(id) ON DELETE CASCADE,
			folder_id TEXT REFERENCES folders(id) ON DELETE CASCADE,
			recipient_addr TEXT NOT NULL DEFAULT '',
			message_uid TEXT NOT NULL,
			message_id TEXT NOT NULL,
			thread_id TEXT NOT NULL DEFAULT '',
			subject TEXT NOT NULL,
			from_addr TEXT NOT NULL,
			from_name TEXT NOT NULL DEFAULT '',
			to_addrs TEXT NOT NULL,
			cc_addrs TEXT NOT NULL DEFAULT '[]',
			bcc_addrs TEXT NOT NULL DEFAULT '[]',
			sent_at TEXT NOT NULL,
			received_at TEXT NOT NULL,
			snippet TEXT NOT NULL,
			body_text TEXT NOT NULL,
			body_html TEXT NOT NULL,
			is_read INTEGER NOT NULL DEFAULT 0,
			is_starred INTEGER NOT NULL DEFAULT 0,
			has_attachments INTEGER NOT NULL DEFAULT 0,
			size_bytes INTEGER NOT NULL DEFAULT 0,
			auth_results TEXT NOT NULL DEFAULT '',
			auth_spf TEXT NOT NULL DEFAULT 'unknown',
			auth_dkim TEXT NOT NULL DEFAULT 'unknown',
			auth_dmarc TEXT NOT NULL DEFAULT 'unknown',
			received_spf TEXT NOT NULL DEFAULT '',
			raw_path TEXT NOT NULL DEFAULT '',
			imap_uid INTEGER NOT NULL DEFAULT 0,
			imap_modseq INTEGER NOT NULL DEFAULT 1,
			draft_token TEXT NOT NULL DEFAULT '',
			reply_to TEXT NOT NULL DEFAULT '',
			in_reply_to TEXT NOT NULL DEFAULT '',
			msg_references TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_mailbox_folder_received_id ON messages(mailbox_id, folder_id, received_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_received_id ON messages(received_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_mailbox_received_id ON messages(mailbox_id, received_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_folder_read ON messages(folder_id, is_read)`,
		`CREATE INDEX IF NOT EXISTS idx_messages_mailbox_starred_received_id ON messages(mailbox_id, received_at DESC, id DESC) WHERE is_starred=1`,
		`DROP INDEX IF EXISTS idx_messages_mailbox_folder_received`,
		`DROP INDEX IF EXISTS idx_messages_mailbox_starred_received`,
		`CREATE INDEX IF NOT EXISTS idx_messages_mailbox_message_id ON messages(mailbox_id, message_id) WHERE message_id<>''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_mailbox_raw_path ON messages(mailbox_id, raw_path) WHERE raw_path <> '' AND mailbox_id IS NOT NULL`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_unregistered_raw_path ON messages(raw_path) WHERE raw_path <> '' AND mailbox_id IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_messages_maildir_backfill ON messages(created_at) WHERE raw_path='' AND mailbox_id IS NOT NULL AND mailbox_id<>'' AND folder_id IS NOT NULL AND folder_id<>''`,
		`CREATE INDEX IF NOT EXISTS idx_messages_maildir_cleanup ON messages(updated_at) WHERE raw_path<>'' AND mailbox_id IS NOT NULL AND mailbox_id<>''`,
		`CREATE TABLE IF NOT EXISTS sent_message_dedupe_keys (
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			folder_id TEXT NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
			message_id TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY(mailbox_id, folder_id, message_id)
		)`,
		`CREATE TABLE IF NOT EXISTS send_as_grants (
			id TEXT PRIMARY KEY,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			address TEXT NOT NULL,
			display_name TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(mailbox_id, address)
		)`,
		`CREATE TABLE IF NOT EXISTS send_queue (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			sent_message_id TEXT NOT NULL DEFAULT '',
			message_id TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL,
			mail_from TEXT NOT NULL,
			header_from TEXT NOT NULL,
			recipients_json TEXT NOT NULL,
			mime_base64 TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'queued',
			attempt_count INTEGER NOT NULL DEFAULT 0,
			max_attempts INTEGER NOT NULL DEFAULT 5,
			next_attempt_at TEXT NOT NULL,
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			delivered_at TEXT,
			lease_owner TEXT NOT NULL DEFAULT '',
			lease_token TEXT NOT NULL DEFAULT '',
			lease_until TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS idx_send_queue_due ON send_queue(status, next_attempt_at, created_at)`,
		`CREATE TABLE IF NOT EXISTS send_audit_events (
			id TEXT PRIMARY KEY,
			queue_id TEXT NOT NULL DEFAULT '',
			user_id TEXT NOT NULL DEFAULT '',
			mailbox_id TEXT NOT NULL DEFAULT '',
			sent_message_id TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL,
			event TEXT NOT NULL,
			status TEXT NOT NULL,
			mail_from TEXT NOT NULL DEFAULT '',
			header_from TEXT NOT NULL DEFAULT '',
			recipients_json TEXT NOT NULL DEFAULT '[]',
			error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_send_audit_events_created_id ON send_audit_events(created_at DESC,id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_send_audit_events_mailbox_created_id ON send_audit_events(mailbox_id,created_at DESC,id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_send_audit_events_event_created_id ON send_audit_events(event,created_at DESC,id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_send_audit_events_queue_created_id ON send_audit_events(queue_id,created_at,id)`,
		`DROP INDEX IF EXISTS idx_send_audit_events_created`,
		`CREATE TABLE IF NOT EXISTS delivery_events (
			id TEXT PRIMARY KEY,
			external_id TEXT NOT NULL,
			provider TEXT NOT NULL,
			queue_id TEXT NOT NULL DEFAULT '',
			sent_message_id TEXT NOT NULL DEFAULT '',
			rfc_message_id TEXT NOT NULL DEFAULT '',
			recipient TEXT NOT NULL,
			status TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			occurred_at TEXT NOT NULL,
			created_at TEXT NOT NULL,
			UNIQUE(provider, external_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_delivery_events_message ON delivery_events(sent_message_id, occurred_at, id)`,
		`CREATE INDEX IF NOT EXISTS idx_delivery_events_rfc_message ON delivery_events(rfc_message_id, occurred_at, id)`,
		`CREATE TABLE IF NOT EXISTS status_webhook_outbox (
			id TEXT PRIMARY KEY,
			event_key TEXT NOT NULL UNIQUE,
			event_type TEXT NOT NULL,
			mailbox_id TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL,
			attempt_count INTEGER NOT NULL DEFAULT 0,
			next_attempt_at TEXT NOT NULL,
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			delivered_at TEXT,
			lease_owner TEXT NOT NULL DEFAULT '',
			lease_token TEXT NOT NULL DEFAULT '',
			lease_until TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS idx_status_webhook_outbox_due ON status_webhook_outbox(delivered_at,next_attempt_at,created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_status_webhook_outbox_mailbox ON status_webhook_outbox(mailbox_id,created_at)`,
		`CREATE TRIGGER IF NOT EXISTS trg_mailbox_delete_status_webhook_outbox
			AFTER DELETE ON mailboxes BEGIN
				DELETE FROM status_webhook_outbox WHERE mailbox_id=OLD.id;
			END`,
		`CREATE TRIGGER IF NOT EXISTS trg_send_queue_delete_delivery_events
			AFTER DELETE ON send_queue BEGIN
				DELETE FROM delivery_events WHERE queue_id=OLD.id;
			END`,
		`CREATE TABLE IF NOT EXISTS attachments (
			id TEXT PRIMARY KEY,
			message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
			filename TEXT NOT NULL,
			content_type TEXT NOT NULL,
			size_bytes INTEGER NOT NULL,
			storage_path TEXT NOT NULL,
			content_id TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_attachments_message_filename ON attachments(message_id, filename)`,
		`CREATE TABLE IF NOT EXISTS scheduled_sends (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			draft_id TEXT REFERENCES messages(id) ON DELETE SET NULL,
			batch_id TEXT NOT NULL DEFAULT '',
			` + scheduledBatchRevokedColumn + `,
			` + scheduledMailboxRetriesColumn + `,
			payload_json TEXT NOT NULL,
			send_at TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			sent_at TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS idx_scheduled_sends_due ON scheduled_sends(status, send_at)`,
		`CREATE TABLE IF NOT EXISTS smtp_send_events (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			created_at TEXT NOT NULL,
			recipients INTEGER NOT NULL DEFAULT 1
		)`,
		`CREATE INDEX IF NOT EXISTS idx_smtp_send_events_user_created ON smtp_send_events(user_id, created_at)`,
		`CREATE TABLE IF NOT EXISTS imap_events (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_imap_events_user_created ON imap_events(user_id, created_at)`,
		`CREATE TABLE IF NOT EXISTS pop3_events (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pop3_events_user_created ON pop3_events(user_id, created_at)`,
		`CREATE TABLE IF NOT EXISTS external_imap_accounts (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			host TEXT NOT NULL,
			port INTEGER NOT NULL,
			tls_mode TEXT NOT NULL CHECK(tls_mode IN ('tls','starttls','plain')),
			username TEXT NOT NULL,
			password_ciphertext TEXT NOT NULL,
			auth_mode TEXT NOT NULL DEFAULT 'password' CHECK(auth_mode IN ('password','oauth2')),
			oauth_provider TEXT NOT NULL DEFAULT '',
			oauth_email TEXT NOT NULL DEFAULT '',
			oauth_access_token_ciphertext TEXT NOT NULL DEFAULT '',
			oauth_refresh_token_ciphertext TEXT NOT NULL DEFAULT '',
			oauth_expiry TEXT,
			storage_mode TEXT NOT NULL DEFAULT 'local' CHECK(storage_mode IN ('local','remote')),
			sync_read_state INTEGER NOT NULL DEFAULT 1,
			enabled INTEGER NOT NULL DEFAULT 1,
			last_sync_at TEXT,
			last_status TEXT NOT NULL DEFAULT 'idle',
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_external_imap_accounts_user_mailbox ON external_imap_accounts(user_id, mailbox_id)`,
		`CREATE INDEX IF NOT EXISTS idx_external_imap_accounts_enabled ON external_imap_accounts(enabled, updated_at)`,
		`CREATE TABLE IF NOT EXISTS external_imap_folder_states (
			account_id TEXT NOT NULL REFERENCES external_imap_accounts(id) ON DELETE CASCADE,
			remote_folder TEXT NOT NULL,
			local_folder_id TEXT NOT NULL DEFAULT '',
			uid_validity INTEGER NOT NULL DEFAULT 0,
			last_uid INTEGER NOT NULL DEFAULT 0,
			rescan_uid_validity INTEGER NOT NULL DEFAULT 0,
			last_sync_at TEXT,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY(account_id, remote_folder)
		)`,
		`CREATE TABLE IF NOT EXISTS external_imap_folder_snapshots (
			account_id TEXT PRIMARY KEY REFERENCES external_imap_accounts(id) ON DELETE CASCADE,
			payload TEXT NOT NULL,
			fetched_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS external_imap_hidden_folders (
			account_id TEXT NOT NULL REFERENCES external_imap_accounts(id) ON DELETE CASCADE,
			remote_folder TEXT NOT NULL,
			created_at TEXT NOT NULL,
			PRIMARY KEY(account_id, remote_folder)
		)`,
		`CREATE TABLE IF NOT EXISTS external_imap_messages (
			account_id TEXT NOT NULL REFERENCES external_imap_accounts(id) ON DELETE CASCADE,
			remote_folder TEXT NOT NULL,
			uid_validity INTEGER NOT NULL,
			uid INTEGER NOT NULL,
			message_id TEXT NOT NULL DEFAULT '',
			local_message_id TEXT NOT NULL DEFAULT '',
			is_read INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY(account_id, remote_folder, uid_validity, uid)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_external_imap_messages_local ON external_imap_messages(local_message_id) WHERE local_message_id <> ''`,
		`CREATE TABLE IF NOT EXISTS external_imap_sync_runs (
			id TEXT PRIMARY KEY,
			account_id TEXT NOT NULL REFERENCES external_imap_accounts(id) ON DELETE CASCADE,
			folder TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			imported INTEGER NOT NULL DEFAULT 0,
			skipped INTEGER NOT NULL DEFAULT 0,
			failed INTEGER NOT NULL DEFAULT 0,
			error TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL,
			finished_at TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS idx_external_imap_sync_runs_account_started ON external_imap_sync_runs(account_id, started_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_external_imap_sync_runs_started ON external_imap_sync_runs(started_at)`,

		`CREATE TABLE IF NOT EXISTS contacts (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			email TEXT NOT NULL,
			note TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(user_id, email)
		)`,
		`CREATE TABLE IF NOT EXISTS mail_signatures (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL,
			content TEXT NOT NULL,
			is_default INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS mail_rules (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL,
			match_mode TEXT NOT NULL DEFAULT 'all',
			conditions_json TEXT NOT NULL DEFAULT '[]',
			actions_json TEXT NOT NULL DEFAULT '[]',
			from_contains TEXT NOT NULL DEFAULT '',
			subject_contains TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			apply_to_existing INTEGER NOT NULL DEFAULT 0,
			stop_processing INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS blocked_senders (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL DEFAULT '',
			email TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(user_id, mailbox_id, email)
		)`,
		`CREATE TABLE IF NOT EXISTS allowed_senders (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL DEFAULT '',
			email TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(user_id, mailbox_id, email)
		)`,
		`CREATE TABLE IF NOT EXISTS spam_interceptions (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			message_id TEXT NOT NULL DEFAULT '',
			from_addr TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_spam_interceptions_mailbox_created ON spam_interceptions(mailbox_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_spam_interceptions_user_created ON spam_interceptions(user_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_spam_interceptions_user_message ON spam_interceptions(user_id, message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_spam_interceptions_user_mailbox_message ON spam_interceptions(user_id, mailbox_id, message_id)`,
		`DROP INDEX IF EXISTS idx_spam_interceptions_user_mailbox`,
		`CREATE TABLE IF NOT EXISTS mail_labels (
			id TEXT PRIMARY KEY,
			mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			color TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(mailbox_id, name)
		)`,
		`CREATE TABLE IF NOT EXISTS mailbox_share_folders (
			share_id TEXT NOT NULL REFERENCES mailbox_shares(id) ON DELETE CASCADE,
			folder_id TEXT NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
			PRIMARY KEY(share_id, folder_id)
		)`,
		`CREATE TABLE IF NOT EXISTS mailbox_share_labels (
			share_id TEXT NOT NULL REFERENCES mailbox_shares(id) ON DELETE CASCADE,
			label_id TEXT NOT NULL REFERENCES mail_labels(id) ON DELETE CASCADE,
			PRIMARY KEY(share_id, label_id)
		)`,
		`CREATE TABLE IF NOT EXISTS message_labels (
			message_id TEXT NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
			label_id TEXT NOT NULL REFERENCES mail_labels(id) ON DELETE CASCADE,
			created_at TEXT NOT NULL,
			PRIMARY KEY(message_id, label_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_contacts_user ON contacts(user_id, email)`,
		`CREATE INDEX IF NOT EXISTS idx_mail_signatures_user_mailbox ON mail_signatures(user_id, mailbox_id, is_default)`,
		`CREATE INDEX IF NOT EXISTS idx_mail_rules_user_mailbox ON mail_rules(user_id, mailbox_id, enabled)`,
		`CREATE INDEX IF NOT EXISTS idx_blocked_senders_user_mailbox ON blocked_senders(user_id, mailbox_id, email)`,
		`CREATE INDEX IF NOT EXISTS idx_mail_labels_mailbox ON mail_labels(mailbox_id, name)`,
		`CREATE INDEX IF NOT EXISTS idx_message_labels_label ON message_labels(label_id, message_id)`,
	}
	for _, statement := range domainCollectionSchema() {
		statement = strings.Replace(statement, "CREATE TABLE ", "CREATE TABLE IF NOT EXISTS ", 1)
		statement = strings.Replace(statement, "CREATE INDEX ", "CREATE INDEX IF NOT EXISTS ", 1)
		stmts = append(stmts, statement)
	}
	stmts = append(stmts, collectionTargetIndex)
	if err := a.execSQLiteDDL(ctx, stmts); err != nil {
		return err
	}
	if err := ensureOutboundWebhookSchema(ctx, a.db, databaseDriverSQLite); err != nil {
		return err
	}
	if err := a.migrateSpamInterceptionUniqueness(ctx); err != nil {
		return err
	}
	// 旧库的 attachments 没有 content_id；内嵌图映射依赖它，必须先 ALTER
	// 再让后面的索引/迁移使用。
	if err := a.ensureTableColumn(ctx, "attachments", "content_id", `ALTER TABLE attachments ADD COLUMN content_id TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// 分别定时发送的批次号：只有第一条排期挂 draft_id，其余靠 batch_id 关联，
	// 删草稿时才能把同一批的收件人一起取消。旧库先补列再建索引。
	if err := a.ensureTableColumn(ctx, "scheduled_sends", "batch_id", `ALTER TABLE scheduled_sends ADD COLUMN batch_id TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := a.ensureTableColumn(ctx, "scheduled_sends", "batch_revoked", "ALTER TABLE scheduled_sends ADD COLUMN "+scheduledBatchRevokedColumn); err != nil {
		return err
	}
	if err := a.ensureTableColumn(ctx, "scheduled_sends", "mailbox_retries", "ALTER TABLE scheduled_sends ADD COLUMN "+scheduledMailboxRetriesColumn); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_scheduled_sends_batch ON scheduled_sends(batch_id)`); err != nil {
		return err
	}
	// 二次验证挑战要按失败次数作废：没这列时错误验证码可以拿同一个挑战
	// 一直试到 5 分钟过期（密码 + Turnstile 只挡了第一道）。
	if err := a.ensureTableColumn(ctx, "login_challenges", "attempts", `ALTER TABLE login_challenges ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_login_challenges_expires ON login_challenges(expires_at)`); err != nil {
		return err
	}
	// 删除草稿/邮件时按 draft_id 取消排期（每条删信路径跑两次查询），
	// 没有索引就是全表扫，清空回收站时按邮件数放大。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_scheduled_sends_draft ON scheduled_sends(draft_id)`); err != nil {
		return err
	}
	// 超预算拆成多条推送时记下已发到第几段：中途失败重试不能从头再发一遍。
	if err := a.ensureTableColumn(ctx, "telegram_notification_settings", "webhook_secret", `ALTER TABLE telegram_notification_settings ADD COLUMN webhook_secret TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	// 决策2：明文 webhook_secret 就地哈希。失败不阻断启动，读路径仍兼容明文并记 Warn。
	if err := a.migrateTelegramWebhookSecrets(ctx); err != nil {
		a.log.Warn("telegram webhook secret migration failed", "error", err)
	}
	if err := a.ensureTableColumn(ctx, "telegram_notification_outbox", "telegram_message_id", `ALTER TABLE telegram_notification_outbox ADD COLUMN telegram_message_id INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := a.ensureTableColumn(ctx, "telegram_notification_outbox", "chat_id", `ALTER TABLE telegram_notification_outbox ADD COLUMN chat_id TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := a.ensureTableColumn(ctx, "telegram_notification_outbox", "delivered_parts", `ALTER TABLE telegram_notification_outbox ADD COLUMN delivered_parts INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if err := a.migrateMessagesFromName(ctx); err != nil {
		return err
	}
	if err := a.migrateMessageThreadingHeaders(ctx); err != nil {
		return err
	}
	if err := a.migrateMessageReceivedAtUTC(ctx); err != nil {
		return err
	}
	if err := a.migrateMessageReceivedAtFixedWidth(ctx); err != nil {
		return err
	}
	// 必须先补 lease 列再跑时间归一化：旧库没有 lease_until 时，
	// migrateQueueTimestampFixedWidth 的 SELECT lease_until 会直接报
	// no such column 并中止启动，后面的 ALTER 永远轮不到。
	if err := a.migrateQueueLeases(ctx); err != nil {
		return err
	}
	if err := a.migrateQueueTimestampFixedWidth(ctx); err != nil {
		return err
	}
	// 这两步要读 maildir 原始文件；它们跑在 loadPersistedSystemSettings 之前，
	// 必须先把库里保存的 maildirRoot 同步进配置，否则会把整批邮件当成越界跳过。
	a.applyPersistedMaildirRoot(ctx)
	if err := a.backfillSpamVerdicts(ctx); err != nil {
		return err
	}
	if err := a.migrateInlineImageContentIDs(ctx); err != nil {
		return err
	}
	if err := a.migrateDraftTokens(ctx); err != nil {
		return err
	}
	if err := a.backfillMessageReplyTo(ctx); err != nil {
		return err
	}
	if err := a.migrateMailLabelSortOrder(ctx); err != nil {
		return err
	}
	if err := a.migrateLabelColors(ctx); err != nil {
		return err
	}
	// 这两列必须先 ALTER 再建索引：旧库升级时 schema 里的
	// CREATE TABLE IF NOT EXISTS 是空操作，索引会因列不存在直接启动失败。
	if err := a.migrateSendQueueMessageID(ctx); err != nil {
		return err
	}
	if err := a.migrateMessageThreads(ctx); err != nil {
		return err
	}
	if err := a.migrateHotPathIndexes(ctx); err != nil {
		return err
	}
	if err := a.migrateMessageAuthentication(ctx); err != nil {
		return err
	}
	if err := a.rebuildHTMLOnlyMessageSnippets(ctx); err != nil {
		return err
	}
	if err := a.rebuildDataURIImageBodies(ctx); err != nil {
		return err
	}
	if err := a.rebuildStyleSheetMessageBodies(ctx); err != nil {
		return err
	}
	if err := a.ensureMessageSearchFTS(ctx); err != nil {
		return err
	}
	if err := a.migrateUsersForTwoFactor(ctx); err != nil {
		return err
	}
	if err := a.migrateMailRulesBuilder(ctx); err != nil {
		return err
	}
	// 不再自动删除旧版 seed 建的 "BlueMail Admin" 邮箱：这个匹配条件在真实
	// 升级库里可能命中的就是管理员唯一邮箱，删掉等于清空管理员全部邮件。
	// 保留旧邮箱无害，绝不能每次启动都执行这种破坏性迁移。
	if err := a.migratePermissionGroupLimits(ctx); err != nil {
		return err
	}
	if err := a.migrateMailboxQuota(ctx); err != nil {
		return err
	}
	if err := a.migrateInviteGroupsAndMailboxRate(ctx); err != nil {
		return err
	}
	if err := a.migrateSMTPRateRecipients(ctx); err != nil {
		return err
	}
	if err := a.migrateIMAPMetadata(ctx); err != nil {
		return err
	}
	if err := a.migrateFolderSortOrder(ctx); err != nil {
		return err
	}
	if err := a.migrateExternalIMAP(ctx); err != nil {
		return err
	}
	if err := a.migrateAPITokenScopes(ctx); err != nil {
		return err
	}
	if err := a.migrateMailboxSharing(ctx); err != nil {
		return err
	}
	if err := a.migrateMailboxShareAuditActors(ctx); err != nil {
		return err
	}
	if err := a.migrateVacation(ctx); err != nil {
		return err
	}
	if err := a.ensureDefaultPermissionGroups(ctx); err != nil {
		return err
	}
	return nil
}

func (a *App) migrateMessageThreads(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(messages)`)
	if err != nil {
		return err
	}
	columns := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		columns[name] = true
	}
	rows.Close()
	addedThreadIDColumn := false
	if !columns["thread_id"] {
		if _, err := a.db.ExecContext(ctx, `ALTER TABLE messages ADD COLUMN thread_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
		addedThreadIDColumn = true
	}
	backfillDone, err := a.startupRepairDone(ctx, "messageThreadsBackfilled")
	if err != nil {
		return err
	}
	if backfillDone && !addedThreadIDColumn {
		return nil
	}
	// Backfill deterministically from Message-ID, falling back to the row ID.
	// mailbox_id may be NULL for unregistered mail and is not needed here.
	// 老库可能一次留下上百万行待补：分批读取/提交，既不会把整表装进内存，也不会
	// 长时间占着写事务。部分索引让补完后的启动检查只扫尚未补齐的行。
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_messages_thread_id_pending ON messages(id) WHERE thread_id=''`); err != nil {
		return err
	}
	type threadBackfillItem struct {
		id, messageID, threadID string
	}
	const batchSize = 500
	lastID := ""
	for {
		rows, err := a.db.QueryContext(ctx, `SELECT id,message_id,thread_id FROM messages WHERE thread_id='' AND id>? ORDER BY id LIMIT ?`, lastID, batchSize)
		if err != nil {
			return err
		}
		items := make([]threadBackfillItem, 0, batchSize)
		for rows.Next() {
			var item threadBackfillItem
			if err := rows.Scan(&item.id, &item.messageID, &item.threadID); err != nil {
				rows.Close()
				return err
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(items) == 0 {
			break
		}
		lastID = items[len(items)-1].id
		// 逐条 autocommit 时，一次百万行的老库要在启动路径上刷百万次 fsync；中途
		// 出错还会留下「一部分补了一半」的会话归属。每批一个事务，兼顾原子性与
		// 启动阶段的写锁时长。
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, item := range items {
			threadID := item.threadID
			if threadID == "" {
				threadID = normalizeMessageID(item.messageID)
				if threadID == "" {
					threadID = item.id
				}
				if _, err := tx.ExecContext(ctx, `UPDATE messages SET thread_id=? WHERE id=?`, threadID, item.id); err != nil {
					_ = tx.Rollback()
					return err
				}
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if len(items) < batchSize {
			break
		}
	}
	return a.markStartupRepairDone(ctx, "messageThreadsBackfilled")
}

func (a *App) migrateMailboxSharing(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(mailbox_shares)`)
	if err != nil {
		return err
	}
	columns := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		columns[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	alter := []struct{ name, sql string }{
		{"allow_attachments", `ALTER TABLE mailbox_shares ADD COLUMN allow_attachments INTEGER NOT NULL DEFAULT 1`},
		{"version", `ALTER TABLE mailbox_shares ADD COLUMN version INTEGER NOT NULL DEFAULT 1`},
		{"last_accessed_at", `ALTER TABLE mailbox_shares ADD COLUMN last_accessed_at TEXT`},
		{"revoked_at", `ALTER TABLE mailbox_shares ADD COLUMN revoked_at TEXT`},
		{"left_at", `ALTER TABLE mailbox_shares ADD COLUMN left_at TEXT`},
	}
	for _, item := range alter {
		if !columns[item.name] {
			if _, err := a.db.ExecContext(ctx, item.sql); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) migrateMailboxShareAuditActors(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(mailbox_share_audit_events)`)
	if err != nil {
		return err
	}
	hasActorEmail := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "actor_email" {
			hasActorEmail = true
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if hasActorEmail {
		return nil
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE mailbox_share_audit_events_new (
		id TEXT PRIMARY KEY,
		share_id TEXT NOT NULL REFERENCES mailbox_shares(id) ON DELETE CASCADE,
		mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
		actor_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
		actor_email TEXT NOT NULL DEFAULT '',
		event TEXT NOT NULL,
		details_json TEXT NOT NULL DEFAULT '{}',
		created_at TEXT NOT NULL
	)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO mailbox_share_audit_events_new(id,share_id,mailbox_id,actor_user_id,actor_email,event,details_json,created_at)
		SELECT e.id,e.share_id,e.mailbox_id,e.actor_user_id,COALESCE(u.email,''),e.event,e.details_json,e.created_at
		FROM mailbox_share_audit_events e LEFT JOIN users u ON u.id=e.actor_user_id`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE mailbox_share_audit_events`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE mailbox_share_audit_events_new RENAME TO mailbox_share_audit_events`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_mailbox_share_audit_share ON mailbox_share_audit_events(share_id, created_at DESC)`); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) migrateAPITokenScopes(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(api_tokens)`)
	if err != nil {
		return err
	}
	hasScopes := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "scopes_json" {
			hasScopes = true
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if hasScopes {
		return nil
	}
	_, err = a.db.ExecContext(ctx, `ALTER TABLE api_tokens ADD COLUMN scopes_json TEXT NOT NULL DEFAULT '["*"]'`)
	return err
}

func (a *App) migrateMessageAuthentication(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(messages)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	alter := []struct {
		name string
		sql  string
	}{
		{"auth_results", `ALTER TABLE messages ADD COLUMN auth_results TEXT NOT NULL DEFAULT ''`},
		{"auth_spf", `ALTER TABLE messages ADD COLUMN auth_spf TEXT NOT NULL DEFAULT 'unknown'`},
		{"auth_dkim", `ALTER TABLE messages ADD COLUMN auth_dkim TEXT NOT NULL DEFAULT 'unknown'`},
		{"auth_dmarc", `ALTER TABLE messages ADD COLUMN auth_dmarc TEXT NOT NULL DEFAULT 'unknown'`},
		{"received_spf", `ALTER TABLE messages ADD COLUMN received_spf TEXT NOT NULL DEFAULT ''`},
	}
	for _, item := range alter {
		if !columns[item.name] {
			if _, err := a.db.ExecContext(ctx, item.sql); err != nil {
				return err
			}
		}
	}
	return nil
}

// startupRepairFingerprint 给一次性启动修复生成失效指纹：目前用 messages 行数。
// 行数没变说明没有新邮件入库，标记可以复用；导入/收信会改变行数，下一轮启动
// 自动重跑一次，避免「加了标记就永远不修新数据」。
func (a *App) startupRepairFingerprint(ctx context.Context) (string, error) {
	var n int64
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages`).Scan(&n); err != nil {
		return "", err
	}
	return fmt.Sprintf("v1:%d", n), nil
}

// startupRepairDone 判断一次性启动修复是否已执行过。旧库首次升级时没有标记，
// 需要完整跑一遍；写标记后后续启动直接跳过，避免每次启动都对 messages 全表扫。
func (a *App) startupRepairDone(ctx context.Context, key string) (bool, error) {
	fingerprint, err := a.startupRepairFingerprint(ctx)
	if err != nil {
		return false, err
	}
	var value string
	err = a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return value == fingerprint, nil
}

func (a *App) markStartupRepairDone(ctx context.Context, key string) error {
	fingerprint, err := a.startupRepairFingerprint(ctx)
	if err != nil {
		return err
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err = a.db.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, key, fingerprint, now)
	return err
}

// rebuildStyleSheetMessageBodies 修正旧版本已入库的「text/plain 实际是 CSS」
// 邮件：用 HTML 重新生成本文和摘要。查询先按 CSS 信号过滤，扫不到就直接返回。
func (a *App) rebuildStyleSheetMessageBodies(ctx context.Context) error {
	done, err := a.startupRepairDone(ctx, "styleSheetMessageBodiesRebuilt")
	if err != nil || done {
		return err
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id,body_text,body_html FROM messages
		WHERE body_html<>'' AND trim(body_text)<>''
		AND NOT EXISTS (SELECT 1 FROM folders WHERE id=messages.folder_id
			AND (LOWER(role)='drafts' OR LOWER(name)='drafts'))
		AND (body_text LIKE '%@media%' OR body_text LIKE '%!important%' OR body_text LIKE '%font-family:%' OR body_text LIKE '%border-collapse%')`)
	if err != nil {
		return err
	}
	type update struct {
		id, text, snippet string
	}
	updates := []update{}
	for rows.Next() {
		var id, text, bodyHTML string
		if err := rows.Scan(&id, &text, &bodyHTML); err != nil {
			_ = rows.Close()
			return err
		}
		if !looksLikeStyleSheet(text) {
			continue
		}
		clean := htmlToPlainText(bodyHTML)
		if clean == "" {
			continue
		}
		updates = append(updates, update{id: id, text: clean, snippet: snippetFrom(clean, bodyHTML)})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if len(updates) == 0 {
		return a.markStartupRepairDone(ctx, "styleSheetMessageBodiesRebuilt")
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range updates {
		if _, err := tx.ExecContext(ctx, `UPDATE messages SET body_text=?,snippet=?,updated_at=? WHERE id=?`, item.text, item.snippet, now, item.id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return a.markStartupRepairDone(ctx, "styleSheetMessageBodiesRebuilt")
}

func (a *App) rebuildHTMLOnlyMessageSnippets(ctx context.Context) error {
	done, err := a.startupRepairDone(ctx, "htmlOnlyMessageSnippetsRebuilt")
	if err != nil || done {
		return err
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id,body_html,snippet FROM messages WHERE trim(body_text)='' AND body_html<>''`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type update struct {
		id      string
		snippet string
	}
	updates := []update{}
	for rows.Next() {
		var id, bodyHTML, current string
		if err := rows.Scan(&id, &bodyHTML, &current); err != nil {
			return err
		}
		next := snippetFrom("", bodyHTML)
		if next != current {
			updates = append(updates, update{id: id, snippet: next})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(updates) == 0 {
		return a.markStartupRepairDone(ctx, "htmlOnlyMessageSnippetsRebuilt")
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range updates {
		if _, err := tx.ExecContext(ctx, `UPDATE messages SET snippet=?,updated_at=? WHERE id=?`, item.snippet, now, item.id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return a.markStartupRepairDone(ctx, "htmlOnlyMessageSnippetsRebuilt")
}

// Earlier upgrades assigned labels one row at a time. Complete any unfinished
// mailbox in one statement, preserving the order users already assigned.
func (a *App) migrateMailLabelSortOrder(ctx context.Context) error {
	if err := a.ensureTableColumn(ctx, "mail_labels", "sort_order", `ALTER TABLE mail_labels ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	var pending bool
	if err := a.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mail_labels WHERE sort_order=0)`).Scan(&pending); err != nil || !pending {
		return err
	}
	_, err := a.db.ExecContext(ctx, `WITH last_position AS MATERIALIZED (
  SELECT mailbox_id,MAX(sort_order) AS last_order FROM mail_labels GROUP BY mailbox_id
 ), missing AS MATERIALIZED (
  SELECT l.id,p.last_order+ROW_NUMBER() OVER (PARTITION BY l.mailbox_id ORDER BY l.created_at,l.id) AS position
  FROM mail_labels l JOIN last_position p ON p.mailbox_id=l.mailbox_id WHERE l.sort_order=0
 ) UPDATE mail_labels SET sort_order=missing.position FROM missing WHERE mail_labels.id=missing.id`)
	return err
}

// migrateLabelColors 一次性把旧的自动颜色（空 / #64748b / 按名字哈希的
// hsl）重排成按创建顺序均匀分布的色相，避免相邻标签颜色太接近。用户显式
// 指定的十六进制颜色保持不动。完成后写标记，后续启动不再改已有颜色。
func (a *App) migrateLabelColors(ctx context.Context) error {
	const scheme = "nippon-v1"
	var current string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key='labelColorScheme'`).Scan(&current)
	if err == nil && current == scheme {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	type labelRow struct {
		id        string
		mailboxID string
		color     string
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id,mailbox_id,COALESCE(color,'') FROM mail_labels ORDER BY mailbox_id, created_at, id`)
	if err != nil {
		return err
	}
	var labels []labelRow
	for rows.Next() {
		var item labelRow
		if err := rows.Scan(&item.id, &item.mailboxID, &item.color); err != nil {
			_ = rows.Close()
			return err
		}
		labels = append(labels, item)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	now := a.now().UTC().Format(time.RFC3339Nano)
	mailboxID := ""
	index := 0
	for _, item := range labels {
		if item.mailboxID != mailboxID {
			mailboxID = item.mailboxID
			index = 0
		}
		color := labelColorForIndex(index)
		if strings.HasPrefix(item.color, "#") && !strings.EqualFold(item.color, "#64748b") {
			color = item.color
		}
		if _, err := a.db.ExecContext(ctx, `UPDATE mail_labels SET color=?,updated_at=? WHERE id=?`, color, now, item.id); err != nil {
			return err
		}
		index++
	}
	_, err = a.db.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES('labelColorScheme',?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, scheme, now)
	return err
}

func (a *App) migrateSendQueueMessageID(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(send_queue)`)
	if err != nil {
		return err
	}
	hasMessageID := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "message_id" {
			hasMessageID = true
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !hasMessageID {
		if _, err := a.db.ExecContext(ctx, `ALTER TABLE send_queue ADD COLUMN message_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	return a.ensureSQLiteUniqueIndex(ctx,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_send_queue_mailbox_source_message_id ON send_queue(mailbox_id, source, message_id) WHERE message_id <> ''`,
		`DELETE FROM send_queue
		WHERE id IN (
			SELECT id FROM (
				SELECT id,
					ROW_NUMBER() OVER (
						PARTITION BY mailbox_id, source, message_id
						ORDER BY
							CASE status
								WHEN 'queued' THEN 0
								WHEN 'sending' THEN 1
								WHEN 'failed' THEN 2
								WHEN 'delivered' THEN 3
								ELSE 4
							END,
							created_at DESC,
							id DESC
					) AS row_num
				FROM send_queue
				WHERE message_id <> ''
			)
			WHERE row_num > 1
		)`)
}

// migrateMailboxQuota adds the per-user mailbox counters.
//
// Existing rows are backfilled from the current mailbox count. Mailboxes that
// were deleted before this migration ran cannot be recovered, so the backfilled
// total is a lower bound for pre-existing accounts. That is an accepted,
// one-time loss of precision, not a bug.
func (a *App) migrateMailboxQuota(ctx context.Context) error {
	columns, err := sqliteTableColumns(ctx, a.db, "users")
	if err != nil || columns["mailboxes_created_total"] && columns["mailbox_quota_bonus"] && columns["two_factor_last_counter"] {
		return err
	}
	// Column presence marks the one-time count as complete. If the initial
	// UPDATE fails, roll back the ALTER too so startup can retry safely.
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !columns["mailboxes_created_total"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE users ADD COLUMN mailboxes_created_total INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET mailboxes_created_total =
			(SELECT COUNT(*) FROM mailboxes WHERE mailboxes.user_id = users.id)`); err != nil {
			return err
		}
	}
	if !columns["mailbox_quota_bonus"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE users ADD COLUMN mailbox_quota_bonus INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if !columns["two_factor_last_counter"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE users ADD COLUMN two_factor_last_counter INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// migrateSMTPRateRecipients adds the per-event recipient weight.
//
// Existing rows default to 1, which is exactly what they meant: before this column
// the daily allowance was charged one unit per message regardless of how many
// addresses it carried.
func (a *App) migrateSMTPRateRecipients(ctx context.Context) error {
	columns, err := sqliteTableColumns(ctx, a.db, "smtp_send_events")
	if err != nil {
		return err
	}
	if columns["recipients"] {
		return nil
	}
	_, err = a.db.ExecContext(ctx, `ALTER TABLE smtp_send_events ADD COLUMN recipients INTEGER NOT NULL DEFAULT 1`)
	return err
}

// migrateInviteGroupsAndMailboxRate adds the invite-to-group binding column.
//
// mailbox_creation_events is created by the inline DDL above and needs no
// backfill: an empty table simply means nobody has consumed today's allowance
// yet, which is the correct state after an upgrade.
func (a *App) migrateInviteGroupsAndMailboxRate(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(registration_invites)`)
	if err != nil {
		return err
	}
	columns := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		columns[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !columns["permission_group_ids_json"] {
		if _, err := a.db.ExecContext(ctx, `ALTER TABLE registration_invites ADD COLUMN permission_group_ids_json TEXT NOT NULL DEFAULT '[]'`); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) migratePermissionGroupLimits(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(permission_groups)`)
	if err != nil {
		return err
	}
	hasLimits := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "limits_json" {
			hasLimits = true
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if hasLimits {
		return nil
	}
	_, err = a.db.ExecContext(ctx, `ALTER TABLE permission_groups ADD COLUMN limits_json TEXT NOT NULL DEFAULT '{"maxAttachmentMb":25,"smtpDailyLimit":200,"smtpMinuteLimit":20,"imapMinuteLimit":200,"pop3MinuteLimit":150}'`)
	return err
}

func (a *App) migrateMailRulesBuilder(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(mail_rules)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return err
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	alter := []struct {
		name string
		sql  string
	}{
		{"match_mode", `ALTER TABLE mail_rules ADD COLUMN match_mode TEXT NOT NULL DEFAULT 'all'`},
		{"conditions_json", `ALTER TABLE mail_rules ADD COLUMN conditions_json TEXT NOT NULL DEFAULT '[]'`},
		{"actions_json", `ALTER TABLE mail_rules ADD COLUMN actions_json TEXT NOT NULL DEFAULT '[]'`},
		{"apply_to_existing", `ALTER TABLE mail_rules ADD COLUMN apply_to_existing INTEGER NOT NULL DEFAULT 0`},
		{"stop_processing", `ALTER TABLE mail_rules ADD COLUMN stop_processing INTEGER NOT NULL DEFAULT 0`},
	}
	for _, item := range alter {
		if !columns[item.name] {
			if _, err := a.db.ExecContext(ctx, item.sql); err != nil {
				return err
			}
		}
	}
	existing, err := a.db.QueryContext(ctx, `SELECT id,from_contains,subject_contains,action,conditions_json,actions_json FROM mail_rules`)
	if err != nil {
		return err
	}
	defer existing.Close()
	type update struct {
		id         string
		conditions string
		actions    string
	}
	updates := []update{}
	for existing.Next() {
		var id, fromContains, subjectContains, action, conditionsJSON, actionsJSON string
		if err := existing.Scan(&id, &fromContains, &subjectContains, &action, &conditionsJSON, &actionsJSON); err != nil {
			return err
		}
		if conditionsJSON != "" && conditionsJSON != "[]" && actionsJSON != "" && actionsJSON != "[]" {
			continue
		}
		conditions := []MailRuleCondition{}
		if strings.TrimSpace(fromContains) != "" {
			conditions = append(conditions, MailRuleCondition{Field: "from", Operator: "contains", Value: strings.TrimSpace(fromContains)})
		}
		if strings.TrimSpace(subjectContains) != "" {
			conditions = append(conditions, MailRuleCondition{Field: "subject", Operator: "contains", Value: strings.TrimSpace(subjectContains)})
		}
		actions := []MailRuleAction{}
		if strings.TrimSpace(action) != "" {
			actions = append(actions, MailRuleAction{Type: strings.TrimSpace(action)})
		}
		condBytes, err := json.Marshal(conditions)
		if err != nil {
			return err
		}
		actionBytes, err := json.Marshal(actions)
		if err != nil {
			return err
		}
		updates = append(updates, update{id: id, conditions: string(condBytes), actions: string(actionBytes)})
	}
	for _, item := range updates {
		if _, err := a.db.ExecContext(ctx, `UPDATE mail_rules SET conditions_json=?, actions_json=? WHERE id=?`, item.conditions, item.actions, item.id); err != nil {
			return err
		}
	}
	return existing.Err()
}

func (a *App) migrateUsersForTwoFactor(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(users)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !columns["two_factor_secret"] {
		if _, err := a.db.ExecContext(ctx, `ALTER TABLE users ADD COLUMN two_factor_secret TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if !columns["two_factor_enabled"] {
		if _, err := a.db.ExecContext(ctx, `ALTER TABLE users ADD COLUMN two_factor_enabled INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}

// migrateDraftTokens 给草稿加幂等键：客户端超时重试同一份草稿时只落一行。
func (a *App) migrateDraftTokens(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(messages)`)
	if err != nil {
		return err
	}
	columns := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, columnType string
		var notNull, pk int
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		columns[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, column := range []struct {
		name string
		sql  string
	}{
		{"draft_token", `ALTER TABLE messages ADD COLUMN draft_token TEXT NOT NULL DEFAULT ''`},
		{"reply_to", `ALTER TABLE messages ADD COLUMN reply_to TEXT NOT NULL DEFAULT ''`},
	} {
		if !columns[column.name] {
			if _, err := a.db.ExecContext(ctx, column.sql); err != nil {
				return err
			}
		}
	}
	return nil
}

// migrateSpamInterceptionUniqueness 给 spam_interceptions 补 (message_id, reason)
// 唯一索引。旧版本先查后插，并发或重试会写入重复行，使统计页计数虚高；
// 建索引前先按最早的 rowid 保留一行，避免升级库因历史重复行启动失败。
func (a *App) migrateSpamInterceptionUniqueness(ctx context.Context) error {
	return a.ensureSQLiteUniqueIndex(ctx,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_spam_interceptions_message_reason ON spam_interceptions(message_id, reason)`,
		`DELETE FROM spam_interceptions WHERE rowid NOT IN (SELECT MIN(rowid) FROM spam_interceptions GROUP BY message_id, reason)`)
}

// CREATE UNIQUE INDEX IF NOT EXISTS skips the table scan on restart. Only a
// uniqueness conflict warrants deleting legacy duplicates. SQLite aborts the
// failed statement, leaving the transaction usable for cleanup and retry.
func (a *App) ensureSQLiteUniqueIndex(ctx context.Context, create, deduplicate string) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, create); err != nil {
		if !isUniqueViolation(err) {
			return err
		}
		if _, err := tx.ExecContext(ctx, deduplicate); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, create); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// migrateHotPathIndexes 补上热路径缺的索引。
//
// 这些索引必须等所有表都建好之后再建（external_imap_messages / 各种 outbox 在
// 早期 schema 列表里还没出现），所以单独一步跑；全部 IF NOT EXISTS，每次启动都执行也没成本。
func (a *App) migrateHotPathIndexes(ctx context.Context) error {
	statements := []string{
		`CREATE INDEX IF NOT EXISTS idx_users_created_id ON users(created_at DESC, id DESC)`,
		"CREATE INDEX IF NOT EXISTS " + userRoleIndex,
		// 列表每行都带 thread COUNT 子查询，没有这个索引时按邮箱全扫。
		`CREATE INDEX IF NOT EXISTS idx_messages_mailbox_thread ON messages(mailbox_id, thread_id)`,
		// /thread 与 /threads 的锚点查询按 (mailbox,thread) 取最新一封；只有两列
		// 索引时 ORDER BY received_at 会逼计划器改走 mailbox 单列索引，整箱扫描。
		`CREATE INDEX IF NOT EXISTS idx_messages_mailbox_thread_received_id ON messages(mailbox_id, thread_id, received_at DESC, id DESC)`,
		// 每个已认证请求都会按 user_id 查一次邮箱。
		`CREATE INDEX IF NOT EXISTS idx_mailboxes_user ON mailboxes(user_id)`,
		// 会话管理页按用户筛选后固定按创建时间和 ID 倒序排列。
		`CREATE INDEX IF NOT EXISTS idx_sessions_user_created_id ON sessions(user_id, created_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_attachments_message_size ON attachments(message_id, size_bytes)`,
		// 内嵌图按 (message, content-id) 反查；content_id 为空的历史行不会命中。
		`CREATE INDEX IF NOT EXISTS idx_attachments_message_content ON attachments(message_id, content_id)`,
		`CREATE INDEX IF NOT EXISTS idx_telegram_outbox_updated ON telegram_notification_outbox(updated_at)`,
		`CREATE INDEX IF NOT EXISTS idx_status_outbox_updated ON status_webhook_outbox(updated_at)`,
		// 原来的 local_message_id 索引带 WHERE local_message_id<>''，而所有查询都写成
		// em.local_message_id=m.id，计划器证明不了这个谓词成立，索引完全用不上（实测 10ms → 28s）。
		`CREATE INDEX IF NOT EXISTS idx_external_imap_messages_local_all ON external_imap_messages(local_message_id)`,
		// provider 的投递回执按 sent_message_id / message_id 反查 send_queue，
		// 这两列原来没有索引，每条回执都是全表扫。
		`CREATE INDEX IF NOT EXISTS idx_send_queue_sent_message ON send_queue(sent_message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_send_queue_message_id ON send_queue(message_id)`,
		// 管理端投递队列按 (updated_at,id) 分页，三张表各补一个同序索引。
		`CREATE INDEX IF NOT EXISTS idx_send_queue_updated_id ON send_queue(updated_at DESC, id DESC)`,
		// 前台发送队列固定按 mailbox_id 过滤并按 created_at DESC, id DESC 分页/按 status 筛选，
		// 原来只有全表 (status,next_attempt_at,created_at) 和 (updated_at,id) 索引，查询会退化成全表扫后排序。
		`CREATE INDEX IF NOT EXISTS idx_send_queue_mailbox_created_id ON send_queue(mailbox_id, created_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_send_queue_mailbox_status_created ON send_queue(mailbox_id, status, created_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_status_outbox_updated_id ON status_webhook_outbox(updated_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_telegram_outbox_updated_id ON telegram_notification_outbox(updated_at DESC, id DESC)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_draft_token ON messages(mailbox_id, draft_token) WHERE draft_token<>'' AND mailbox_id IS NOT NULL`,
	}
	return a.execSQLiteDDL(ctx, statements)
}

func (a *App) migrateMessagesFromName(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(messages)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	hasFromName := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == "from_name" {
			hasFromName = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !hasFromName {
		if _, err := a.db.ExecContext(ctx, `ALTER TABLE messages ADD COLUMN from_name TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	return nil
}

// migrateMessageThreadingHeaders 给老库补上 In-Reply-To / References 两列。
// 会话归属原先只靠内存里的 InReplyTo 算一次 thread_id，草稿重新打开后这两条
// 线索就丢了；列名用 msg_references，避免与 SQL 关键字 REFERENCES 冲突。
func (a *App) migrateMessageThreadingHeaders(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, `PRAGMA table_info(messages)`)
	if err != nil {
		return err
	}
	existing := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, column := range []string{"in_reply_to", "msg_references"} {
		if existing[column] {
			continue
		}
		if _, err := a.db.ExecContext(ctx, `ALTER TABLE messages ADD COLUMN `+column+` TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	return nil
}

// migrateMessageReceivedAtUTC 把历史外部邮箱导入件里的非 UTC 时间统一成 UTC。
//
// 外部 IMAP 的 INTERNALDATE 带服务器时区（QQ/163 是 +0800），旧代码原样写进
// messages.received_at；而列表分页游标、after/before 过滤都按这个字段的字符串
// 比较。混入 +08:00 后这些行会排在错误位置，翻页时整整一段时间的邮件既不在第
// 一页也不在第二页。写入侧已统一转 UTC，这里只补一次存量行。
func (a *App) migrateMessageReceivedAtUTC(ctx context.Context) error {
	var marker string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key='messageReceivedAtUTC'`).Scan(&marker)
	if err == nil && marker == "v1" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	type pendingMessage struct {
		id         string
		receivedAt string
	}
	const batchSize = 500
	lastID := ""
	failed := 0
	for {
		rows, err := a.db.QueryContext(ctx, `SELECT id,received_at FROM messages WHERE received_at<>'' AND received_at NOT LIKE '%Z' AND id>? ORDER BY id LIMIT ?`, lastID, batchSize)
		if err != nil {
			return err
		}
		pending := make([]pendingMessage, 0, batchSize)
		for rows.Next() {
			var item pendingMessage
			if err := rows.Scan(&item.id, &item.receivedAt); err != nil {
				rows.Close()
				return err
			}
			pending = append(pending, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(pending) == 0 {
			break
		}
		lastID = pending[len(pending)-1].id
		for _, item := range pending {
			parsed, parseErr := time.Parse(time.RFC3339Nano, item.receivedAt)
			if parseErr != nil {
				if a.log != nil {
					a.log.Warn("skipping unparseable received_at", "message", item.id, "value", item.receivedAt, "error", parseErr)
				}
				failed++
				continue
			}
			// SQLite 单连接：先收集再更新，边遍历边 UPDATE 会自锁。
			if _, err := a.db.ExecContext(ctx, `UPDATE messages SET received_at=? WHERE id=?`, messageTimestamp(parsed), item.id); err != nil {
				return err
			}
		}
		if len(pending) < batchSize {
			break
		}
	}
	if failed > 0 {
		// 有解析不了的行时不能写 v1 标记：写了以后再也不会重试这批邮件，
		// 它们会永远停在非 UTC 上，排序和日期过滤都会偏。下次启动再来。
		if a.log != nil {
			a.log.Warn("received_at normalization incomplete; retrying on next start", "failed", failed)
		}
		return nil
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err = a.db.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES('messageReceivedAtUTC','v1',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, now)
	return err
}

// migrateMessageReceivedAtFixedWidth 把 received_at 统一成定宽 UTC 文本
// （`2006-01-02T15:04:05.000000000Z`）。
//
// 列里原本是 time.RFC3339Nano，尾部零被裁掉、小数位宽度可变；而分页游标、
// after/before 过滤都拿这个字段做字符串（行值）比较，".12Z" 的字典序排在
// ".1Z" 之前，翻页时会跳过或重复一段邮件。写入侧已改成定宽，这里补一次存量。
func (a *App) migrateMessageReceivedAtFixedWidth(ctx context.Context) error {
	var marker string
	err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key='messageReceivedAtFixedWidth'`).Scan(&marker)
	if err == nil && marker == "v1" {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	type pendingMessage struct {
		id         string
		receivedAt string
	}
	const batchSize = 500
	lastID := ""
	failed := 0
	for {
		rows, err := a.db.QueryContext(ctx, `SELECT id,received_at FROM messages WHERE received_at<>'' AND length(received_at)<>30 AND id>? ORDER BY id LIMIT ?`, lastID, batchSize)
		if err != nil {
			return err
		}
		pending := make([]pendingMessage, 0, batchSize)
		for rows.Next() {
			var item pendingMessage
			if err := rows.Scan(&item.id, &item.receivedAt); err != nil {
				rows.Close()
				return err
			}
			pending = append(pending, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(pending) == 0 {
			break
		}
		lastID = pending[len(pending)-1].id
		for _, item := range pending {
			parsed, parseErr := time.Parse(time.RFC3339Nano, item.receivedAt)
			if parseErr != nil || parsed.IsZero() {
				if a.log != nil {
					a.log.Warn("skipping unparseable received_at", "message", item.id, "value", item.receivedAt)
				}
				failed++
				continue
			}
			// SQLite 单连接：先收集再更新，边遍历边 UPDATE 会自锁。
			if _, err := a.db.ExecContext(ctx, `UPDATE messages SET received_at=? WHERE id=?`, messageTimestamp(parsed), item.id); err != nil {
				return err
			}
		}
		if len(pending) < batchSize {
			break
		}
	}
	if failed > 0 {
		// 留着标记不写，下次启动再试：否则这几封会永远停在变宽格式上。
		if a.log != nil {
			a.log.Warn("received_at fixed-width normalization incomplete; retrying on next start", "failed", failed)
		}
		return nil
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err = a.db.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES('messageReceivedAtFixedWidth','v1',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, now)
	return err
}

// warnMailboxLocalPartsWithRecipientDelimiter 找出历史库里把投递别名分隔符「+」
// 写进邮箱前缀的行。Postfix/Dovecot 会先按 + 截断再匹配：这类邮箱收不到发给
// 自己的信，IMAP 登录还会落到去掉后缀那个邮箱的 maildir（同域跨账号读信）。
// 新建路径已拒绝，存量只告警，不自动改用户数据。
func (a *App) warnMailboxLocalPartsWithRecipientDelimiter(ctx context.Context) {
	rows, err := a.db.QueryContext(ctx, `SELECT address FROM mailboxes WHERE local_part LIKE '%+%' ORDER BY address LIMIT 20`)
	if err != nil {
		if a.log != nil {
			a.log.Warn("failed to check mailboxes with '+' in local part", "error", err)
		}
		return
	}
	defer rows.Close()
	addresses := []string{}
	for rows.Next() {
		var address string
		if err := rows.Scan(&address); err == nil && strings.TrimSpace(address) != "" {
			addresses = append(addresses, address)
		}
	}
	if err := rows.Err(); err != nil {
		if a.log != nil {
			a.log.Warn("failed to scan mailboxes with '+' in local part", "error", err)
		}
		return
	}
	if len(addresses) > 0 && a.log != nil {
		a.log.Warn("mailboxes with '+' in local part can read the base mailbox over IMAP; rename or remove them",
			"addresses", strings.Join(addresses, ", "))
	}
}

func (a *App) seed(ctx context.Context) error {
	var count int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return a.ensureConfiguredAdminSuperAdmin(ctx)
	}

	adminPassword := a.config().AdminPassword
	if adminPassword == "" {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			return err
		}
		adminPassword = base64.RawURLEncoding.EncodeToString(buf)
		// 不把口令写进日志：日志会进 docker logs / 日志收集，等于把超级管理员
		// 密码明文散出去。改成写一个仅 root 可读的文件，启动日志只说位置。
		pwPath := filepath.Join(a.config().DataDir, "initial-admin-password.txt")
		if err := os.WriteFile(pwPath, []byte(adminPassword+"\n"), 0o600); err != nil {
			// 口令没落盘 = 建了一个没人知道密码的超管，而且下次启动 users 非空
			// 不会再生成。宁可启动失败，让运维补 BLUE_MAIL_ADMIN_PASSWORD 或修权限。
			return fmt.Errorf("failed to persist generated admin password to %s: %w", pwPath, err)
		}
		a.log.Warn("BLUE_MAIL_ADMIN_PASSWORD not set; generated random password", "path", pwPath)
	}
	passwordHash, err := bcrypt.GenerateFromPassword([]byte(adminPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	userID := newID("usr")
	adminEmail := normalizeEmail(a.config().AdminEmail)
	if adminEmail == "" || !strings.Contains(adminEmail, "@") {
		return errors.New("invalid admin email")
	}
	if _, err := a.db.ExecContext(ctx, `INSERT INTO users(id,email,display_name,role,password_hash,disabled,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, userID, adminEmail, ProductName+" Admin", "admin", string(passwordHash), 0, now, now); err != nil {
		return err
	}
	a.log.Warn("created default administrator; change BLUE_MAIL_ADMIN_PASSWORD in production", "email", adminEmail)

	// Create domain from admin email
	parts := strings.SplitN(adminEmail, "@", 2)
	localPart := parts[0]
	domainName := normalizeDomain(parts[1])
	var domainID string
	if err := a.db.QueryRowContext(ctx, `SELECT id FROM domains WHERE name=?`, domainName).Scan(&domainID); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		prepared, err := prepareDomainInsert(domainName)
		if err != nil {
			return err
		}
		domainID, err = a.insertDomain(ctx, a.db, prepared)
		if err != nil {
			return err
		}
		a.log.Info("created domain for administrator", "domain", domainName)
	} else {
		a.log.Info("domain already exists for administrator", "domain", domainName)
	}

	// Create mailbox for admin
	// Bootstrapping the configured administrator must never be blocked by a quota.
	mailboxID, err := a.createMailboxWithPasswordHash(ctx, userID, domainID, localPart, adminEmail, string(passwordHash), 1024, "active", nil)
	if err != nil {
		return err
	}
	a.log.Info("created mailbox for administrator", "address", adminEmail)

	// Send welcome message
	if err := a.seedWelcomeMessage(ctx, mailboxID); err != nil {
		a.log.Warn("failed to create welcome message", "error", err)
	}
	return nil
}

func (a *App) ensureConfiguredAdminSuperAdmin(ctx context.Context) error {
	adminEmail := normalizeEmail(a.config().AdminEmail)
	if adminEmail == "" || !strings.Contains(adminEmail, "@") {
		return nil
	}
	_, err := a.db.ExecContext(ctx, `UPDATE users SET role='admin', disabled=0, updated_at=? WHERE email=?`,
		a.now().UTC().Format(time.RFC3339Nano), adminEmail)
	return err
}

var errInvalidDomain = errors.New("invalid domain")

type domainInsert struct {
	name, publicKey, privateKey string
}

// Generate DKIM material before reserving a database connection.
func prepareDomainInsert(name string) (domainInsert, error) {
	name = normalizeDomain(name)
	if !validDomainName(name) || !strings.Contains(name, ".") {
		return domainInsert{}, errInvalidDomain
	}
	publicKey, privateKey, err := generateDKIMMaterial()
	if err != nil {
		return domainInsert{}, err
	}
	return domainInsert{name: name, publicKey: publicKey, privateKey: privateKey}, nil
}

func (a *App) insertDomain(ctx context.Context, db sqlExecer, d domainInsert) (string, error) {
	id := newID("dom")
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err := db.ExecContext(ctx, "INSERT INTO domains(id,name,status,dkim_selector,dkim_public_key,dkim_private_key,dns_status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)", id, d.name, "active", "blue-mail", d.publicKey, d.privateKey, "unchecked", now, now)
	if err != nil {
		return "", err
	}
	return id, nil
}

func generateDKIMMaterial() (string, string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", err
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "", "", err
	}
	privDER := x509.MarshalPKCS1PrivateKey(key)
	privPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: privDER})
	return base64.StdEncoding.EncodeToString(pubDER), base64.StdEncoding.EncodeToString(privPEM), nil
}

func defaultFolderDefs() []struct{ name, role string } {
	return []struct{ name, role string }{
		{"Inbox", "inbox"},
		{"Sent", "sent"},
		{"Drafts", "drafts"},
		{"Archive", "archive"},
		{"Spam", "spam"},
		{"Trash", "trash"},
	}
}

func (a *App) createMailboxWithPasswordHash(ctx context.Context, userID, domainID, localPart, displayName, passwordHash string, quotaMB int, status string, enforceQuotaFor *User) (string, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	id, err := a.createMailboxWithPasswordHashTx(ctx, tx, userID, domainID, localPart, displayName, passwordHash, quotaMB, status, enforceQuotaFor)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}

// internalCatchAllLocalPart is the synthetic mailbox name the maildir scanner and
// Postfix/Dovecot catch-all maps use for unregistered recipients. It must never
// become a real mailbox: a real one would share the directory, so its owner could
// read every catch-all message and deleting it would wipe that directory.
const internalCatchAllLocalPart = "__unregistered__"

// Alias and mailbox writers must serialize on the same domain before
// checking the other table. A process-local mutex cannot cover other hosts.
func (a *App) lockAddressDomainTx(ctx context.Context, tx *sql.Tx, id string, activeOnly bool) (string, error) {
	query := "SELECT name FROM domains WHERE id=?"
	if activeOnly {
		query += " AND status='active'"
	}
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		query += " FOR UPDATE"
	}
	var domain string
	err := tx.QueryRowContext(ctx, query, id).Scan(&domain)
	return domain, err
}

// MySQL may already have a repeatable-read snapshot from the grant checks.
// Use a current read after taking the domain lock.
func (a *App) addressExistsTx(ctx context.Context, tx *sql.Tx, query, domainID, address string) (bool, error) {
	query += " LIMIT 1"
	if a.config().DBDriver == databaseDriverMySQL {
		query += " FOR UPDATE"
	}
	var found int
	err := tx.QueryRowContext(ctx, query, domainID, address).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

var errMailboxAddressIsAlias = errors.New("该地址已被现有别名使用，请先删除该别名")

// createMailboxWithPasswordHashTx is the single funnel every mailbox creation
// goes through, which is why the lifetime counter is incremented here rather
// than at the call sites.
//
// enforceQuotaFor selects whether the user's mailbox quota is checked: pass the
// owning user for self-service paths (registration, self-apply), or nil for
// administrative paths that are deliberately allowed to exceed the quota. It is
// a required parameter so that adding a new creation path forces an explicit
// decision instead of silently defaulting to "unchecked".
var (
	errInvalidMailboxLocalPart  = errors.New("invalid local part")
	errReservedMailboxLocalPart = errors.New("localPart is reserved")
)

func (a *App) createMailboxWithPasswordHashTx(ctx context.Context, tx *sql.Tx, userID, domainID, localPart, displayName, passwordHash string, quotaMB int, status string, enforceQuotaFor *User) (string, error) {
	localPart = normalizeLocalPart(localPart)
	if localPart == "" {
		return "", errInvalidMailboxLocalPart
	}
	if localPart == internalCatchAllLocalPart {
		return "", errReservedMailboxLocalPart
	}
	if quotaMB < 0 {
		quotaMB = 1024
	}
	if err := validateMailboxStorageQuotaMB(quotaMB); err != nil {
		return "", err
	}
	if status == "" {
		status = "active"
	}
	if enforceQuotaFor != nil && (effectiveMailboxLimit(enforceQuotaFor) > 0 || enforceQuotaFor.Limits.MaxMailboxesPerDay > 0) {
		// Lock before the first table read. PostgreSQL needs a fresh statement
		// snapshot after waiting, and MySQL REPEATABLE READ must not establish
		// its read view before the preceding creation commits.
		if err := a.lockUserQuotaRowTx(ctx, tx, userID); err != nil {
			return "", err
		}
	}
	domain, err := a.lockAddressDomainTx(ctx, tx, domainID, true)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errInactiveDomain
	}
	if err != nil {
		return "", err
	}
	address := localPart + "@" + domain
	alias, err := a.addressExistsTx(ctx, tx, "SELECT 1 FROM aliases WHERE domain_id=? AND LOWER(source)=?", domainID, strings.ToLower(address))
	if err != nil {
		return "", err
	}
	if alias {
		return "", errMailboxAddressIsAlias
	}
	// 登录邮箱与邮箱地址必须属于同一个人：authorizedSender 对 From==mb.Address
	// 直接放行，如果允许创建「地址等于别人登录邮箱」的邮箱，持有 mailboxes:write
	// 的委派管理员就能借这个地址冒名发信。建号与建邮箱是两步，登录账号可以先于
	// 邮箱存在，所以必须按最终 address 单独校验，不能只靠 mailboxes.address 唯一约束。
	var loginOwner string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE email=? AND id<>? LIMIT 1`, address, userID).Scan(&loginOwner); err == nil {
		return "", errMailboxAddressIsLogin
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if displayName == "" {
		displayName = address
	}

	id := newID("mbx")
	now := a.now().UTC().Format(time.RFC3339Nano)
	if err := a.consumeMailboxQuotaTx(ctx, tx, userID, now, enforceQuotaFor); err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO mailboxes(id,user_id,domain_id,local_part,address,display_name,password_hash,quota_mb,status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, id, userID, domainID, localPart, address, displayName, passwordHash, quotaMB, status, now, now)
	if err != nil {
		return "", err
	}
	if err := a.recordMailboxCreationTx(ctx, tx, userID, id, now); err != nil {
		return "", err
	}
	uidValidity, err := a.folderUIDValidity(ctx, tx)
	if err != nil {
		return "", err
	}
	// The six default folders share one UIDVALIDITY and creation timestamp.
	// Keep the whole set in the caller's transaction, including quota accounting.
	folders := defaultFolderDefs()
	args := make([]any, 0, len(folders)*6)
	for _, f := range folders {
		args = append(args, newID("fld"), id, f.name, f.role, uidValidity, now)
	}
	values := strings.TrimSuffix(strings.Repeat("(?,?,?,?,0,?,1,1,?),", len(folders)), ",")
	if _, err := tx.ExecContext(ctx, `INSERT INTO folders(id,mailbox_id,name,role,sort_order,uid_validity,uid_next,highest_modseq,created_at) VALUES `+values, args...); err != nil {
		return "", err
	}
	return id, nil
}

func (a *App) folderUIDValidity(ctx context.Context, db dbQueryer) (int64, error) {
	driver := a.config().DBDriver
	if driver == databaseDriverMySQL {
		return a.mysqlFolderUIDValidity(ctx, db)
	}
	if driver != databaseDriverPostgres {
		return a.newUIDValidity(ctx, db)
	}
	// PostgreSQL uses GREATEST and requires the stored value to be qualified.
	now := a.now().UTC()
	const query = `INSERT INTO system_settings(key,value,updated_at)
  VALUES ('imap.uid_validity',GREATEST(?,(SELECT COALESCE(MAX(uid_validity),0)+1 FROM folders))::text,?)
  ON CONFLICT(key) DO UPDATE SET value=GREATEST(system_settings.value::bigint+1,excluded.value::bigint)::text,updated_at=excluded.updated_at
  RETURNING value::bigint`
	var next int64
	if err := db.QueryRowContext(ctx, query, max(now.Unix(), 1), now.Format(time.RFC3339Nano)).Scan(&next); err != nil {
		return 0, fmt.Errorf("imap uid validity: %w", err)
	}
	return next, nil
}

func (a *App) mysqlFolderUIDValidity(ctx context.Context, db dbQueryer) (int64, error) {
	tx, callerTx := db.(*sql.Tx)
	if !callerTx {
		pool, ok := db.(*sql.DB)
		if !ok {
			return 0, fmt.Errorf("imap uid validity: unsupported MySQL database handle %T", db)
		}
		var err error
		tx, err = pool.BeginTx(ctx, nil)
		if err != nil {
			return 0, fmt.Errorf("imap uid validity: %w", err)
		}
		defer tx.Rollback()
	}
	// MySQL has no RETURNING for this upsert. Keep the write lock until the
	// allocated value has been read, and leave a caller's transaction intact.
	// A subquery on folders inside INSERT takes InnoDB next-key locks
	// at REPEATABLE READ. Read the legacy floor without locking folders.
	// Concurrent allocations still serialize on the current counter row,
	// even if this transaction already has an older read snapshot.
	var floor int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(uid_validity),0)+1 FROM folders").Scan(&floor); err != nil {
		return 0, fmt.Errorf("imap uid validity: %w", err)
	}
	now := a.now().UTC()
	const query = "INSERT INTO system_settings(`key`,value,updated_at) " +
		"VALUES ('imap.uid_validity',?,?) AS incoming " +
		"ON DUPLICATE KEY UPDATE value=GREATEST(CAST(system_settings.value AS SIGNED)+1,CAST(incoming.value AS SIGNED)),updated_at=incoming.updated_at"
	if _, err := tx.ExecContext(ctx, query, max(now.Unix(), 1, floor), now.Format(time.RFC3339Nano)); err != nil {
		return 0, fmt.Errorf("imap uid validity: %w", err)
	}
	var next int64
	if err := tx.QueryRowContext(ctx, "SELECT value FROM system_settings WHERE `key`='imap.uid_validity'").Scan(&next); err != nil {
		return 0, fmt.Errorf("imap uid validity: %w", err)
	}
	if !callerTx {
		if err := tx.Commit(); err != nil {
			return 0, fmt.Errorf("imap uid validity: %w", err)
		}
	}
	return next, nil
}

// errInactiveDomain means the target domain is missing or disabled. Checking this in
// the creation funnel rather than per entry point closes the registration path, which
// accepted a client-supplied domainId without verifying its status.
var errInactiveDomain = errors.New("domain is not active")

// errMailboxAddressIsLogin means the requested mailbox address is already another
// account's login email. authorizedSender trusts From==mailbox.Address, so the
// overlap would let the mailbox owner send mail as that other account.
var errMailboxAddressIsLogin = errors.New("该地址已被其他账号用作登录邮箱")

// errMailboxCountLimitReached is returned when a self-service mailbox creation
// would push the user past their permission group's mailbox count limit.
//
// Not to be confused with errMailboxQuotaExceeded, which is about a mailbox's
// storage size in bytes.
var errMailboxCountLimitReached = errors.New("mailbox count limit reached")

// errMailboxDailyLimitReached is returned when a self-service mailbox creation
// would exceed the per-day allowance of the user's permission group.
var errMailboxDailyLimitReached = errors.New("mailbox daily creation limit reached")

// consumeMailboxQuotaTx increments the user's lifetime mailbox counter and, when
// enforceQuotaFor is set, refuses to do so once either the owned-mailbox or the
// per-day allowance is reached.
//
// Both the owned-mailbox and daily event counts rely on
// createMailboxWithPasswordHashTx locking the user row
// before its first table read. An UPDATE alone is insufficient: after waiting
// PostgreSQL rechecks the user row but its subquery can still see an old snapshot
// of mailboxes or mailbox_creation_events. Keep the lock and the counts in
// separate statements. The lifetime counter remains historical data only.
func (a *App) consumeMailboxQuotaTx(ctx context.Context, tx *sql.Tx, userID, now string, enforceQuotaFor *User) error {
	countLimit := 0
	dailyLimit := 0
	if enforceQuotaFor != nil {
		countLimit = effectiveMailboxLimit(enforceQuotaFor)
		dailyLimit = enforceQuotaFor.Limits.MaxMailboxesPerDay
	}

	query := `UPDATE users SET mailboxes_created_total=mailboxes_created_total+1, updated_at=? WHERE id=?`
	args := []any{now, userID}
	windowStart := a.now().UTC().Add(-24 * time.Hour).Format(time.RFC3339Nano)

	// A limit of 0 means unlimited, so that guard is simply omitted. Both bounds are
	// interpolated rather than bound as parameters: they are ints from our own
	// config, and PostgreSQL cannot infer a type for a bare placeholder compared
	// against COUNT(*).
	if countLimit > 0 {
		query += fmt.Sprintf(` AND (SELECT COUNT(*) FROM mailboxes WHERE user_id=?)<%d`, countLimit)
		args = append(args, userID)
	}
	if dailyLimit > 0 {
		// The event for this creation is inserted after this statement, so the
		// subquery only ever counts prior creations.
		query += fmt.Sprintf(` AND (SELECT COUNT(*) FROM mailbox_creation_events WHERE user_id=? AND julianday(created_at)>=julianday(?))<%d`, dailyLimit)
		args = append(args, userID, windowStart)
	}

	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 1 {
		return nil
	}
	if countLimit == 0 && dailyLimit == 0 {
		// No guard was applied, so the only way to match zero rows is a missing user.
		return errNotFound
	}
	return a.classifyMailboxQuotaFailureTx(ctx, tx, userID, windowStart, countLimit, dailyLimit)
}

// classifyMailboxQuotaFailureTx works out which guard rejected the UPDATE so the
// caller can return a meaningful message. It only runs on the failure path, where
// an extra pair of reads costs nothing.
func (a *App) classifyMailboxQuotaFailureTx(ctx context.Context, tx *sql.Tx, userID, windowStart string, countLimit, dailyLimit int) error {
	if dailyLimit > 0 {
		var used int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM mailbox_creation_events WHERE user_id=? AND julianday(created_at)>=julianday(?)`,
			userID, windowStart).Scan(&used); err != nil {
			return err
		}
		if used >= dailyLimit {
			return errMailboxDailyLimitReached
		}
	}
	if countLimit > 0 {
		var total int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mailboxes WHERE user_id=?`, userID).Scan(&total); err != nil {
			return err
		}
		if total >= countLimit {
			return errMailboxCountLimitReached
		}
	}
	// Neither bound is exceeded, so the row itself is gone.
	return errNotFound
}

// recordMailboxCreationTx appends to the creation log. It runs for every path,
// including administrative ones, so that the log stays a complete history.
//
// The row must be inserted after consumeMailboxQuotaTx, whose per-day subquery
// counts only prior creations.
func (a *App) recordMailboxCreationTx(ctx context.Context, tx *sql.Tx, userID, mailboxID, now string) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO mailbox_creation_events(id,user_id,mailbox_id,created_at) VALUES(?,?,?,?)`,
		newID("mce"), userID, mailboxID, now)
	return err
}

// mailboxCountLimitMessage is a stable translation key for the owned-mailbox limit.
func mailboxCountLimitMessage() string {
	return "邮箱数量已达上限，请先删除不再使用的邮箱或联系管理员"
}

// mailboxDailyLimitMessage states the per-day allowance. The rolling window is
// spelled out because users otherwise expect the count to reset at midnight.
func mailboxDailyLimitMessage(u *User) string {
	if u == nil || u.Limits.MaxMailboxesPerDay <= 0 {
		return "今日创建邮箱数已达上限"
	}
	return fmt.Sprintf("今日创建邮箱数已达上限（每 24 小时最多 %d 个，额度不累积）", u.Limits.MaxMailboxesPerDay)
}

// Only the original two-paragraph welcome message gets the built-in layout.
// Keep administrator-authored HTML (including an empty HTML part) untouched.
const originalWelcomeHTML = "<p>你的自建邮箱 Webmail 已经初始化完成。</p><p>请尽快修改默认管理员密码，并配置 MX/SPF/DKIM/DMARC。</p>"

// Keep the standalone reader canvas and card in the same palette. The wrapper
// also carries its own palette for quoted mail and clients without :has().
const welcomeMessageHTML = `<html lang="zh-CN"><head><style type="text/css">
html:has(body > .bm-welcome:only-child) {
  background-color: #eef4fc;
  background-color: light-dark(#eef4fc, #111b2b);
  color-scheme: light dark;
}
body:has(> .bm-welcome:only-child) { background-color: transparent; }
.bm-welcome {
  color-scheme: light dark;
  background-color: #eef4fc;
  background-color: light-dark(#eef4fc, #111b2b);
  padding: .75rem;
  padding: clamp(.5rem, 4vw, 2rem);
  color: #344762;
  color: light-dark(#344762, #dbe6f5);
  font: 1rem/1.65 system-ui, sans-serif;
  overflow-wrap: anywhere;
}
.bm-welcome-card {
  box-sizing: border-box; max-width: 34rem; margin: 0 auto; padding: 1rem;
  padding: clamp(.75rem, 5vw, 2rem) clamp(.625rem, 4vw, 2rem);
  background-color: #fff;
  background-color: light-dark(#fff, #19263a);
  border: 1px solid #d7e2f0; border-color: light-dark(#d7e2f0, #3b506d);
  border-top: .25rem solid #1d56d3;
  border-top-color: light-dark(#1d56d3, #5593f7);
  border-radius: 1rem;
  box-shadow: 0 .5rem 1.5rem rgba(16, 42, 82, .09);
  box-shadow: 0 .5rem 1.5rem light-dark(rgba(16, 42, 82, .09), rgba(0, 0, 0, .23));
}
.bm-welcome-brand, .bm-welcome li::marker, .bm-welcome abbr {
  color: #1d56d3; color: light-dark(#1d56d3, #5593f7); font-weight: 700;
}
.bm-welcome-brand {
  margin: 0 0 .75rem; display: flex; align-items: center; gap: .625rem;
  font-size: .875em; line-height: 1.4; letter-spacing: .02em;
}
.bm-welcome-icon {
  position: relative; box-sizing: border-box; flex: 0 0 auto;
  width: 2rem; height: 2rem; border-radius: .625rem;
  background-color: #dceaff;
  background-color: light-dark(#dceaff, #203758);
}
.bm-welcome-icon::before, .bm-welcome-icon::after {
  content: ""; position: absolute; box-sizing: border-box; border: 2px solid;
}
.bm-welcome-icon::before {
  left: 20%; top: 27%; width: 60%; height: 46%; border-radius: 4px;
}
.bm-welcome-icon::after {
  left: 36%; top: 23%; width: 28%; height: 28%;
  border-top: 0; border-left: 0; border-radius: 0 0 3px; transform: rotate(45deg);
}
.bm-welcome h1 {
  color: #112744; color: light-dark(#112744, #f4f8ff);
  margin: 0; font-size: 1.375em; font-size: clamp(1.25em, 4.5vw, 1.875em);
  line-height: 1.35; text-wrap: balance;
}
.bm-welcome h1 span:last-child { display: inline-block; max-width: 100%; }
.bm-welcome strong {
  color: #773c0d; color: light-dark(#773c0d, #ffc98f);
}
.bm-welcome ol {
  margin: 1.125em 0 0; padding: .125em 0 0 1.375em;
  border-top: 1px solid #d7e2f0; border-top-color: light-dark(#d7e2f0, #3b506d);
}
.bm-welcome li { padding: .625em 0 .625em .1875em; }
.bm-welcome li + li {
  border-top: 1px solid #d7e2f0; border-color: light-dark(#d7e2f0, #3b506d);
  line-height: 1.9;
  padding-bottom: .125em;
}
.bm-welcome abbr {
  font-size: .875em; letter-spacing: .015em;
  padding: .15em .3em; border-radius: .375em;
  box-decoration-break: clone;
  text-decoration: underline dotted; text-underline-offset: .2em;
  cursor: help;
  color: light-dark(#1d56d3, #bcd5ff);
  background-color: #dceaff;
  background-color: light-dark(#dceaff, #203758);
}
</style></head><body>
<div class="bm-welcome" lang="zh-CN"><div class="bm-welcome-card">
  <p class="bm-welcome-brand" lang="en"><span class="bm-welcome-icon" aria-hidden="true"></span>` + ProductName + `</p>
  <h1><span lang="en">Webmail</span> <span>初始化完成</span></h1>
  <ol>
    <li>请尽快修改<strong>默认管理员密码。</strong></li>
    <li>配置 <abbr lang="en" title="Mail Exchange">MX</abbr>、<abbr lang="en" title="Sender Policy Framework">SPF</abbr>、<abbr lang="en" title="DomainKeys Identified Mail">DKIM</abbr> 和 <abbr lang="en" title="Domain-based Message Authentication, Reporting, and Conformance">DMARC</abbr> 记录。</li>
  </ol>
</div></div>
</body></html>`

func (a *App) seedWelcomeMessage(ctx context.Context, mailboxID string) error {
	folderID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		return err
	}
	now := a.now().UTC()
	subject := "欢迎使用 " + ProductName
	bodyText := "你的自建邮箱 Webmail 已经初始化完成。请尽快修改默认管理员密码，并配置 MX/SPF/DKIM/DMARC。"
	bodyHTML := welcomeMessageHTML
	if tpl, err := a.mailTemplate(ctx, "welcome"); err == nil {
		rendered := renderMailTemplate(tpl, templateRenderData{
			To:             a.config().AdminEmail,
			From:           "system@blue-mail.local",
			PublicHostname: a.config().PublicHostname,
			PublicBaseURL:  a.config().PublicBaseURL,
			Time:           now,
		})
		subject, bodyText = rendered.Subject, rendered.Text
		if tpl.BodyHTML != originalWelcomeHTML {
			bodyHTML = rendered.HTML
		}
	}
	msg := storedMessage{
		MailboxID:  mailboxID,
		FolderID:   folderID,
		MessageUID: newID("uid"),
		MessageID:  fmt.Sprintf("<%s@blue-mail.local>", newID("msg")),
		Subject:    subject,
		From:       "system@blue-mail.local",
		FromName:   ProductName,
		To:         []string{a.config().AdminEmail},
		SentAt:     now,
		ReceivedAt: now,
		Snippet:    snippetFrom(bodyText, bodyHTML),
		BodyText:   bodyText,
		BodyHTML:   bodyHTML,
		IsRead:     false,
	}
	_, err = a.insertMessage(ctx, msg, nil)
	return err
}

// lockUserQuotaRowTx serializes concurrent quota checks for one user. See
// lockUserQuotaRowSQL for why counting without this is unsafe on every driver.
func (a *App) lockUserQuotaRowTx(ctx context.Context, tx *sql.Tx, userID string) error {
	_, err := tx.ExecContext(ctx, lockUserQuotaRowSQL(databaseDriverSQLite), userID)
	return err
}
