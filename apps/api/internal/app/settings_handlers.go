package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/idna"
)

type SystemSettings struct {
	PublicHostname                      string   `json:"publicHostname"`
	PublicBaseURL                       string   `json:"publicBaseUrl"`
	SiteTitle                           string   `json:"siteTitle"`
	DefaultTheme                        string   `json:"defaultTheme"`
	AvailableThemes                     []string `json:"availableThemes"`
	SMTPHost                            string   `json:"smtpHost"`
	SMTPPort                            string   `json:"smtpPort"`
	SMTPUsername                        string   `json:"smtpUsername"`
	SMTPPasswordSet                     bool     `json:"smtpPasswordSet"`
	SMTPPasswordHint                    string   `json:"smtpPasswordHint"`
	SMTPRequireTLS                      bool     `json:"smtpRequireTls"`
	MaildirRoot                         string   `json:"maildirRoot"`
	MaildirScanSeconds                  int      `json:"maildirScanSeconds"`
	SessionTTLHours                     int      `json:"sessionTtlHours"`
	AllowInsecureHTTP                   bool     `json:"allowInsecureHttp"`
	OpenRegistration                    bool     `json:"openRegistration"`
	InviteRegistrationEnabled           bool     `json:"inviteRegistrationEnabled"`
	TwoFactorEnabled                    bool     `json:"twoFactorEnabled"`
	TurnstileEnabled                    bool     `json:"turnstileEnabled"`
	TurnstileSiteKey                    string   `json:"turnstileSiteKey"`
	TurnstileSecretSet                  bool     `json:"turnstileSecretSet"`
	TurnstileSecretHint                 string   `json:"turnstileSecretHint"`
	LinuxDoSSOEnabled                   bool     `json:"linuxDoSSOEnabled"`
	LinuxDoRegistrationEnabled          bool     `json:"linuxDoRegistrationEnabled"`
	LinuxDoClientID                     string   `json:"linuxDoClientId"`
	LinuxDoClientSecretSet              bool     `json:"linuxDoClientSecretSet"`
	LinuxDoClientSecretHint             string   `json:"linuxDoClientSecretHint"`
	LinuxDoCallbackURL                  string   `json:"linuxDoCallbackUrl"`
	LinuxDoRegistrationGroupIDs         []string `json:"linuxDoRegistrationGroupIds"`
	CatchAllEnabled                     bool     `json:"catchAllEnabled"`
	MailAutoRefresh                     bool     `json:"mailAutoRefresh"`
	MailRefreshSeconds                  int      `json:"mailRefreshSeconds"`
	UserMailboxApplyEnabled             bool     `json:"userMailboxApplyEnabled"`
	UserMailboxDomainIDs                []string `json:"userMailboxDomainIds"`
	ReservedMailboxPrefixes             string   `json:"reservedMailboxPrefixes"`
	ExternalIMAPEnabled                 bool     `json:"externalImapEnabled"`
	ExternalIMAPSecretSet               bool     `json:"externalImapSecretSet"`
	ExternalIMAPSecretHint              string   `json:"externalImapSecretHint"`
	ExternalIMAPSyncSeconds             int      `json:"externalImapSyncSeconds"`
	ExternalIMAPAllowPrivateHosts       bool     `json:"externalImapAllowPrivateHosts"`
	ExternalIMAPGmailClientID           string   `json:"externalImapGmailClientId"`
	ExternalIMAPGmailClientSecretSet    bool     `json:"externalImapGmailClientSecretSet"`
	ExternalIMAPGmailClientSecretHint   string   `json:"externalImapGmailClientSecretHint"`
	ExternalIMAPOutlookClientID         string   `json:"externalImapOutlookClientId"`
	ExternalIMAPOutlookClientSecretSet  bool     `json:"externalImapOutlookClientSecretSet"`
	ExternalIMAPOutlookClientSecretHint string   `json:"externalImapOutlookClientSecretHint"`
	MailTranslateEnabled                bool     `json:"mailTranslateEnabled"`
	MailTranslateAuto                   bool     `json:"mailTranslateAuto"`
	TelegramTranslateEnabled            bool     `json:"telegramTranslateEnabled"`
	TranslateProvider                   string   `json:"translateProvider"`
	TranslateAIBaseURL                  string   `json:"translateAiBaseUrl"`
	TranslateAIKeySet                   bool     `json:"translateAiKeySet"`
	// TranslateAIKeyHint 是已存密钥的辨认指纹（dd37******e7a1），明文不出后端。
	TranslateAIKeyHint  string `json:"translateAiKeyHint"`
	TranslateAIModel    string `json:"translateAiModel"`
	TranslateAIPrompt   string `json:"translateAiPrompt"`
	TranslateAIThinking string `json:"translateAiThinking"`
	// Telegram Mini App 与推送摘要各自独立：摘要不复用翻译的 AI 配置，
	// 管理员可以给摘要单独指一个更便宜的模型或完全关掉。
	TelegramMiniAppEnabled bool   `json:"telegramMiniAppEnabled"`
	TelegramSummaryEnabled bool   `json:"telegramSummaryEnabled"`
	SummaryAIBaseURL       string `json:"summaryAiBaseUrl"`
	SummaryAIKeySet        bool   `json:"summaryAiKeySet"`
	SummaryAIKeyHint       string `json:"summaryAiKeyHint"`
	SummaryAIModel         string `json:"summaryAiModel"`
	SummaryAIThinking      string `json:"summaryAiThinking"`
}

type systemSettingsUpdate struct {
	PublicHostname                  string   `json:"publicHostname"`
	PublicBaseURL                   string   `json:"publicBaseUrl"`
	SiteTitle                       string   `json:"siteTitle"`
	DefaultTheme                    string   `json:"defaultTheme"`
	AvailableThemes                 []string `json:"availableThemes"`
	SMTPHost                        string   `json:"smtpHost"`
	SMTPPort                        string   `json:"smtpPort"`
	SMTPUsername                    string   `json:"smtpUsername"`
	SMTPPassword                    string   `json:"smtpPassword"`
	SMTPRequireTLS                  bool     `json:"smtpRequireTls"`
	MaildirRoot                     string   `json:"maildirRoot"`
	MaildirScanSeconds              int      `json:"maildirScanSeconds"`
	SessionTTLHours                 int      `json:"sessionTtlHours"`
	AllowInsecureHTTP               bool     `json:"allowInsecureHttp"`
	OpenRegistration                bool     `json:"openRegistration"`
	InviteRegistrationEnabled       bool     `json:"inviteRegistrationEnabled"`
	TwoFactorEnabled                bool     `json:"twoFactorEnabled"`
	TurnstileEnabled                bool     `json:"turnstileEnabled"`
	TurnstileSiteKey                string   `json:"turnstileSiteKey"`
	TurnstileSecretKey              string   `json:"turnstileSecretKey"`
	LinuxDoSSOEnabled               bool     `json:"linuxDoSSOEnabled"`
	LinuxDoRegistrationEnabled      bool     `json:"linuxDoRegistrationEnabled"`
	LinuxDoClientID                 string   `json:"linuxDoClientId"`
	LinuxDoClientSecret             string   `json:"linuxDoClientSecret"`
	LinuxDoRegistrationGroupIDs     []string `json:"linuxDoRegistrationGroupIds"`
	CatchAllEnabled                 bool     `json:"catchAllEnabled"`
	MailAutoRefresh                 bool     `json:"mailAutoRefresh"`
	MailRefreshSeconds              int      `json:"mailRefreshSeconds"`
	UserMailboxApplyEnabled         bool     `json:"userMailboxApplyEnabled"`
	UserMailboxDomainIDs            []string `json:"userMailboxDomainIds"`
	ReservedMailboxPrefixes         string   `json:"reservedMailboxPrefixes"`
	ExternalIMAPEnabled             bool     `json:"externalImapEnabled"`
	ExternalIMAPSecretKey           string   `json:"externalImapSecretKey"`
	ExternalIMAPSyncSeconds         int      `json:"externalImapSyncSeconds"`
	ExternalIMAPAllowPrivateHosts   bool     `json:"externalImapAllowPrivateHosts"`
	ExternalIMAPGmailClientID       string   `json:"externalImapGmailClientId"`
	ExternalIMAPGmailClientSecret   string   `json:"externalImapGmailClientSecret"`
	ExternalIMAPOutlookClientID     string   `json:"externalImapOutlookClientId"`
	ExternalIMAPOutlookClientSecret string   `json:"externalImapOutlookClientSecret"`
	MailTranslateEnabled            bool     `json:"mailTranslateEnabled"`
	MailTranslateAuto               bool     `json:"mailTranslateAuto"`
	TelegramTranslateEnabled        bool     `json:"telegramTranslateEnabled"`
	TranslateProvider               string   `json:"translateProvider"`
	TranslateAIBaseURL              string   `json:"translateAiBaseUrl"`
	TranslateAIKey                  string   `json:"translateAiKey"`
	TranslateAIModel                string   `json:"translateAiModel"`
	TranslateAIPrompt               string   `json:"translateAiPrompt"`
	TranslateAIThinking             string   `json:"translateAiThinking"`
	TelegramMiniAppEnabled          bool     `json:"telegramMiniAppEnabled"`
	TelegramSummaryEnabled          bool     `json:"telegramSummaryEnabled"`
	SummaryAIBaseURL                string   `json:"summaryAiBaseUrl"`
	SummaryAIKey                    string   `json:"summaryAiKey"`
	SummaryAIModel                  string   `json:"summaryAiModel"`
	SummaryAIThinking               string   `json:"summaryAiThinking"`

	// ClearSecrets 显式删除已存密钥。空串仍然表示「不修改」：一个只改了站点
	// 标题的部分更新不能把 SMTP 口令清掉，但没有清除入口又会让退役凭据
	// 永久留在 system_settings 与每日备份里，所以单开一条显式通道。
	ClearSecrets []string `json:"clearSecrets"`

	// present records which keys the client actually sent. 缺省值不能当成 false/空：
	// 一个只带 siteTitle 的 POST 以前会把 twoFactorEnabled、turnstileEnabled 等
	// 全部写成 false，等于静默关闭安全功能。
	present map[string]bool
}

func (u *systemSettingsUpdate) UnmarshalJSON(data []byte) error {
	type plain systemSettingsUpdate
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*u = systemSettingsUpdate(decoded)
	u.present = make(map[string]bool, len(raw))
	for key, value := range raw {
		// 显式 null 当作「没提交」：JSON null 落到 Go 零值会把 twoFactorEnabled
		// 这类安全开关静默写成 false、把 maildirRoot 清空。
		// 客户端要表示「关掉」必须发 false / ""，不要发 null。
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			continue
		}
		u.present[key] = true
	}
	return nil
}

