package app

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const defaultMaildirScanSeconds = 5

type Config struct {
	Addr                     string
	DBPath                   string
	DBDriver                 string
	DBDSN                    string
	DBMaxOpenConns           int
	DBMaxIdleConns           int
	DBConnMaxLifetimeSeconds int
	DBConnMaxIdleTimeSeconds int
	DBConnectTimeoutSeconds  int
	DataDir                  string
	CookieName               string
	SessionTTLHours          int
	AdminEmail               string
	AdminPassword            string
	PublicHostname           string
	PublicBaseURL            string
	SiteTitle                string
	// RuleTimezone 是收件规则「日期」条件的解释时区（IANA 名称）。留空跟随进程
	// 时区；容器里进程时区通常是 UTC，凌晨邮件会被算到前一天。
	RuleTimezone                    string
	SMTPHost                        string
	SMTPPort                        string
	SMTPUsername                    string
	SMTPPassword                    string
	SMTPRequireTLS                  bool
	SubmissionAddr                  string
	SubmissionTLSAddr               string
	SubmissionMaxMessageMB          int
	TLSCertFile                     string
	TLSKeyFile                      string
	MaildirRoot                     string
	MaildirScanSeconds              int
	AllowInsecureHTTP               bool
	TrustedProxyCount               int
	AuthPolicySecret                string
	OpenRegistration                bool
	InviteRegistrationEnabled       bool
	TwoFactorEnabled                bool
	TurnstileEnabled                bool
	TurnstileSiteKey                string
	TurnstileSecretKey              string
	LinuxDoSSOEnabled               bool
	LinuxDoRegistrationEnabled      bool
	LinuxDoClientID                 string
	LinuxDoClientSecret             string
	LinuxDoRegistrationGroupIDs     string
	CatchAllEnabled                 bool
	MailAutoRefresh                 bool
	MailRefreshSeconds              int
	UserMailboxApplyEnabled         bool
	UserMailboxDomainIDs            string
	ReservedMailboxPrefixes         string
	ExternalIMAPEnabled             bool
	ExternalIMAPSecretKey           string
	ExternalIMAPSyncSeconds         int
	ExternalIMAPMaxMessageMB        int
	ExternalIMAPAllowPrivateHosts   bool
	ExternalIMAPAllowInsecure       bool
	ExternalIMAPGmailClientID       string
	ExternalIMAPGmailClientSecret   string
	ExternalIMAPOutlookClientID     string
	ExternalIMAPOutlookClientSecret string
	MailTranslateEnabled            bool
	MailTranslateMaxChars           int
	// TelegramTranslateEnabled 只控推送自动翻译，关掉不影响网页上的翻译按钮。
	TelegramTranslateEnabled bool
	// TranslateProvider 是翻译引擎：builtin（内置免费接口）或 ai（OpenAI 兼容）。
	TranslateProvider  string
	TranslateAIBaseURL string
	TranslateAIKey     string
	TranslateAIModel   string
	// TranslateAIPrompt 留空用内置提示词，填了整体替换。
	TranslateAIPrompt string
	// TranslateAIThinking 控制请求里的思考开关：default 不传（接口默认）、
	// on（thinking.type=enabled）、off（thinking.type=disabled）。
	TranslateAIThinking string
	// TelegramMiniAppEnabled 控制 /tg 与机器人菜单按钮；关闭后 initData 换会话
	// 一律拒绝，菜单按钮恢复默认。
	TelegramMiniAppEnabled bool
	// TelegramSummaryEnabled 与翻译 AI 完全独立：摘要按钮只在开关打开且
	// SummaryAIKey/SummaryAIModel 都配置好时出现。
	TelegramSummaryEnabled bool
	SummaryAIBaseURL       string
	SummaryAIKey           string
	SummaryAIModel         string
	SenderLogoDir          string
	NotificationSecretKey  string
	// 补同步/历史导入进来的旧邮件不该再推 Telegram；0 表示不限制。
	TelegramNotifyMaxAgeMinutes int
	// 新建外部 IMAP 账号前先真连一次，避免存进去才发现连不上。
	ExternalIMAPVerifyOnCreate     bool
	BackupSecretKey                string
	BackupArtifactDir              string
	BackupWorkspace                string
	BackupRestoreDir               string
	BackupRecipient                string
	BackupDriveClientID            string
	BackupDriveClientSecret        string
	BackupNetworkAllowlistJSON     string
	BackupMaintenanceSocket        string
	DeliveryWebhookSecret          string
	StatusWebhookURL               string
	StatusWebhookSecret            string
	StatusWebhookAllowPrivateHosts bool
}