func (u systemSettingsUpdate) has(key string) bool {
	return u.present[key]
}

type PublicSettings struct {
	OpenRegistration           bool     `json:"openRegistration"`
	InviteRegistrationEnabled  bool     `json:"inviteRegistrationEnabled"`
	TurnstileEnabled           bool     `json:"turnstileEnabled"`
	TurnstileSiteKey           string   `json:"turnstileSiteKey"`
	PublicHostname             string   `json:"publicHostname"`
	SiteTitle                  string   `json:"siteTitle"`
	DefaultTheme               string   `json:"defaultTheme"`
	AvailableThemes            []string `json:"availableThemes"`
	MailAutoRefresh            bool     `json:"mailAutoRefresh"`
	MailRefreshMs              int      `json:"mailRefreshMs"`
	MailTranslateAuto          bool     `json:"mailTranslateAuto"`
	MaxOutboundMessageBytes    int64    `json:"maxOutboundMessageBytes"`
	ExternalIMAPEnabled        bool     `json:"externalImapEnabled"`
	ExternalIMAPGmailOAuth     bool     `json:"externalImapGmailOAuth"`
	ExternalIMAPOutlookOAuth   bool     `json:"externalImapOutlookOAuth"`
	LinuxDoSSOEnabled          bool     `json:"linuxDoSSOEnabled"`
	LinuxDoRegistrationEnabled bool     `json:"linuxDoRegistrationEnabled"`
	// TwoFactorEnabled is the site-wide switch. When it is off every
	// /me/2fa/setup returns 400, so the profile page must not offer the button.
	TwoFactorEnabled bool `json:"twoFactorEnabled"`
	// Mini App 由管理员全局开关；关闭后 /tg 不再换会话，机器人菜单按钮也退回默认。
	TelegramMiniAppEnabled bool           `json:"telegramMiniAppEnabled"`
	MailboxDomains         []PublicDomain `json:"mailboxDomains,omitempty"`
}

type PublicDomain struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type smtpTestRequest struct {
	To string `json:"to"`
	// 可选覆盖项：管理员在设置页改了 SMTP 参数但还没保存时，测试发送应当用
	// 屏幕上这份配置发信，否则测的是旧配置，通过后保存反而发不出去。
	// 留空表示沿用已保存的值；密码留空同样表示沿用已保存的密码。
	SMTPHost       *string `json:"smtpHost,omitempty"`
	SMTPPort       *string `json:"smtpPort,omitempty"`
	SMTPUsername   *string `json:"smtpUsername,omitempty"`
	SMTPPassword   *string `json:"smtpPassword,omitempty"`
	SMTPRequireTLS *bool   `json:"smtpRequireTls,omitempty"`
}

func (r smtpTestRequest) hasOverrides() bool {
	return r.SMTPHost != nil || r.SMTPPort != nil || r.SMTPUsername != nil || r.SMTPPassword != nil || r.SMTPRequireTLS != nil
}

func (a *App) handleGetSystemSettings(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, a.systemSettingsSnapshot())
}

// Worker intervals become time.Duration and the public refresh interval
// becomes an integer millisecond count. Check before either conversion.
const maxWorkerSeconds = math.MaxInt64 / int64(time.Second)
const maxRefreshSeconds = math.MaxInt / 1000

func normalizeSettingsIntervals(cfg *Config) {
	if cfg.MaildirScanSeconds <= 0 || int64(cfg.MaildirScanSeconds) > maxWorkerSeconds {
		cfg.MaildirScanSeconds = defaultMaildirScanSeconds
	}
	if cfg.ExternalIMAPSyncSeconds <= 0 || int64(cfg.ExternalIMAPSyncSeconds) > maxWorkerSeconds {
		cfg.ExternalIMAPSyncSeconds = 300
	}
	if cfg.MailRefreshSeconds <= 0 || cfg.MailRefreshSeconds > maxRefreshSeconds {
		cfg.MailRefreshSeconds = 30
	}
}

func (a *App) handlePublicSettings(w http.ResponseWriter, r *http.Request) {
	// 只读一次快照：GET 不持有 settingsUpdateMu，逐字段调用 a.config() 会在并发
	// 保存发布新快照时返回新旧混拼的响应（如 enabled 用新值、站点密钥用旧值）。
	snap := *a.config()
	enabled := snap.TurnstileEnabled && strings.TrimSpace(snap.TurnstileSiteKey) != "" && strings.TrimSpace(snap.TurnstileSecretKey) != ""
	normalizeSettingsIntervals(&snap)
	// 与 linuxDoEnabled 同口径，但基于本请求的快照，避免与其它字段撕裂。
	linuxDoEnabled := snap.LinuxDoSSOEnabled && validateLinuxDoSettings(snap) == nil
	// 只暴露「是否已配置」的布尔值：前端据此禁用 OAuth 按钮，避免用户点了才吃 400。
	// OAuth 未配置时按钮仍应可见，否则管理员看不出还需要配什么。
	gmailOAuthConfigured := strings.TrimSpace(snap.ExternalIMAPGmailClientID) != "" && strings.TrimSpace(snap.ExternalIMAPGmailClientSecret) != ""
	outlookOAuthConfigured := strings.TrimSpace(snap.ExternalIMAPOutlookClientID) != "" && strings.TrimSpace(snap.ExternalIMAPOutlookClientSecret) != ""
	settings := PublicSettings{OpenRegistration: snap.OpenRegistration, InviteRegistrationEnabled: snap.InviteRegistrationEnabled, TurnstileEnabled: enabled, TurnstileSiteKey: snap.TurnstileSiteKey, PublicHostname: snap.PublicHostname, SiteTitle: snap.SiteTitle, MailAutoRefresh: snap.MailAutoRefresh, MailRefreshMs: snap.MailRefreshSeconds * 1000, MailTranslateAuto: snap.MailTranslateAuto, MaxOutboundMessageBytes: outboundMessageSizeLimit(snap), ExternalIMAPEnabled: snap.ExternalIMAPEnabled, ExternalIMAPGmailOAuth: gmailOAuthConfigured, ExternalIMAPOutlookOAuth: outlookOAuthConfigured, LinuxDoSSOEnabled: linuxDoEnabled, LinuxDoRegistrationEnabled: linuxDoEnabled && snap.LinuxDoRegistrationEnabled, TwoFactorEnabled: snap.TwoFactorEnabled, TelegramMiniAppEnabled: snap.TelegramMiniAppEnabled}

	settings.DefaultTheme = snap.DefaultTheme
	settings.AvailableThemes = strings.Split(snap.AvailableThemes, ",")

	// Include available domains for mailbox creation during registration
	if snap.OpenRegistration || snap.InviteRegistrationEnabled || (linuxDoEnabled && snap.LinuxDoRegistrationEnabled) {
		rows, err := a.db.QueryContext(r.Context(), `SELECT id, name FROM domains WHERE status='active' ORDER BY name`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var d PublicDomain
				if err := rows.Scan(&d.ID, &d.Name); err != nil {
					continue
				}
				settings.MailboxDomains = append(settings.MailboxDomains, d)
			}
			if err := rows.Err(); err != nil {
				a.log.Warn("public registration domains read incompletely", "error", err)
			}
		}
	}

	respondJSON(w, http.StatusOK, settings)
}