const defaultSiteTitle = "LanQin Email"

func LoadConfig() Config {
	dataDir := getenv("LANQIN_DATA_DIR", "./data")
	return Config{
		Addr:                            getenv("LANQIN_ADDR", ":8080"),
		DBPath:                          getenv("LANQIN_DB_PATH", filepath.Join(dataDir, "lanqin.db")),
		DBDriver:                        getenv("LANQIN_DB_DRIVER", databaseDriverSQLite),
		DBDSN:                           getenv("LANQIN_DB_DSN", ""),
		DBMaxOpenConns:                  getenvInt("LANQIN_DB_MAX_OPEN_CONNS", 20),
		DBMaxIdleConns:                  getenvInt("LANQIN_DB_MAX_IDLE_CONNS", 10),
		DBConnMaxLifetimeSeconds:        getenvInt("LANQIN_DB_CONN_MAX_LIFETIME_SECONDS", 1800),
		DBConnMaxIdleTimeSeconds:        getenvInt("LANQIN_DB_CONN_MAX_IDLE_TIME_SECONDS", 300),
		DBConnectTimeoutSeconds:         getenvInt("LANQIN_DB_CONNECT_TIMEOUT_SECONDS", 10),
		DataDir:                         dataDir,
		CookieName:                      getenv("LANQIN_COOKIE_NAME", "lanqin_session"),
		SessionTTLHours:                 getenvInt("LANQIN_SESSION_TTL_HOURS", 24*7),
		AdminEmail:                      strings.ToLower(getenv("LANQIN_ADMIN_EMAIL", "admin@lanqin.local")),
		AdminPassword:                   getenv("LANQIN_ADMIN_PASSWORD", ""),
		PublicHostname:                  getenv("LANQIN_PUBLIC_HOSTNAME", "mail.lanqin.local"),
		PublicBaseURL:                   getenv("LANQIN_PUBLIC_BASE_URL", "http://localhost:5173"),
		SiteTitle:                       getenv("LANQIN_SITE_TITLE", defaultSiteTitle),
		RuleTimezone:                    getenv("LANQIN_RULE_TIMEZONE", ""),
		SMTPHost:                        getenv("LANQIN_SMTP_HOST", ""),
		SMTPPort:                        getenv("LANQIN_SMTP_PORT", "25"),
		SMTPUsername:                    getenv("LANQIN_SMTP_USERNAME", ""),
		SMTPPassword:                    getenv("LANQIN_SMTP_PASSWORD", ""),
		SMTPRequireTLS:                  getenvBool("LANQIN_SMTP_REQUIRE_TLS", false),
		SubmissionAddr:                  getenv("LANQIN_SUBMISSION_ADDR", ""),
		SubmissionTLSAddr:               getenv("LANQIN_SUBMISSION_TLS_ADDR", ""),
		SubmissionMaxMessageMB:          getenvInt("LANQIN_SUBMISSION_MAX_MESSAGE_MB", 35),
		TLSCertFile:                     getenv("LANQIN_TLS_CERT_FILE", ""),
		TLSKeyFile:                      getenv("LANQIN_TLS_KEY_FILE", ""),
		MaildirRoot:                     getenv("LANQIN_MAILDIR_ROOT", ""),
		MaildirScanSeconds:              getenvInt("LANQIN_MAILDIR_SCAN_SECONDS", defaultMaildirScanSeconds),
		AllowInsecureHTTP:               getenvBool("LANQIN_ALLOW_INSECURE_HTTP", false),
		TrustedProxyCount:               getenvIntAllowZero("LANQIN_TRUSTED_PROXY_COUNT", 0),
		AuthPolicySecret:                resolveAuthPolicySecret(dataDir),
		OpenRegistration:                getenvBool("LANQIN_OPEN_REGISTRATION", false),
		InviteRegistrationEnabled:       false,
		TwoFactorEnabled:                getenvBool("LANQIN_TWO_FACTOR_ENABLED", false),
		TurnstileEnabled:                getenvBool("LANQIN_TURNSTILE_ENABLED", false),
		TurnstileSiteKey:                getenv("LANQIN_TURNSTILE_SITE_KEY", ""),
		TurnstileSecretKey:              getenv("LANQIN_TURNSTILE_SECRET_KEY", ""),
		LinuxDoSSOEnabled:               false,
		LinuxDoRegistrationEnabled:      false,
		LinuxDoClientID:                 "",
		LinuxDoClientSecret:             "",
		LinuxDoRegistrationGroupIDs:     getenv("LANQIN_LINUXDO_REGISTRATION_GROUP_IDS", ""),
		CatchAllEnabled:                 getenvBool("LANQIN_CATCH_ALL_ENABLED", false),
		MailAutoRefresh:                 getenvBool("LANQIN_MAIL_AUTO_REFRESH", true),
		MailRefreshSeconds:              getenvInt("LANQIN_MAIL_REFRESH_SECONDS", 30),
		UserMailboxApplyEnabled:         getenvBool("LANQIN_USER_MAILBOX_APPLY_ENABLED", false),
		UserMailboxDomainIDs:            getenv("LANQIN_USER_MAILBOX_DOMAIN_IDS", ""),
		ReservedMailboxPrefixes:         getenv("LANQIN_RESERVED_MAILBOX_PREFIXES", "admin,postmaster,abuse,hostmaster,webmaster,root,security,noreply,no-reply,mailer-daemon"),
		ExternalIMAPEnabled:             getenvBool("LANQIN_EXTERNAL_IMAP_ENABLED", false),
		ExternalIMAPSecretKey:           getenv("LANQIN_EXTERNAL_IMAP_SECRET_KEY", ""),
		ExternalIMAPSyncSeconds:         getenvInt("LANQIN_EXTERNAL_IMAP_SYNC_SECONDS", 300),
		ExternalIMAPMaxMessageMB:        getenvIntAllowZero("LANQIN_EXTERNAL_IMAP_MAX_MESSAGE_MB", 50),
		ExternalIMAPAllowPrivateHosts:   getenvBool("LANQIN_EXTERNAL_IMAP_ALLOW_PRIVATE_HOSTS", false),
		ExternalIMAPAllowInsecure:       getenvBool("LANQIN_EXTERNAL_IMAP_ALLOW_INSECURE", false),
		ExternalIMAPGmailClientID:       getenv("LANQIN_EXTERNAL_IMAP_GMAIL_CLIENT_ID", ""),
		ExternalIMAPGmailClientSecret:   getenv("LANQIN_EXTERNAL_IMAP_GMAIL_CLIENT_SECRET", ""),
		ExternalIMAPOutlookClientID:     getenv("LANQIN_EXTERNAL_IMAP_OUTLOOK_CLIENT_ID", ""),
		ExternalIMAPOutlookClientSecret: getenv("LANQIN_EXTERNAL_IMAP_OUTLOOK_CLIENT_SECRET", ""),
		MailTranslateEnabled:            getenvBool("LANQIN_MAIL_TRANSLATE_ENABLED", true),
		MailTranslateMaxChars:           getenvInt("LANQIN_MAIL_TRANSLATE_MAX_CHARS", 8000),
		TelegramTranslateEnabled:        getenvBool("LANQIN_TELEGRAM_TRANSLATE_ENABLED", true),
		TranslateProvider:               normalizeTranslateProvider(getenv("LANQIN_TRANSLATE_PROVIDER", translateProviderBuiltin)),
		TranslateAIBaseURL:              getenv("LANQIN_TRANSLATE_AI_BASE_URL", ""),
		TranslateAIKey:                  getenv("LANQIN_TRANSLATE_AI_KEY", ""),
		TranslateAIModel:                getenv("LANQIN_TRANSLATE_AI_MODEL", ""),
		TranslateAIPrompt:               getenv("LANQIN_TRANSLATE_AI_PROMPT", ""),
		TranslateAIThinking:             normalizeTranslateAIThinking(getenv("LANQIN_TRANSLATE_AI_THINKING", translateAIThinkingDefault)),
		TelegramMiniAppEnabled:          getenvBool("LANQIN_TELEGRAM_MINI_APP_ENABLED", true),
		TelegramSummaryEnabled:          getenvBool("LANQIN_TELEGRAM_SUMMARY_ENABLED", false),
		SummaryAIBaseURL:                getenv("LANQIN_SUMMARY_AI_BASE_URL", ""),
		SummaryAIKey:                    getenv("LANQIN_SUMMARY_AI_KEY", ""),
		SummaryAIModel:                  getenv("LANQIN_SUMMARY_AI_MODEL", ""),
		SenderLogoDir:                   getenv("LANQIN_SENDER_LOGO_DIR", filepath.Join(dataDir, "logos")),
		NotificationSecretKey:           getenv("LANQIN_NOTIFICATION_SECRET_KEY", ""),
		TelegramNotifyMaxAgeMinutes:     getenvIntAllowZero("LANQIN_TELEGRAM_NOTIFY_MAX_AGE_MINUTES", 60),
		ExternalIMAPVerifyOnCreate:      getenvBool("LANQIN_EXTERNAL_IMAP_VERIFY_ON_CREATE", true),
		BackupSecretKey:                 getenv("LANQIN_BACKUP_SECRET_KEY", ""),
		BackupArtifactDir:               getenv("LANQIN_BACKUP_ARTIFACT_DIR", ""),
		BackupWorkspace:                 getenv("LANQIN_BACKUP_WORKSPACE", ""),
		BackupRestoreDir:                getenv("LANQIN_BACKUP_RESTORE_DIR", ""),
		BackupRecipient:                 getenv("LANQIN_BACKUP_RECIPIENT", ""),
		BackupDriveClientID:             getenv("LANQIN_BACKUP_DRIVE_CLIENT_ID", ""),
		BackupDriveClientSecret:         getenv("LANQIN_BACKUP_DRIVE_CLIENT_SECRET", ""),
		BackupNetworkAllowlistJSON:      getenv("LANQIN_BACKUP_NETWORK_ALLOWLIST_JSON", ""),
		BackupMaintenanceSocket:         getenv("LANQIN_BACKUP_MAINTENANCE_SOCKET", ""),
		DeliveryWebhookSecret:           getenv("LANQIN_DELIVERY_WEBHOOK_SECRET", ""),
		StatusWebhookURL:                getenv("LANQIN_STATUS_WEBHOOK_URL", ""),
		StatusWebhookSecret:             getenv("LANQIN_STATUS_WEBHOOK_SECRET", ""),
		StatusWebhookAllowPrivateHosts:  getenvBool("LANQIN_STATUS_WEBHOOK_ALLOW_PRIVATE_HOSTS", false),
	}
}

func getenv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func getenvBool(key string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if v == "" {
		return fallback
	}
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func getenvInt(key string, fallback int) int {
	return getenvIntAtLeast(key, fallback, 1)
}

// getenvIntAllowZero 用于 0 有明确含义（通常表示不限制）的配置项。
func getenvIntAllowZero(key string, fallback int) int {
	return getenvIntAtLeast(key, fallback, 0)
}

func getenvIntAtLeast(key string, fallback, minimum int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		slog.Warn("ignoring invalid integer environment variable", "key", key, "error", err)
		return fallback
	}
	if n < minimum {
		slog.Warn("ignoring out-of-range integer environment variable", "key", key, "value", n, "min", minimum)
		return fallback
	}
	return n
}

// resolveAuthPolicySecret keeps the Dovecot auth-policy endpoint authenticated even
// when the operator did not set LANQIN_AUTH_POLICY_SECRET. The secret lives in the
// data volume so the API and Dovecot (same or separate containers) read the same
// value; the entrypoints put it in auth_policy_server_url as ?key=...
func resolveAuthPolicySecret(dataDir string) string {
	if value := strings.TrimSpace(os.Getenv("LANQIN_AUTH_POLICY_SECRET")); value != "" {
		return value
	}
	path := strings.TrimSpace(os.Getenv("LANQIN_AUTH_POLICY_SECRET_FILE"))
	if path == "" {
		path = filepath.Join(dataDir, "auth-policy-secret")
	}
	data, err := os.ReadFile(path)
	if err == nil {
		return strings.TrimSpace(string(data))
	}
	// 读不出来就是空密钥：SMTP 提交与 IMAP 认证会被全部拒绝（fail-closed），
	// 而这种故障只在启动时取一次值，不报出来就只能靠「谁都登不上」去猜。
	// 文件不存在是正常的开发态（entrypoint 才生成），其余的读失败要喊出来。
	if !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("auth policy secret is unreadable; submissions and IMAP authentication will be rejected",
			"path", path, "error", err)
	}
	return ""
}