func (a *App) handleUpdateSystemSettings(w http.ResponseWriter, r *http.Request) {
	var req systemSettingsUpdate
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	// 决策3 fail-closed：未配置 BLUE_MAIL_NOTIFICATION_SECRET_KEY 时拒绝写入任何新的敏感密钥，
	// 避免 sealSettingSecret 原样落明文。未提交的字段沿用旧值（含历史明文）不受影响。
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		submitted := map[string]string{
			"smtpPassword":                    req.SMTPPassword,
			"turnstileSecretKey":              req.TurnstileSecretKey,
			"linuxDoClientSecret":             req.LinuxDoClientSecret,
			"externalImapSecretKey":           req.ExternalIMAPSecretKey,
			"externalImapGmailClientSecret":   req.ExternalIMAPGmailClientSecret,
			"externalImapOutlookClientSecret": req.ExternalIMAPOutlookClientSecret,
			"translateAiKey":                  req.TranslateAIKey,
			"summaryAiKey":                    req.SummaryAIKey,
		}
		for _, key := range settingSecretKeys {
			if req.has(key) && strings.TrimSpace(submitted[key]) != "" && !strings.HasPrefix(submitted[key], "enc:v1:") {
				badRequest(w, errors.New("未配置加密密钥，拒绝保存敏感信息"))
				return
			}
		}
	}
	// 保存是「读整份配置快照 → 校验 → upsert 全部键 → 发布新快照」的读改写：
	// 两个管理员同时保存时，后到的请求若仍以自己开始时读到的旧配置为底稿，
	// 就会把前一次刚写入的字段整份覆盖回去。这里串行化整段读写，并让下面的
	// 门禁比较全部对着同一份 snapshot，避免校验与落库看到不同版本的配置。
	a.settingsUpdateMu.Lock()
	defer a.settingsUpdateMu.Unlock()
	snapshot := *a.config()
	next := snapshot
	if err := next.updateThemes(req); err != nil {
		badRequest(w, err)
		return
	}
	// 未提交的字段一律沿用当前值；否则部分 POST 会把安全开关/连接参数清空。
	if !req.has("publicHostname") {
		req.PublicHostname = next.PublicHostname
	}
	if !req.has("publicBaseUrl") {
		req.PublicBaseURL = next.PublicBaseURL
	}
	if !req.has("siteTitle") {
		req.SiteTitle = next.SiteTitle
	}
	if !req.has("smtpHost") {
		req.SMTPHost = next.SMTPHost
	}
	if !req.has("smtpPort") {
		req.SMTPPort = next.SMTPPort
	}
	if !req.has("smtpUsername") {
		req.SMTPUsername = next.SMTPUsername
	}
	if !req.has("smtpRequireTls") {
		req.SMTPRequireTLS = next.SMTPRequireTLS
	}
	if !req.has("maildirRoot") {
		req.MaildirRoot = next.MaildirRoot
	}
	if !req.has("maildirScanSeconds") {
		req.MaildirScanSeconds = next.MaildirScanSeconds
	}
	if !req.has("sessionTtlHours") {
		req.SessionTTLHours = next.SessionTTLHours
	}
	if !req.has("allowInsecureHttp") {
		req.AllowInsecureHTTP = next.AllowInsecureHTTP
	}
	if !req.has("openRegistration") {
		req.OpenRegistration = next.OpenRegistration
	}
	if !req.has("inviteRegistrationEnabled") {
		req.InviteRegistrationEnabled = next.InviteRegistrationEnabled
	}
	if !req.has("twoFactorEnabled") {
		req.TwoFactorEnabled = next.TwoFactorEnabled
	}
	if !req.has("turnstileEnabled") {
		req.TurnstileEnabled = next.TurnstileEnabled
	}
	if !req.has("turnstileSiteKey") {
		req.TurnstileSiteKey = next.TurnstileSiteKey
	}
	if !req.has("linuxDoSSOEnabled") {
		req.LinuxDoSSOEnabled = next.LinuxDoSSOEnabled
	}
	if !req.has("linuxDoRegistrationEnabled") {
		req.LinuxDoRegistrationEnabled = next.LinuxDoRegistrationEnabled
	}
	if !req.has("linuxDoClientId") {
		req.LinuxDoClientID = next.LinuxDoClientID
	}
	if !req.has("linuxDoRegistrationGroupIds") {
		req.LinuxDoRegistrationGroupIDs = cleanIDList(strings.Split(next.LinuxDoRegistrationGroupIDs, ","))
	}
	if !req.has("catchAllEnabled") {
		req.CatchAllEnabled = next.CatchAllEnabled
	}
	if !req.has("mailAutoRefresh") {
		req.MailAutoRefresh = next.MailAutoRefresh
	}
	if !req.has("mailRefreshSeconds") {
		req.MailRefreshSeconds = next.MailRefreshSeconds
	}
	if !req.has("userMailboxApplyEnabled") {
		req.UserMailboxApplyEnabled = next.UserMailboxApplyEnabled
	}
	if !req.has("userMailboxDomainIds") {
		req.UserMailboxDomainIDs = cleanIDList(strings.Split(next.UserMailboxDomainIDs, ","))
	}
	if !req.has("reservedMailboxPrefixes") {
		req.ReservedMailboxPrefixes = next.ReservedMailboxPrefixes
	}
	if !req.has("externalImapEnabled") {
		req.ExternalIMAPEnabled = next.ExternalIMAPEnabled
	}
	if !req.has("externalImapSyncSeconds") {
		req.ExternalIMAPSyncSeconds = next.ExternalIMAPSyncSeconds
	}
	if !req.has("externalImapAllowPrivateHosts") {
		req.ExternalIMAPAllowPrivateHosts = next.ExternalIMAPAllowPrivateHosts
	}
	if !req.has("externalImapGmailClientId") {
		req.ExternalIMAPGmailClientID = next.ExternalIMAPGmailClientID
	}
	if !req.has("externalImapOutlookClientId") {
		req.ExternalIMAPOutlookClientID = next.ExternalIMAPOutlookClientID
	}
	// 翻译相关字段同样要回退：任何只改其它设置的部分 POST 都不能把翻译开关
	// 写成 false、把引擎写回 builtin，否则站点会无声退回内置引擎。
	if !req.has("mailTranslateEnabled") {
		req.MailTranslateEnabled = next.MailTranslateEnabled
	}
	if !req.has("mailTranslateAuto") {
		req.MailTranslateAuto = next.MailTranslateAuto
	}
	if !req.has("telegramTranslateEnabled") {
		req.TelegramTranslateEnabled = next.TelegramTranslateEnabled
	}
	if !req.has("translateProvider") {
		req.TranslateProvider = next.TranslateProvider
	}
	if !req.has("translateAiBaseUrl") {
		req.TranslateAIBaseURL = next.TranslateAIBaseURL
	}
	if !req.has("translateAiModel") {
		req.TranslateAIModel = next.TranslateAIModel
	}
	if !req.has("translateAiPrompt") {
		req.TranslateAIPrompt = next.TranslateAIPrompt
	}
	if !req.has("translateAiThinking") {
		req.TranslateAIThinking = next.TranslateAIThinking
	}
	if !req.has("telegramMiniAppEnabled") {
		req.TelegramMiniAppEnabled = next.TelegramMiniAppEnabled
	}
	if !req.has("telegramSummaryEnabled") {
		req.TelegramSummaryEnabled = next.TelegramSummaryEnabled
	}
	if !req.has("summaryAiBaseUrl") {
		req.SummaryAIBaseURL = next.SummaryAIBaseURL
	}
	if !req.has("summaryAiModel") {
		req.SummaryAIModel = next.SummaryAIModel
	}
	if !req.has("summaryAiThinking") {
		req.SummaryAIThinking = next.SummaryAIThinking
	}
	next.PublicHostname = normalizeHostname(req.PublicHostname)
	if next.PublicHostname == "" {
		badRequest(w, errors.New("publicHostname is required"))
		return
	}
	// 这个值会直接进 EHLO、出站 Message-ID 的域名部分和域名管理页生成的 DNS
	// 记录名。带端口/路径/空格的「看起来像地址」输入以前会静默落库，之后外发
	// 邮件的 `Message-ID: <…@host:25>` 与 EHLO 都不合法，且界面仍提示已保存。
	if problem := publicHostnameProblem(next.PublicHostname); problem != "" {
		badRequest(w, errors.New(problem))
		return
	}
	currentBaseURL := next.PublicBaseURL
	next.PublicBaseURL = strings.TrimSpace(req.PublicBaseURL)
	// 留空等于「不修改」，不是「清空」。CSRF 守卫和 CORS 都拿这个源地址和
	// 浏览器 Origin 比较，存成空串会让之后所有带 Origin 的写请求（含登录）
	// 全部 403，而且 DB 值在启动时覆盖 env，重启也不会自愈。
	if next.PublicBaseURL == "" {
		next.PublicBaseURL = currentBaseURL
	}
	if next.PublicBaseURL != "" {
		parsed, parseErr := url.Parse(next.PublicBaseURL)
		validScheme := parsed != nil && parsed.Scheme == "https"
		if parsed != nil && parsed.Scheme == "http" && req.AllowInsecureHTTP {
			validScheme = true
		}
		if parseErr != nil || parsed == nil || parsed.Host == "" || parsed.User != nil || !validScheme {
			badRequest(w, errors.New("publicBaseUrl 必须是 https 地址（明文 http 需同时开启 allowInsecureHttp）"))
			return
		}
		// 浏览器发来的 Origin 只有 scheme://host，永远不带结尾斜杠或路径。
		// CSRF 守卫按源地址比较，保存成 .../ 会让之后所有写请求 403。
		if parsed.RawQuery != "" || parsed.Fragment != "" || strings.Trim(parsed.Path, "/") != "" {
			badRequest(w, errors.New("publicBaseUrl 只接受源地址，不能带路径、查询参数或结尾斜杠"))
			return
		}
		origin, err := settingsPublicOrigin(*parsed)
		if err != nil {
			badRequest(w, err)
			return
		}
		next.PublicBaseURL = origin
	}
	next.SiteTitle = strings.TrimSpace(req.SiteTitle)
	if next.SiteTitle == "" {
		next.SiteTitle = "BlueMail Email"
	}
	if len([]rune(next.SiteTitle)) > 80 {
		badRequest(w, errors.New("siteTitle must be 80 characters or fewer"))
		return
	}
	next.SMTPHost = strings.TrimSpace(req.SMTPHost)
	// 清空中继主机等于让所有外域邮件静默消失：enqueueSend 见 SMTPHost 为空
	// 就直接返回，不入队，webmail/OpenAPI 仍然 201 并留一份 Sent 副本。
	// 纯本地投递模式请用环境变量 BLUE_MAIL_SMTP_HOST（不走这段保存路径）。
	if req.has("smtpHost") && next.SMTPHost == "" && strings.TrimSpace(snapshot.SMTPHost) != "" {
		badRequest(w, errors.New("smtpHost 不能留空：清空后外域邮件无法投递"))
		return
	}
	next.SMTPPort = strings.TrimSpace(req.SMTPPort)
	if next.SMTPPort == "" {
		next.SMTPPort = "25"
	}
	if port, err := strconv.Atoi(next.SMTPPort); err != nil || port < 1 || port > 65535 {
		badRequest(w, errors.New("smtpPort must be between 1 and 65535"))
		return
	} else {
		next.SMTPPort = strconv.Itoa(port)
	}
	next.SMTPUsername = strings.TrimSpace(req.SMTPUsername)
	if strings.TrimSpace(req.SMTPPassword) != "" {
		next.SMTPPassword = req.SMTPPassword
	}
	next.SMTPRequireTLS = req.SMTPRequireTLS
	// SMTP 中继参数决定全部外域邮件的去向：把 host/port/账号指到自建服务器，
	// 所有出站邮件（含正文与收件人）都会流经对方。它和注册入口同属实例级
	// 安全边界，不能由只持有 admin.settings.update 的委派管理员修改。
	currentSMTPPort := strings.TrimSpace(snapshot.SMTPPort)
	if currentSMTPPort == "" {
		currentSMTPPort = "25"
	}
	if next.SMTPHost != strings.TrimSpace(snapshot.SMTPHost) ||
		next.SMTPPort != currentSMTPPort ||
		next.SMTPUsername != strings.TrimSpace(snapshot.SMTPUsername) ||
		next.SMTPRequireTLS != snapshot.SMTPRequireTLS ||
		(req.has("smtpPassword") && strings.TrimSpace(req.SMTPPassword) != "") {
		actor := currentUser(r)
		if actor == nil || actor.Role != "admin" {
			respondError(w, http.StatusForbidden, "只有超级管理员可以修改 SMTP 中继参数")
			return
		}
	}
	if next.SMTPUsername != "" && !next.SMTPRequireTLS && !strings.EqualFold(next.SMTPHost, "localhost") && next.SMTPHost != "127.0.0.1" && next.SMTPHost != "::1" {
		// Go 的 PlainAuth 拒绝在明文连接上发送口令，这里提前拦住，
		// 否则每次发信都会在 AUTH 阶段失败并重试到永久失败。
		badRequest(w, errors.New("smtpHost 不是本机时必须开启 smtpRequireTls，否则无法发送认证信息"))
		return
	}
	next.MaildirRoot = strings.TrimSpace(req.MaildirRoot)
	// maildirRoot 决定新邮件落到哪、扫描器读哪：存成空串或不可写目录时同步会
	// 静默停摆（网页看不到新信、IMAP 也没有），而 /readyz 的 storage 检查在空值
	// 分支直接 return nil，健康检查照样全绿。只在客户端真的提交这个字段时校验，
	// 避免连带挡掉其它字段的部分更新。
	if req.has("maildirRoot") {
		current := strings.TrimSpace(snapshot.MaildirRoot)
		// 已有目录不能被清空：同步会停摆而健康检查仍绿。当前本来就为空时允许
		// 保持为空（测试/无 maildir 部署），只挡「把能用的目录改坏」。
		if next.MaildirRoot == "" {
			if current != "" {
				badRequest(w, errors.New("maildirRoot 不能为空：新邮件投递与本地索引都依赖该目录"))
				return
			}
		} else if next.MaildirRoot != current {
			if err := validateMaildirRoot(next.MaildirRoot); err != nil {
				badRequest(w, err)
				return
			}
			// 校验失败不能放行：查不到邮箱或 Scan 失败时（锁库、磁盘故障），
			// 以前 err != nil 会让整个条件为假而直接保存，等于没校验。
			ok, checked, verifyErr := a.maildirRootMatchesDeliveryTree(r.Context(), next.MaildirRoot)
			if verifyErr != nil {
				a.log.Error("failed to verify maildirRoot against delivery tree", "error", verifyErr)
				respondError(w, http.StatusInternalServerError, "failed to verify maildirRoot")
				return
			}
			if checked > 0 && !ok {
				badRequest(w, errors.New("该目录下找不到任何邮箱的 Maildir，看起来不是邮件实际落盘的根目录"))
				return
			}
		}
	}
	if int64(req.MaildirScanSeconds) > maxWorkerSeconds || int64(req.ExternalIMAPSyncSeconds) > maxWorkerSeconds || req.MailRefreshSeconds > maxRefreshSeconds {
		badRequest(w, errors.New("mail scan, sync or refresh interval is too large"))
		return
	}
	next.MaildirScanSeconds = req.MaildirScanSeconds
	next.SessionTTLHours = sessionTTLHours(req.SessionTTLHours)
	next.AllowInsecureHTTP = req.AllowInsecureHTTP
	// 传输安全与出站身份同样是实例级边界：allowInsecureHttp 会让会话 cookie
	// 失去 Secure、把 http 源放进 CORS/CSRF 白名单；publicBaseUrl/publicHostname
	// 决定登录跳转、出站 EHLO/Message-ID 与 DNS 记录页。委派管理员不能改。
	// 比较前把当前值也归一化：库里/环境变量里的 publicBaseUrl 可能带尾斜杠、
	// publicHostname 可能大写或带端口，原样重存一遍不该被判成「修改」。
	currentPublicHostname := normalizeHostname(snapshot.PublicHostname)
	currentPublicBaseURL := strings.TrimSpace(snapshot.PublicBaseURL)
	if currentPublicBaseURL != "" {
		if parsed, parseErr := url.Parse(currentPublicBaseURL); parseErr == nil && parsed != nil {
			if origin, err := settingsPublicOrigin(*parsed); err == nil {
				currentPublicBaseURL = origin
			}
		}
	}
	if next.AllowInsecureHTTP != snapshot.AllowInsecureHTTP ||
		next.PublicBaseURL != currentPublicBaseURL ||
		next.PublicHostname != currentPublicHostname {
		actor := currentUser(r)
		if actor == nil || actor.Role != "admin" {
			respondError(w, http.StatusForbidden, "只有超级管理员可以修改传输安全与站点域名设置")
			return
		}
	}
	next.OpenRegistration = req.OpenRegistration
	next.InviteRegistrationEnabled = req.InviteRegistrationEnabled
	next.TwoFactorEnabled = req.TwoFactorEnabled
	next.TurnstileEnabled = req.TurnstileEnabled
	// 注册入口与人机验证是实例级安全边界，不是普通设置项：只持有
	// admin.settings.update 的委派管理员不能替整个站点打开开放注册、打开邀请
	// 注册入口或关闭 Turnstile。与下面 Linux.do 注册组的既有约束同一口径。
	if next.OpenRegistration != snapshot.OpenRegistration ||
		next.InviteRegistrationEnabled != snapshot.InviteRegistrationEnabled ||
		next.TwoFactorEnabled != snapshot.TwoFactorEnabled ||
		next.TurnstileEnabled != snapshot.TurnstileEnabled {
		actor := currentUser(r)
		if actor == nil || actor.Role != "admin" {
			respondError(w, http.StatusForbidden, "只有超级管理员可以修改注册入口、二次验证与人机验证开关")
			return
		}
	}
	next.TurnstileSiteKey = strings.TrimSpace(req.TurnstileSiteKey)
	if strings.TrimSpace(req.TurnstileSecretKey) != "" {
		next.TurnstileSecretKey = strings.TrimSpace(req.TurnstileSecretKey)
	}
	if next.TurnstileEnabled && (next.TurnstileSiteKey == "" || next.TurnstileSecretKey == "") {
		badRequest(w, errors.New("turnstile keys are required when enabled"))
		return
	}
	next.LinuxDoSSOEnabled = req.LinuxDoSSOEnabled
	next.LinuxDoRegistrationEnabled = req.LinuxDoRegistrationEnabled
	next.LinuxDoClientID = strings.TrimSpace(req.LinuxDoClientID)
	if strings.TrimSpace(req.LinuxDoClientSecret) != "" {
		next.LinuxDoClientSecret = strings.TrimSpace(req.LinuxDoClientSecret)
	}
	// Assigning a permission group is an authorization decision, not a settings
	// tweak: Linux.do sign-ups join this group through writeUserPermissionGroups,
	// which by design skips the actor-based grant checks. Left on
	// admin.settings.update, a settings operator could point it at a group holding
	// permissions they lack and then register a Linux.do account into it. The same
	// reasoning already restricts invite codes to super administrators.
	requestedLinuxDoGroups := strings.Join(cleanIDList(req.LinuxDoRegistrationGroupIDs), ",")
	// 比较对象也要归一化：库里/env 的原始值可能带空格（" a , b "），
	// 直接比对会让只改其它字段的部分保存被误判成「修改注册用户组」而 403。
	currentLinuxDoGroups := strings.Join(cleanIDList(strings.Split(next.LinuxDoRegistrationGroupIDs, ",")), ",")
	if requestedLinuxDoGroups != currentLinuxDoGroups {
		actor := currentUser(r)
		if actor == nil || actor.Role != "admin" {
			respondError(w, http.StatusForbidden, "只有超级管理员可以修改 Linux.do 注册用户组")
			return
		}
		if err := a.validateAssignableGroupIDsTx(r.Context(), nil, cleanIDList(req.LinuxDoRegistrationGroupIDs)); err != nil {
			badRequest(w, err)
			return
		}
		next.LinuxDoRegistrationGroupIDs = requestedLinuxDoGroups
	}
	if err := validateLinuxDoSettings(next); err != nil {
		badRequest(w, err)
		return
	}
	next.CatchAllEnabled = req.CatchAllEnabled
	next.MailAutoRefresh = req.MailAutoRefresh
	next.MailRefreshSeconds = req.MailRefreshSeconds
	next.UserMailboxApplyEnabled = req.UserMailboxApplyEnabled
	next.UserMailboxDomainIDs = strings.Join(cleanIDList(req.UserMailboxDomainIDs), ",")
	next.ReservedMailboxPrefixes = strings.Join(parseReservedPrefixes(req.ReservedMailboxPrefixes), ",")
	next.ExternalIMAPEnabled = req.ExternalIMAPEnabled
	if strings.TrimSpace(req.ExternalIMAPSecretKey) != "" {
		next.ExternalIMAPSecretKey = strings.TrimSpace(req.ExternalIMAPSecretKey)
	}
	next.ExternalIMAPSyncSeconds = req.ExternalIMAPSyncSeconds
	normalizeSettingsIntervals(&next)
	next.ExternalIMAPAllowPrivateHosts = req.ExternalIMAPAllowPrivateHosts
	next.ExternalIMAPGmailClientID = strings.TrimSpace(req.ExternalIMAPGmailClientID)
	if strings.TrimSpace(req.ExternalIMAPGmailClientSecret) != "" {
		next.ExternalIMAPGmailClientSecret = strings.TrimSpace(req.ExternalIMAPGmailClientSecret)
	}
	next.ExternalIMAPOutlookClientID = strings.TrimSpace(req.ExternalIMAPOutlookClientID)
	if strings.TrimSpace(req.ExternalIMAPOutlookClientSecret) != "" {
		next.ExternalIMAPOutlookClientSecret = strings.TrimSpace(req.ExternalIMAPOutlookClientSecret)
	}
	// 翻译：引擎只有内置免费接口和 AI（OpenAI 兼容）两种。切到 AI 却没填
	// 密钥/模型时直接拒绝——不然会静默退回内置引擎，管理员以为在用自己的模型。
	next.MailTranslateEnabled = req.MailTranslateEnabled
	next.MailTranslateAuto = req.MailTranslateAuto
	next.TelegramTranslateEnabled = req.TelegramTranslateEnabled
	next.TranslateProvider = normalizeTranslateProvider(req.TranslateProvider)
	next.TranslateAIBaseURL = strings.TrimSpace(req.TranslateAIBaseURL)
	if strings.TrimSpace(req.TranslateAIKey) != "" {
		next.TranslateAIKey = strings.TrimSpace(req.TranslateAIKey)
	}
	next.TranslateAIModel = strings.TrimSpace(req.TranslateAIModel)
	next.TranslateAIPrompt = strings.TrimSpace(req.TranslateAIPrompt)
	next.TranslateAIThinking = normalizeTranslateAIThinking(req.TranslateAIThinking)
	next.TelegramMiniAppEnabled = req.TelegramMiniAppEnabled
	next.TelegramSummaryEnabled = req.TelegramSummaryEnabled
	next.SummaryAIBaseURL = strings.TrimSpace(req.SummaryAIBaseURL)
	if strings.TrimSpace(req.SummaryAIKey) != "" {
		next.SummaryAIKey = strings.TrimSpace(req.SummaryAIKey)
	}
	next.SummaryAIModel = strings.TrimSpace(req.SummaryAIModel)
	next.SummaryAIThinking = normalizeTranslateAIThinking(req.SummaryAIThinking)
	// 三条实例级边界，只持 admin.settings.update 的委派管理员不能碰：
	//  1) externalImapAllowPrivateHosts 打开后任何用户都能用 IMAP 探内网主机；
	//  2) translateAiBaseUrl / summaryAiBaseUrl 决定把已存的 AI key 作为
	//     Authorization 发到哪，改基址而不换 key 等于把令牌交给对方控制的端点；
	//  3) Linux.do 的 OAuth 应用凭据就是登录身份源，换掉它可以让组 ID 门禁失效。
	currentTranslateBaseURL := strings.TrimSpace(snapshot.TranslateAIBaseURL)
	currentSummaryBaseURL := strings.TrimSpace(snapshot.SummaryAIBaseURL)
	if next.ExternalIMAPAllowPrivateHosts != snapshot.ExternalIMAPAllowPrivateHosts ||
		next.TranslateAIBaseURL != currentTranslateBaseURL ||
		(req.has("translateAiKey") && strings.TrimSpace(req.TranslateAIKey) != "") ||
		next.SummaryAIBaseURL != currentSummaryBaseURL ||
		(req.has("summaryAiKey") && strings.TrimSpace(req.SummaryAIKey) != "") ||
		next.LinuxDoClientID != strings.TrimSpace(snapshot.LinuxDoClientID) ||
		(req.has("linuxDoClientSecret") && strings.TrimSpace(req.LinuxDoClientSecret) != "") {
		actor := currentUser(r)
		if actor == nil || actor.Role != "admin" {
			respondError(w, http.StatusForbidden, "只有超级管理员可以修改外部邮箱私网访问、AI 翻译/摘要端点与 Linux.do 应用凭据")
			return
		}
	}
	// 以下几组字段同样属于实例级安全边界，委派管理员不能改：
	//  1) Turnstile 站点密钥/密钥成对替换后，handlePublicSettings 会公开新的站点
	//     密钥，换成操作者自己的 widget 即可让全站人机验证形同虚设；
	//  2) Linux.do SSO/注册开关打开就是新增登录与注册入口，与上面注册入口同口径；
	//  3) 外部邮箱 OAuth 客户端凭据接收用户授权码，和 translateAiBaseUrl 一样是
	//     凭据出口，换掉即可把授权码导向自己注册的应用；
	//  4) 清空保留前缀再开启自助申请，就能抢注 postmaster@ 这类保留地址。
	// 比较前归一化快照值（trim / 统一前缀格式），避免库里带空格或大小写时，
	// 原样重存被误判成「修改」。
	currentTurnstileSiteKey := strings.TrimSpace(snapshot.TurnstileSiteKey)
	currentReservedPrefixes := strings.Join(parseReservedPrefixes(snapshot.ReservedMailboxPrefixes), ",")
	if strings.TrimSpace(next.TurnstileSiteKey) != currentTurnstileSiteKey ||
		strings.TrimSpace(next.TurnstileSecretKey) != strings.TrimSpace(snapshot.TurnstileSecretKey) ||
		next.LinuxDoSSOEnabled != snapshot.LinuxDoSSOEnabled ||
		next.LinuxDoRegistrationEnabled != snapshot.LinuxDoRegistrationEnabled ||
		strings.TrimSpace(next.ExternalIMAPGmailClientID) != strings.TrimSpace(snapshot.ExternalIMAPGmailClientID) ||
		strings.TrimSpace(next.ExternalIMAPGmailClientSecret) != strings.TrimSpace(snapshot.ExternalIMAPGmailClientSecret) ||
		strings.TrimSpace(next.ExternalIMAPOutlookClientID) != strings.TrimSpace(snapshot.ExternalIMAPOutlookClientID) ||
		strings.TrimSpace(next.ExternalIMAPOutlookClientSecret) != strings.TrimSpace(snapshot.ExternalIMAPOutlookClientSecret) ||
		next.UserMailboxApplyEnabled != snapshot.UserMailboxApplyEnabled ||
		next.ReservedMailboxPrefixes != currentReservedPrefixes ||
		// clearSecrets 在门禁之后执行，且上面的门禁只看明文字段：不清点 ClearSecrets
		// 就能用 {"clearSecrets":["translateAiKey"]} 绕过门禁把凭据清空。
		touchesProtectedSettingSecrets(req.ClearSecrets) {
		actor := currentUser(r)
		if actor == nil || actor.Role != "admin" {
			respondError(w, http.StatusForbidden, "只有超级管理员可以修改 Turnstile、Linux.do 登录注册开关、外部邮箱 OAuth 凭据与邮箱自助申请策略，或清除相关密钥")
			return
		}
	}
	if next.TranslateProvider == translateProviderAI && (strings.TrimSpace(next.TranslateAIKey) == "" || next.TranslateAIModel == "") {
		badRequest(w, errors.New("AI 翻译需要 API Key 和模型名；只想用内置引擎请把引擎切回「内置免费接口」"))
		return
	}
	if next.TelegramSummaryEnabled && (strings.TrimSpace(next.SummaryAIKey) == "" || next.SummaryAIModel == "") {
		badRequest(w, errors.New("AI 摘要需要单独的 API Key 和模型名；不启用请关闭摘要开关"))
		return
	}
	clearedSecrets, err := applySettingSecretClears(&next, req.ClearSecrets)
	if err != nil {
		badRequest(w, err)
		return
	}
	// 清除后要重新校验依赖关系：Turnstile/Linux.do 的密钥在启用状态下被删掉，
	// 登录页会当场验证失败，而错误只会在用户登录时才暴露。
	if next.TurnstileEnabled && strings.TrimSpace(next.TurnstileSecretKey) == "" {
		badRequest(w, errors.New("Turnstile 已启用，不能清除密钥；请先关闭 Turnstile"))
		return
	}
	if (next.LinuxDoSSOEnabled || next.LinuxDoRegistrationEnabled) && strings.TrimSpace(next.LinuxDoClientSecret) == "" {
		badRequest(w, errors.New("Linux.do 登录或注册已启用，不能清除 Client Secret；请先关闭相关开关"))
		return
	}
	if next.SMTPUsername != "" && strings.TrimSpace(next.SMTPPassword) == "" &&
		!strings.EqualFold(next.SMTPHost, "localhost") && next.SMTPHost != "127.0.0.1" && next.SMTPHost != "::1" {
		badRequest(w, errors.New("中继用户名已设置，清空密码会导致发信认证失败；请同时清空中继用户名"))
		return
	}
	// 清除后再校验一次：同一次请求里既把引擎切到 AI、又清掉 AI key 时，
	// 前面的校验看到的是清除前的 key，运行时会静默退回内置引擎。
	if next.TranslateProvider == translateProviderAI && (strings.TrimSpace(next.TranslateAIKey) == "" || next.TranslateAIModel == "") {
		badRequest(w, errors.New("AI 翻译需要 API Key 和模型名；只想用内置引擎请把引擎切回「内置免费接口」"))
		return
	}
	if next.TelegramSummaryEnabled && (strings.TrimSpace(next.SummaryAIKey) == "" || next.SummaryAIModel == "") {
		badRequest(w, errors.New("AI 摘要已启用，不能清除密钥或模型名；请先关闭摘要开关"))
		return
	}
	if next.ExternalIMAPEnabled && strings.TrimSpace(next.ExternalIMAPSecretKey) == "" {
		badRequest(w, errors.New("外部 IMAP 加密密钥未设置"))
		return
	}
	// 换密钥不会自动重加密已存的口令/OAuth token：直接保存会让所有外部账号
	// 立刻解不开，且原密钥一丢就永久无法恢复。有账号时只允许沿用原密钥。
	if next.ExternalIMAPSecretKey != snapshot.ExternalIMAPSecretKey {
		var existing int
		if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM external_imap_accounts`).Scan(&existing); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to check external accounts")
			return
		}
		if existing > 0 {
			badRequest(w, errors.New("已有外部邮箱账号，不能更换加密密钥；请先删除这些账号"))
			return
		}
	}

	// The request may have waited for another save or spent time validating
	// settings. Recheck the session, role and grant before writing anything.
	tx, _, session := a.beginAdminSessionWriteWithSession(w, r, PermissionSettingsUpdate)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if err := a.writeSystemSettings(r.Context(), tx, next); err != nil {
		a.log.Error("failed to save system settings", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}
	if !session.expiresAt.After(a.now()) {
		respondExpiredSession(w)
		return
	}
	if err := tx.Commit(); err != nil {
		a.log.Error("failed to commit system settings", "error", err)
		respondError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}
	a.setConfig(next)
	a.auditSettingsUpdate(r, snapshot, next)
	if normalizeHostname(next.PublicHostname) != currentPublicHostname {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
		a.applyTLSCertificate(ctx)
		cancel()
	}
	if next.TelegramMiniAppEnabled != snapshot.TelegramMiniAppEnabled {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		a.syncTelegramMenuButtons(ctx)
		cancel()
	}
	if len(clearedSecrets) > 0 {
		actorID := ""
		if actor := currentUser(r); actor != nil {
			actorID = actor.ID
		}
		a.log.Info("cleared stored setting secrets", "keys", strings.Join(clearedSecrets, ","), "actor_id", actorID)
	}
	respondJSON(w, http.StatusOK, a.systemSettingsSnapshot())
}

// validateMaildirRoot 在保存设置前确认目标目录可用：存在、是目录、可写。
func validateMaildirRoot(root string) error {
	info, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf("maildirRoot 不可用（%s）：请先创建该目录", root)
	}
	if !info.IsDir() {
		return fmt.Errorf("maildirRoot 必须是目录：%s", root)
	}
	if err := checkDirectoryWritable(root); err != nil {
		return fmt.Errorf("maildirRoot 不可写：%s", root)
	}
	return nil
}

// maildirRootMatchesDeliveryTree 确认新目录确实是邮件实际落盘的根：至少能找到
// 一台现有邮箱的 <domain>/<localpart>/Maildir。只验「存在且可写」不够——
// /tmp、/data 这类目录都能过，但 Postfix 仍往旧根投，API 改扫新目录，
// 结果是所有新邮件都不入库，而健康检查照样全绿。
// 返回 (是否命中, 检查了多少台邮箱, 错误)；没有邮箱时 checked=0，调用方放行；
// 查询或 Scan 出错时必须拒绝保存，不能当成「没校验」放行。
func (a *App) maildirRootMatchesDeliveryTree(ctx context.Context, root string) (bool, int, error) {
	// 采样必须有确定顺序：没有 ORDER BY 时探测哪 500 台邮箱由 SQLite 决定，
	// 大实例上同一目录可能这次通过、下次报错。按 address 排序走唯一索引。
	rows, err := a.db.QueryContext(ctx, `SELECT local_part, address FROM mailboxes ORDER BY address LIMIT 500`)
	if err != nil {
		return false, 0, err
	}
	defer rows.Close()
	checked := 0
	for rows.Next() {
		var localPart, address string
		if err := rows.Scan(&localPart, &address); err != nil {
			return false, checked, err
		}
		domain := ""
		if parts := strings.SplitN(address, "@", 2); len(parts) == 2 {
			domain = parts[1]
		}
		if domain == "" || localPart == "" {
			continue
		}
		checked++
		if info, err := os.Stat(filepath.Join(root, domain, localPart, "Maildir")); err == nil && info.IsDir() {
			return true, checked, nil
		}
	}
	return false, checked, rows.Err()
}

func (a *App) handleTestSMTP(w http.ResponseWriter, r *http.Request) {
	var req smtpTestRequest
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	cfg := *a.config()
	if req.hasOverrides() {
		// 覆盖发信参数等于让服务端向任意主机发信，只允许超管这么做。
		if actor := currentUser(r); actor == nil || actor.Role != "admin" {
			respondError(w, http.StatusForbidden, "只有超级管理员可以测试未保存的 SMTP 配置")
			return
		}
		if req.SMTPHost != nil {
			cfg.SMTPHost = strings.TrimSpace(*req.SMTPHost)
		}
		if req.SMTPPort != nil {
			cfg.SMTPPort = strings.TrimSpace(*req.SMTPPort)
		}
		if req.SMTPUsername != nil {
			cfg.SMTPUsername = strings.TrimSpace(*req.SMTPUsername)
		}
		if req.SMTPPassword != nil && *req.SMTPPassword != "" {
			cfg.SMTPPassword = *req.SMTPPassword
		}
		if req.SMTPRequireTLS != nil {
			cfg.SMTPRequireTLS = *req.SMTPRequireTLS
		}
	}
	if strings.TrimSpace(cfg.SMTPHost) == "" {
		badRequest(w, errors.New("SMTP 主机未设置"))
		return
	}
	if strings.TrimSpace(cfg.SMTPPort) == "" {
		cfg.SMTPPort = "25"
	}
	port, err := strconv.Atoi(cfg.SMTPPort)
	if err != nil || port < 1 || port > 65535 {
		badRequest(w, errors.New("SMTP 端口必须在 1 到 65535 之间"))
		return
	}
	cfg.SMTPPort = strconv.Itoa(port)
	to := normalizeEmail(req.To)
	if to == "" || !strings.Contains(to, "@") {
		badRequest(w, errors.New("收件邮箱无效"))
		return
	}
	from := cfg.AdminEmail
	if user := currentUser(r); user != nil && strings.Contains(user.Email, "@") {
		from = user.Email
	}
	if strings.TrimSpace(from) == "" || !strings.Contains(from, "@") {
		badRequest(w, errors.New("发件邮箱无效"))
		return
	}
	domain := cfg.PublicHostname
	if parts := strings.SplitN(from, "@", 2); len(parts) == 2 && parts[1] != "" {
		domain = parts[1]
	}
	if domain == "" {
		domain = "blue-mail.local"
	}
	now := a.now().UTC()
	subject := "BlueMail Email SMTP 测试"
	bodyText := "这是一封 SMTP 测试邮件。"
	bodyHTML := smtpTestIntro + noticeEnd
	if tpl, err := a.mailTemplate(r.Context(), smtpTestTemplateKey); err == nil {
		rendered := renderMailTemplate(tpl, templateRenderData{
			To:             to,
			From:           from,
			PublicHostname: cfg.PublicHostname,
			PublicBaseURL:  cfg.PublicBaseURL,
			Time:           now,
		})
		subject, bodyText, bodyHTML = rendered.Subject, rendered.Text, rendered.HTML
	}
	mimeBytes, err := BuildMIME(MIMEMessage{
		From:      from,
		To:        []string{to},
		Subject:   subject,
		Text:      bodyText,
		HTML:      bodyHTML,
		MessageID: "<" + newID("msg") + "@" + domain + ">",
		Date:      now,
	})
	if err != nil {
		badRequest(w, err)
		return
	}
	if _, err := sendSMTPWithConfig(cfg, from, []string{to}, mimeBytes); err != nil {
		// r05 BUG-002：底层错误带内网地址/端口状态，只写日志，响应给固定文案。
		a.log.Warn("smtp test failed", "host", cfg.SMTPHost, "port", cfg.SMTPPort, "error", err)
		respondError(w, http.StatusBadGateway, smtpTestErrorMessage(err))
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) systemSettingsSnapshot() SystemSettings {
	// 同一个响应只能来自同一份快照：逐字段调用 a.config() 时并发的 setConfig
	// 会让响应里一半字段来自旧配置、一半来自新配置。
	snap := *a.config()
	return SystemSettings{
		PublicHostname:                      snap.PublicHostname,
		PublicBaseURL:                       snap.PublicBaseURL,
		SiteTitle:                           snap.SiteTitle,
		DefaultTheme:                        snap.DefaultTheme,
		AvailableThemes:                     strings.Split(snap.AvailableThemes, ","),
		SMTPHost:                            snap.SMTPHost,
		SMTPPort:                            snap.SMTPPort,
		SMTPUsername:                        snap.SMTPUsername,
		SMTPPasswordSet:                     strings.TrimSpace(snap.SMTPPassword) != "",
		SMTPPasswordHint:                    maskSettingSecret(snap.SMTPPassword),
		SMTPRequireTLS:                      snap.SMTPRequireTLS,
		MaildirRoot:                         snap.MaildirRoot,
		MaildirScanSeconds:                  snap.MaildirScanSeconds,
		SessionTTLHours:                     sessionTTLHours(snap.SessionTTLHours),
		AllowInsecureHTTP:                   snap.AllowInsecureHTTP,
		OpenRegistration:                    snap.OpenRegistration,
		InviteRegistrationEnabled:           snap.InviteRegistrationEnabled,
		TwoFactorEnabled:                    snap.TwoFactorEnabled,
		TurnstileEnabled:                    snap.TurnstileEnabled,
		TurnstileSiteKey:                    snap.TurnstileSiteKey,
		TurnstileSecretSet:                  strings.TrimSpace(snap.TurnstileSecretKey) != "",
		TurnstileSecretHint:                 maskSettingSecret(snap.TurnstileSecretKey),
		LinuxDoSSOEnabled:                   snap.LinuxDoSSOEnabled,
		LinuxDoRegistrationEnabled:          snap.LinuxDoRegistrationEnabled,
		LinuxDoClientID:                     snap.LinuxDoClientID,
		LinuxDoClientSecretSet:              strings.TrimSpace(snap.LinuxDoClientSecret) != "",
		LinuxDoClientSecretHint:             maskSettingSecret(snap.LinuxDoClientSecret),
		LinuxDoCallbackURL:                  linuxDoCallbackURLForConfig(snap),
		LinuxDoRegistrationGroupIDs:         cleanIDList(strings.Split(snap.LinuxDoRegistrationGroupIDs, ",")),
		CatchAllEnabled:                     snap.CatchAllEnabled,
		MailAutoRefresh:                     snap.MailAutoRefresh,
		MailRefreshSeconds:                  snap.MailRefreshSeconds,
		UserMailboxApplyEnabled:             snap.UserMailboxApplyEnabled,
		UserMailboxDomainIDs:                cleanIDList(strings.Split(snap.UserMailboxDomainIDs, ",")),
		ReservedMailboxPrefixes:             strings.Join(parseReservedPrefixes(snap.ReservedMailboxPrefixes), "\n"),
		ExternalIMAPEnabled:                 snap.ExternalIMAPEnabled,
		ExternalIMAPSecretSet:               strings.TrimSpace(snap.ExternalIMAPSecretKey) != "",
		ExternalIMAPSecretHint:              maskSettingSecret(snap.ExternalIMAPSecretKey),
		ExternalIMAPSyncSeconds:             snap.ExternalIMAPSyncSeconds,
		ExternalIMAPAllowPrivateHosts:       snap.ExternalIMAPAllowPrivateHosts,
		ExternalIMAPGmailClientID:           snap.ExternalIMAPGmailClientID,
		ExternalIMAPGmailClientSecretSet:    strings.TrimSpace(snap.ExternalIMAPGmailClientSecret) != "",
		ExternalIMAPGmailClientSecretHint:   maskSettingSecret(snap.ExternalIMAPGmailClientSecret),
		ExternalIMAPOutlookClientID:         snap.ExternalIMAPOutlookClientID,
		ExternalIMAPOutlookClientSecretSet:  strings.TrimSpace(snap.ExternalIMAPOutlookClientSecret) != "",
		ExternalIMAPOutlookClientSecretHint: maskSettingSecret(snap.ExternalIMAPOutlookClientSecret),
		MailTranslateEnabled:                snap.MailTranslateEnabled,
		MailTranslateAuto:                   snap.MailTranslateAuto,
		TelegramTranslateEnabled:            snap.TelegramTranslateEnabled,
		TranslateProvider:                   normalizeTranslateProvider(snap.TranslateProvider),
		TranslateAIBaseURL:                  snap.TranslateAIBaseURL,
		TranslateAIKeySet:                   strings.TrimSpace(snap.TranslateAIKey) != "",
		TranslateAIKeyHint:                  maskSettingSecret(snap.TranslateAIKey),
		TranslateAIModel:                    snap.TranslateAIModel,
		TranslateAIPrompt:                   snap.TranslateAIPrompt,
		TranslateAIThinking:                 normalizeTranslateAIThinking(snap.TranslateAIThinking),
		TelegramMiniAppEnabled:              snap.TelegramMiniAppEnabled,
		TelegramSummaryEnabled:              snap.TelegramSummaryEnabled,
		SummaryAIBaseURL:                    snap.SummaryAIBaseURL,
		SummaryAIKeySet:                     strings.TrimSpace(snap.SummaryAIKey) != "",
		SummaryAIKeyHint:                    maskSettingSecret(snap.SummaryAIKey),
		SummaryAIModel:                      snap.SummaryAIModel,
		SummaryAIThinking:                   normalizeTranslateAIThinking(snap.SummaryAIThinking),
	}
}

// Use the save mapping as the key list. system_settings also holds large
// encrypted backup jobs, discovery pages and unrelated per-user records.
var persistedSystemSettingKeys = slices.Sorted(maps.Keys(systemSettingValues(Config{}, func(string) string { return "" })))

func (a *App) readSettingValues(ctx context.Context, keys []string) (map[string]string, error) {
	return a.readSettingValuesWith(ctx, a.db, keys, false)
}

func (a *App) readSettingValuesWith(ctx context.Context, db dbRowsQueryer, keys []string, forUpdate bool) (map[string]string, error) {
	column := keyColumnSQL(a.config().DBDriver)
	args := make([]any, len(keys))
	for i, key := range keys {
		args[i] = key
	}
	params := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
	query := "SELECT " + column + ",value FROM system_settings WHERE " + column + " IN (" + params + ")"
	if forUpdate {
		query += a.permissionGroupWriteLock()
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make(map[string]string, len(keys))
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		values[key] = value
	}
	return values, rows.Err()
}

func (a *App) loadPersistedSystemSettings(ctx context.Context) error {
	values, err := a.readSettingValues(ctx, persistedSystemSettingKeys)
	if err != nil {
		return err
	}
	cfg := *a.config()
	cfg.loadThemes(values)
	for key, value := range values {
		switch key {
		case "publicHostname":
			cfg.PublicHostname = value
		case "publicBaseUrl":
			cfg.PublicBaseURL = value
		case "siteTitle":
			cfg.SiteTitle = value
		case "smtpHost":
			cfg.SMTPHost = value
		case "smtpPort":
			cfg.SMTPPort = value
		case "smtpUsername":
			cfg.SMTPUsername = value
		case "smtpPassword":
			cfg.SMTPPassword = a.openSettingSecret(value)
		case "smtpRequireTls":
			cfg.SMTPRequireTLS = value == "true"
		case "maildirRoot":
			cfg.MaildirRoot = value
		case "maildirScanSeconds":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				cfg.MaildirScanSeconds = n
			}
		case "sessionTtlHours":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				cfg.SessionTTLHours = n
			}
		case "allowInsecureHttp":
			cfg.AllowInsecureHTTP = value == "true"
		case "openRegistration":
			cfg.OpenRegistration = value == "true"
		case "inviteRegistrationEnabled":
			cfg.InviteRegistrationEnabled = value == "true"
		case "twoFactorEnabled":
			cfg.TwoFactorEnabled = value == "true"
		case "turnstileEnabled":
			cfg.TurnstileEnabled = value == "true"
		case "turnstileSiteKey":
			cfg.TurnstileSiteKey = value
		case "turnstileSecretKey":
			cfg.TurnstileSecretKey = a.openSettingSecret(value)
		case "linuxDoSSOEnabled":
			cfg.LinuxDoSSOEnabled = value == "true"
		case "linuxDoRegistrationEnabled":
			cfg.LinuxDoRegistrationEnabled = value == "true"
		case "linuxDoRegistrationGroupIds":
			cfg.LinuxDoRegistrationGroupIDs = value
		case "linuxDoClientId":
			cfg.LinuxDoClientID = value
		case "linuxDoClientSecret":
			cfg.LinuxDoClientSecret = a.openSettingSecret(value)
		case "catchAllEnabled":
			cfg.CatchAllEnabled = value == "true"
		case "mailAutoRefresh":
			cfg.MailAutoRefresh = value == "true"
		case "mailRefreshSeconds":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				cfg.MailRefreshSeconds = n
			}
		case "userMailboxApplyEnabled":
			cfg.UserMailboxApplyEnabled = value == "true"
		case "userMailboxDomainIds":
			cfg.UserMailboxDomainIDs = value
		case "reservedMailboxPrefixes":
			cfg.ReservedMailboxPrefixes = value
		case "externalImapEnabled":
			cfg.ExternalIMAPEnabled = value == "true"
		case "externalImapSecretKey":
			cfg.ExternalIMAPSecretKey = a.openSettingSecret(value)
		case "externalImapSyncSeconds":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				cfg.ExternalIMAPSyncSeconds = n
			}
		case "externalImapAllowPrivateHosts":
			cfg.ExternalIMAPAllowPrivateHosts = value == "true"
		case "externalImapGmailClientId":
			cfg.ExternalIMAPGmailClientID = value
		case "externalImapGmailClientSecret":
			cfg.ExternalIMAPGmailClientSecret = a.openSettingSecret(value)
		case "externalImapOutlookClientId":
			cfg.ExternalIMAPOutlookClientID = value
		case "externalImapOutlookClientSecret":
			cfg.ExternalIMAPOutlookClientSecret = a.openSettingSecret(value)
		case "mailTranslateEnabled":
			cfg.MailTranslateEnabled = value == "true"
		case "mailTranslateAuto":
			cfg.MailTranslateAuto = value == "true"
		case "telegramTranslateEnabled":
			cfg.TelegramTranslateEnabled = value == "true"
		case "translateProvider":
			cfg.TranslateProvider = normalizeTranslateProvider(value)
		case "translateAiBaseUrl":
			cfg.TranslateAIBaseURL = value
		case "translateAiKey":
			cfg.TranslateAIKey = a.openSettingSecret(value)
		case "translateAiModel":
			cfg.TranslateAIModel = value
		case "translateAiPrompt":
			cfg.TranslateAIPrompt = value
		case "translateAiThinking":
			cfg.TranslateAIThinking = normalizeTranslateAIThinking(value)
		case "telegramMiniAppEnabled":
			cfg.TelegramMiniAppEnabled = value == "true"
		case "telegramSummaryEnabled":
			cfg.TelegramSummaryEnabled = value == "true"
		case "summaryAiBaseUrl":
			cfg.SummaryAIBaseURL = value
		case "summaryAiKey":
			cfg.SummaryAIKey = a.openSettingSecret(value)
		case "summaryAiModel":
			cfg.SummaryAIModel = value
		case "summaryAiThinking":
			cfg.SummaryAIThinking = normalizeTranslateAIThinking(value)
		}
	}
	normalizeSettingsIntervals(&cfg)
	cfg.SessionTTLHours = sessionTTLHours(cfg.SessionTTLHours)
	a.setConfig(cfg)
	return nil
}

// maskSettingSecret 给已保存的密钥留一个可辨认的指纹：前 4 位 + ****** + 后 4 位。
// 只用于回显「已配置的是哪把 key」，明文永远不出后端。
func maskSettingSecret(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= 8 {
		return strings.Repeat("*", len(runes))
	}
	return string(runes[:4]) + "******" + string(runes[len(runes)-4:])
}

// sealSettingSecret 加密设置密钥。决策3 fail-closed：加密失败返回错误，绝不回退成明文。
// 未配置 BLUE_MAIL_NOTIFICATION_SECRET_KEY 时原样返回：此时能走到这里的明文只可能是
// 未改动的历史值（新提交的明文已在 handleUpdateSystemSettings 入口被 400 拒绝）。
func (a *App) sealSettingSecret(value string) (string, error) {
	if strings.TrimSpace(value) == "" || strings.HasPrefix(value, "enc:v1:") {
		return value, nil
	}
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		return value, nil
	}
	sealed, err := a.encryptNotificationSecret(value)
	if err != nil {
		return "", fmt.Errorf("加密敏感设置失败，拒绝保存: %w", err)
	}
	return "enc:v1:" + sealed, nil
}

func (a *App) openSettingSecret(value string) string {
	if !strings.HasPrefix(value, "enc:v1:") {
		return value
	}
	plain, err := a.decryptNotificationSecret(strings.TrimPrefix(value, "enc:v1:"))
	if err != nil {
		// 返回原密文而不是空串：空串会在下一次保存时覆盖掉唯一可恢复的密文。
		a.log.Error("failed to decrypt setting secret; preserving ciphertext", "error", err)
		return value
	}
	return plain
}

// sealPersistedSettingSecrets 把历史明文密钥原地加密；否则升级后只有再次保存
// 设置才会加密，备份/数据库泄露仍然能看到 SMTP 口令和 IMAP 根密钥。
var settingSecretKeys = []string{"smtpPassword", "turnstileSecretKey", "linuxDoClientSecret", "externalImapSecretKey", "externalImapGmailClientSecret", "externalImapOutlookClientSecret", "translateAiKey", "summaryAiKey"}

func (a *App) sealPersistedSettingSecrets(ctx context.Context) error {
	// Include certificates saved by older ACME installations without a key.
	keys := append(slices.Clone(settingSecretKeys), certKeyACMEToken, certKeyPrivateKey, certKeyACMEAccount)
	values, err := a.readSettingValues(ctx, keys)
	if err != nil {
		return err
	}
	column := keyColumnSQL(a.config().DBDriver)
	for _, key := range keys {
		value, ok := values[key]
		if !ok {
			continue
		}
		sealed, sealErr := a.sealSettingSecret(value)
		if sealErr != nil {
			a.log.Warn("failed to encrypt persisted setting secret; leaving it unchanged", "key", key, "error", sealErr)
			continue
		}
		if sealed == value {
			if strings.TrimSpace(value) != "" && !strings.HasPrefix(value, "enc:v1:") {
				a.log.Warn("setting secret stored in plaintext; configure BLUE_MAIL_NOTIFICATION_SECRET_KEY to encrypt it", "key", key)
			}
			continue
		}
		if _, err := a.db.ExecContext(ctx, `UPDATE system_settings SET value=?,updated_at=? WHERE `+column+`=? AND value=?`, sealed, a.now().UTC().Format(time.RFC3339Nano), key, value); err != nil {
			return err
		}
	}
	return nil
}

// protectedSettingSecrets 是只能由超级管理员改写或清除的密钥字段。清空与覆盖
// 同等敏感：clearSecrets 不经过普通字段的门禁，必须单独拦截，否则委派管理员
// 可以用 clearSecrets 把别人有权保存但自己无权覆盖的凭据删掉。
var protectedSettingSecrets = map[string]bool{
	"smtpPassword":                    true,
	"turnstileSecretKey":              true,
	"linuxDoClientSecret":             true,
	"externalImapGmailClientSecret":   true,
	"externalImapOutlookClientSecret": true,
	"translateAiKey":                  true,
	"summaryAiKey":                    true,
}

func touchesProtectedSettingSecrets(names []string) bool {
	for _, raw := range names {
		if protectedSettingSecrets[strings.TrimSpace(raw)] {
			return true
		}
	}
	return false
}

// settingSecretClearers 是 clearSecrets 允许的字段集合：只列真正存密钥的键，
// 未知字段报错而不是静默忽略，避免前端拼错名字后以为已经清掉。
var settingSecretClearers = map[string]func(*Config){
	"smtpPassword":                    func(cfg *Config) { cfg.SMTPPassword = "" },
	"turnstileSecretKey":              func(cfg *Config) { cfg.TurnstileSecretKey = "" },
	"linuxDoClientSecret":             func(cfg *Config) { cfg.LinuxDoClientSecret = "" },
	"externalImapSecretKey":           func(cfg *Config) { cfg.ExternalIMAPSecretKey = "" },
	"externalImapGmailClientSecret":   func(cfg *Config) { cfg.ExternalIMAPGmailClientSecret = "" },
	"externalImapOutlookClientSecret": func(cfg *Config) { cfg.ExternalIMAPOutlookClientSecret = "" },
	"translateAiKey":                  func(cfg *Config) { cfg.TranslateAIKey = "" },
	"summaryAiKey":                    func(cfg *Config) { cfg.SummaryAIKey = "" },
}

func applySettingSecretClears(cfg *Config, names []string) ([]string, error) {
	seen := make(map[string]bool, len(names))
	cleared := make([]string, 0, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		clear, ok := settingSecretClearers[name]
		if !ok {
			return nil, fmt.Errorf("未知的密钥字段：%s", name)
		}
		clear(cfg)
		cleared = append(cleared, name)
	}
	return cleared, nil
}

func systemSettingValues(cfg Config, seal func(string) string) map[string]string {
	return map[string]string{
		"publicHostname":                  cfg.PublicHostname,
		"publicBaseUrl":                   cfg.PublicBaseURL,
		"siteTitle":                       cfg.SiteTitle,
		"availableThemes":                 cfg.AvailableThemes,
		"defaultTheme":                    cfg.DefaultTheme,
		"smtpHost":                        cfg.SMTPHost,
		"smtpPort":                        cfg.SMTPPort,
		"smtpUsername":                    cfg.SMTPUsername,
		"smtpPassword":                    seal(cfg.SMTPPassword),
		"smtpRequireTls":                  strconv.FormatBool(cfg.SMTPRequireTLS),
		"maildirRoot":                     cfg.MaildirRoot,
		"maildirScanSeconds":              strconv.Itoa(cfg.MaildirScanSeconds),
		"sessionTtlHours":                 strconv.Itoa(cfg.SessionTTLHours),
		"allowInsecureHttp":               strconv.FormatBool(cfg.AllowInsecureHTTP),
		"openRegistration":                strconv.FormatBool(cfg.OpenRegistration),
		"inviteRegistrationEnabled":       strconv.FormatBool(cfg.InviteRegistrationEnabled),
		"twoFactorEnabled":                strconv.FormatBool(cfg.TwoFactorEnabled),
		"turnstileEnabled":                strconv.FormatBool(cfg.TurnstileEnabled),
		"turnstileSiteKey":                cfg.TurnstileSiteKey,
		"turnstileSecretKey":              seal(cfg.TurnstileSecretKey),
		"linuxDoSSOEnabled":               strconv.FormatBool(cfg.LinuxDoSSOEnabled),
		"linuxDoRegistrationEnabled":      strconv.FormatBool(cfg.LinuxDoRegistrationEnabled),
		"linuxDoRegistrationGroupIds":     strings.Join(cleanIDList(strings.Split(cfg.LinuxDoRegistrationGroupIDs, ",")), ","),
		"linuxDoClientId":                 cfg.LinuxDoClientID,
		"linuxDoClientSecret":             seal(cfg.LinuxDoClientSecret),
		"catchAllEnabled":                 strconv.FormatBool(cfg.CatchAllEnabled),
		"mailAutoRefresh":                 strconv.FormatBool(cfg.MailAutoRefresh),
		"mailRefreshSeconds":              strconv.Itoa(cfg.MailRefreshSeconds),
		"userMailboxApplyEnabled":         strconv.FormatBool(cfg.UserMailboxApplyEnabled),
		"userMailboxDomainIds":            strings.Join(cleanIDList(strings.Split(cfg.UserMailboxDomainIDs, ",")), ","),
		"reservedMailboxPrefixes":         strings.Join(parseReservedPrefixes(cfg.ReservedMailboxPrefixes), ","),
		"externalImapEnabled":             strconv.FormatBool(cfg.ExternalIMAPEnabled),
		"externalImapSecretKey":           seal(cfg.ExternalIMAPSecretKey),
		"externalImapSyncSeconds":         strconv.Itoa(cfg.ExternalIMAPSyncSeconds),
		"externalImapAllowPrivateHosts":   strconv.FormatBool(cfg.ExternalIMAPAllowPrivateHosts),
		"externalImapGmailClientId":       cfg.ExternalIMAPGmailClientID,
		"externalImapGmailClientSecret":   seal(cfg.ExternalIMAPGmailClientSecret),
		"externalImapOutlookClientId":     cfg.ExternalIMAPOutlookClientID,
		"externalImapOutlookClientSecret": seal(cfg.ExternalIMAPOutlookClientSecret),
		"mailTranslateEnabled":            strconv.FormatBool(cfg.MailTranslateEnabled),
		"mailTranslateAuto":               strconv.FormatBool(cfg.MailTranslateAuto),
		"telegramTranslateEnabled":        strconv.FormatBool(cfg.TelegramTranslateEnabled),
		"translateProvider":               normalizeTranslateProvider(cfg.TranslateProvider),
		"translateAiBaseUrl":              cfg.TranslateAIBaseURL,
		"translateAiKey":                  seal(cfg.TranslateAIKey),
		"translateAiModel":                cfg.TranslateAIModel,
		"translateAiPrompt":               cfg.TranslateAIPrompt,
		"translateAiThinking":             normalizeTranslateAIThinking(cfg.TranslateAIThinking),
		"telegramMiniAppEnabled":          strconv.FormatBool(cfg.TelegramMiniAppEnabled),
		"telegramSummaryEnabled":          strconv.FormatBool(cfg.TelegramSummaryEnabled),
		"summaryAiBaseUrl":                cfg.SummaryAIBaseURL,
		"summaryAiKey":                    seal(cfg.SummaryAIKey),
		"summaryAiModel":                  cfg.SummaryAIModel,
		"summaryAiThinking":               normalizeTranslateAIThinking(cfg.SummaryAIThinking),
	}
}

func (a *App) saveSystemSettings(ctx context.Context, cfg Config) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := a.writeSystemSettings(ctx, tx, cfg); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) writeSystemSettings(ctx context.Context, tx *sql.Tx, cfg Config) error {
	var sealErr error
	seal := func(v string) string {
		sealed, err := a.sealSettingSecret(v)
		if err != nil && sealErr == nil {
			sealErr = err
		}
		return sealed
	}
	values := systemSettingValues(cfg, seal)
	if sealErr != nil {
		return sealErr
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	driver := a.config().DBDriver
	column := keyColumnSQL(driver)
	// Fixed key order and a single atomic statement for the entire snapshot.
	args := make([]any, 0, 3*len(values))
	for _, key := range persistedSystemSettingKeys {
		args = append(args, key, values[key], now)
	}
	tuples := strings.TrimSuffix(strings.Repeat("(?,?,?),", len(persistedSystemSettingKeys)), ",")
	query := upsertSQL(driver, "INSERT INTO system_settings("+column+",value,updated_at) VALUES"+tuples, "("+column+")",
		"value=excluded.value,updated_at=excluded.updated_at", "value=VALUES(value),updated_at=VALUES(updated_at)")
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	// A skipped upsert must not publish a partially persisted snapshot.
	// MySQL counts changed duplicates twice and unchanged ones as zero.
	if driver == databaseDriverMySQL {
		stored, err := a.readSettingValuesWith(ctx, tx, persistedSystemSettingKeys, false)
		if err != nil {
			return err
		}
		if !maps.Equal(stored, values) {
			return errors.New("incomplete system settings update")
		}
	} else if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != int64(len(persistedSystemSettingKeys)) {
		return fmt.Errorf("incomplete system settings update: wrote %d of %d rows", n, len(persistedSystemSettingKeys))
	}
	return nil
}

func cleanIDList(items []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func parseReservedPrefixes(value string) []string {
	value = strings.NewReplacer("\r", "\n", ",", "\n", ";", "\n", "，", "\n", "；", "\n").Replace(value)
	seen := map[string]bool{}
	out := []string{}
	for _, item := range strings.Split(value, "\n") {
		item = normalizeLocalPart(item)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func normalizeHostname(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.TrimSuffix(value, ".")
	value = strings.TrimPrefix(value, "http://")
	value = strings.TrimPrefix(value, "https://")
	if i := strings.Index(value, "/"); i >= 0 {
		value = value[:i]
	}
	return value
}

// net/url preserves the spelling of ports and hosts. Match the browser's
// serialized Origin before saving or comparing a settings update.
func settingsPublicOrigin(parsed url.URL) (string, error) {
	host := parsed.Hostname()
	invalidHost := errors.New("publicBaseUrl 主机地址无效")
	if host == "" {
		return "", invalidHost
	}
	if strings.HasPrefix(parsed.Host, "[") {
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", invalidHost
		}
		host = "[" + addr.String() + "]"
	} else {
		if strings.ContainsAny(host, "[]:%") {
			return "", invalidHost
		}
		if strings.IndexFunc(host, func(r rune) bool { return r > 127 }) >= 0 {
			ascii, err := idna.Lookup.ToASCII(host)
			if err != nil || ascii == "" {
				return "", invalidHost
			}
			host = ascii
		}
		host = strings.ToLower(host)
	}
	if port := parsed.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return "", errors.New("publicBaseUrl 端口必须在 1 到 65535 之间")
		}
		host += ":" + strconv.FormatUint(n, 10)
	}
	parsed.Host = host
	return publicBaseURLOrigin(&parsed), nil
}

// publicBaseURLOrigin 生成与浏览器 Origin 同形的源地址：不带默认端口。
// 浏览器发出的 Origin 永远省略 443/80，管理员把「访问地址」填成
// https://mail.example.com:443 时若原样落库，CSRF 守卫的逐字比较会让之后所有
// 带 Origin 的写请求（含登录）403，只能改库恢复。非默认端口必须保留。
func publicBaseURLOrigin(parsed *url.URL) string {
	if parsed == nil || strings.TrimSpace(parsed.Host) == "" {
		return ""
	}
	host := parsed.Host
	hostname := parsed.Hostname()
	port := parsed.Port()
	defaultPort := (parsed.Scheme == "https" && port == "443") || (parsed.Scheme == "http" && port == "80")
	if hostname != "" && defaultPort {
		if strings.Contains(hostname, ":") {
			host = "[" + hostname + "]"
		} else {
			host = hostname
		}
	}
	return parsed.Scheme + "://" + host
}

// publicHostnameProblem 拒绝无法用于 EHLO / 出站 Message-ID / DNS 记录名的输入。
// 只挡结构性非法字符（端口冒号、路径、空格、方括号、非 ASCII），下划线与内网
// 名字仍放行，避免把已有本地部署写死。
func publicHostnameProblem(hostname string) string {
	if len(hostname) > 253 {
		return "publicHostname 过长（最多 253 个字符）"
	}
	if ip := net.ParseIP(hostname); ip != nil {
		return ""
	}
	for _, r := range hostname {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
		default:
			return "publicHostname 只能是域名，不能包含端口、路径、空格或其他符号"
		}
	}
	if strings.HasPrefix(hostname, ".") || strings.Contains(hostname, "..") {
		return "publicHostname 的域名标签不能为空"
	}
	return ""
}
