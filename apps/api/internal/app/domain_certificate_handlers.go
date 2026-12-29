package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"blue-mail-api/internal/acmedns"
)

// Domain certificate settings live under /admin ("域名证书"), not in .env. They
// are stored in system_settings with the other instance settings, so they
// survive restarts. A fresh install serves plain HTTP on the host IP, and a
// domain plus certificate can be added later without touching the environment.
const (
	certSourceNone    = "none"
	certSourceManual  = "manual"
	certSourceACMEDNS = "acme_dns"

	certKeySource        = "tlsCertificateSource"
	certKeyChainPEM      = "tlsCertificatePem"
	certKeyPrivateKey    = "tlsPrivateKeyPem"
	certKeyACMEProvider  = "acmeDnsProvider"
	certKeyACMEToken     = "acmeDnsApiToken"
	certKeyACMEChallenge = "acmeChallenge"
	certKeyACMEDomain    = "acmeDomain"
	certKeyACMEEmail     = "acmeEmail"
	certKeyACMEAccount   = "acmeAccountKeyPem"
	certKeyAutoRenew     = "acmeAutoRenew"
	certKeyLastRenewed   = "acmeLastRenewedAt"
	certKeyLastError     = "acmeLastError"

	// certRenewBefore is the window the daily worker renews in.
	certRenewBefore = 30 * 24 * time.Hour
	// certCheckInterval is how often the worker checks the expiry date.
	certCheckInterval = 24 * time.Hour
	// certFilesDirName is the directory under DataDir that nginx reads from.
	certFilesDirName = "tls"
	certLastErrorMax = 500
)

type domainCertificateUpdate struct {
	AccessURL      string `json:"accessUrl"`
	PublicHostname string `json:"publicHostname"`
	Source         string `json:"source"`
	CertificatePEM string `json:"certificatePem"`
	PrivateKeyPEM  string `json:"privateKeyPem"`
	DNSProvider    string `json:"dnsProvider"`
	DNSAPIToken    string `json:"dnsApiToken"`
	Challenge      string `json:"challenge"`
	Domain         string `json:"domain"`
	ACMEEmail      string `json:"acmeEmail"`
	AutoRenew      *bool  `json:"autoRenew"`
}

type domainCertificateView struct {
	AccessURL           string                 `json:"accessUrl"`
	PublicHostname      string                 `json:"publicHostname"`
	Source              string                 `json:"source"`
	Certificate         *domainCertificateInfo `json:"certificate"`
	ACME                domainCertificateACME  `json:"acme"`
	SecretKeyConfigured bool                   `json:"secretKeyConfigured"`
	ManagedFileState    string                 `json:"managedFileState"`
	ApplyStatus         string                 `json:"applyStatus,omitempty"`
}

type domainCertificateInfo struct {
	Subject               string    `json:"subject"`
	Issuer                string    `json:"issuer"`
	FingerprintSHA256     string    `json:"fingerprintSHA256"`
	NotBefore             time.Time `json:"notBefore"`
	TimeStatus            string    `json:"timeStatus"`
	MatchesPublicHostname *bool     `json:"matchesPublicHostname,omitempty"`
	DNSNames              []string  `json:"dnsNames"`
	NotAfter              time.Time `json:"notAfter"`
}

// domainCertificateACME never carries the DNS API token or the account key. The
// token is reported only as "configured" plus its last four characters.
type domainCertificateACME struct {
	DNSProvider        string `json:"dnsProvider"`
	Challenge          string `json:"challenge"`
	Domain             string `json:"domain"`
	Email              string `json:"email"`
	APITokenConfigured bool   `json:"apiTokenConfigured"`
	APITokenHint       string `json:"apiTokenHint"`
	AutoRenew          bool   `json:"autoRenew"`
	RenewalDue         bool   `json:"renewalDue"`
	LastRenewedAt      string `json:"lastRenewedAt"`
	LastError          string `json:"lastError"`
}

func (a *App) handleGetDomainCertificate(w http.ResponseWriter, r *http.Request) {
	view, err := a.domainCertificateSnapshot(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, "读取域名证书设置失败")
		return
	}
	respondJSON(w, http.StatusOK, view)
}

// handleUpdateDomainCertificate validates the whole request first and only then
// publishes anything: certificate files, then system_settings, then the in-memory
// config. A rejected request leaves the stored state and the running config
// unchanged.
func (a *App) handleUpdateDomainCertificate(w http.ResponseWriter, r *http.Request) {
	var req domainCertificateUpdate
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	a.settingsUpdateMu.Lock()
	defer a.settingsUpdateMu.Unlock()
	ctx := r.Context()
	cfg := *a.config()
	secretKey := strings.TrimSpace(cfg.NotificationSecretKey)
	stored, err := a.readCertificateSettings(ctx)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "读取域名证书设置失败")
		return
	}

	// Access address, domain, and plain-http flag are instance-level boundaries.
	// handleUpdateSystemSettings already restricts them to super administrators,
	// and this endpoint must not be a way around that rule.
	currentBaseURL := currentPublicBaseURLOrigin(cfg.PublicBaseURL)
	currentHostname := normalizeHostname(cfg.PublicHostname)
	nextBaseURL, nextHostname, nextAllowInsecure := currentBaseURL, currentHostname, cfg.AllowInsecureHTTP
	if raw := strings.TrimSpace(req.AccessURL); raw != "" {
		origin, err := normalizeAccessURL(raw)
		if err != nil {
			badRequest(w, err)
			return
		}
		nextBaseURL = origin
		// IP access is plain http. The cookie flag follows the request protocol,
		// so turning this on only affects CORS and the other publicBaseUrl checks.
		if strings.HasPrefix(origin, "http://") {
			nextAllowInsecure = true
		}
	}
	if raw := strings.TrimSpace(req.PublicHostname); raw != "" {
		hostname := normalizeHostname(raw)
		if problem := publicHostnameProblem(hostname); problem != "" {
			badRequest(w, errors.New(problem))
			return
		}
		nextHostname = hostname
	}
	transportChanged := nextBaseURL != currentBaseURL || nextHostname != currentHostname || nextAllowInsecure != cfg.AllowInsecureHTTP
	if transportChanged {
		actor := currentUser(r)
		if actor == nil || actor.Role != "admin" {
			respondError(w, http.StatusForbidden, "只有超级管理员可以修改访问地址、域名与明文 HTTP 设置")
			return
		}
	}

	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = certificateSourceOf(stored)
	}
	now := a.now().UTC()
	values := map[string]string{}
	if transportChanged {
		if nextBaseURL != "" {
			values["publicBaseUrl"] = nextBaseURL
		}
		if nextHostname != "" {
			values["publicHostname"] = nextHostname
		}
		values["allowInsecureHttp"] = strconv.FormatBool(nextAllowInsecure)
	}
	autoRenew := stored[certKeyAutoRenew] == "true"
	if req.AutoRenew != nil {
		autoRenew = *req.AutoRenew
	}
	values[certKeyAutoRenew] = strconv.FormatBool(autoRenew)

	// Files written to disk for nginx. Written before the database update so a
	// failed write does not leave settings that claim a certificate is in place.
	var fileWrite func(*os.Root) error

	switch source {
	case certSourceNone:
		values[certKeySource] = certSourceNone
		values[certKeyChainPEM] = ""
		values[certKeyPrivateKey] = ""
		values[certKeyLastError] = ""
		fileWrite = removeManagedTLSPair
	case certSourceManual:
		if secretKey == "" {
			badRequest(w, errors.New("未配置 BLUE_MAIL_NOTIFICATION_SECRET_KEY，拒绝保存证书私钥"))
			return
		}
		leaf, chainPEM, err := parseCertificateChain(req.CertificatePEM, req.PrivateKeyPEM, now)
		if err != nil {
			badRequest(w, err)
			return
		}
		if nextHostname != "" && leaf.VerifyHostname(nextHostname) != nil {
			badRequest(w, errors.New("证书不包含域名 "+nextHostname+"，请上传覆盖该域名的证书"))
			return
		}
		keyPEM := strings.TrimSpace(req.PrivateKeyPEM)
		sealedKey, err := a.sealSettingSecret(keyPEM)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "加密证书私钥失败")
			return
		}
		values[certKeySource] = certSourceManual
		values[certKeyChainPEM] = chainPEM
		values[certKeyPrivateKey] = sealedKey
		values[certKeyLastError] = ""
		fileWrite = func(dir *os.Root) error { return writeManagedTLSPair(dir, chainPEM, keyPEM) }
	case certSourceACMEDNS:
		// Both challenge types persist a private key and ACME account key.
		if secretKey == "" {
			badRequest(w, errors.New("未配置 BLUE_MAIL_NOTIFICATION_SECRET_KEY，拒绝保存 ACME 证书设置"))
			return
		}
		domain := normalizeHostname(req.Domain)
		if domain == "" {
			domain = normalizeHostname(stored[certKeyACMEDomain])
		}
		if domain == "" {
			badRequest(w, errors.New("请填写用于证书的域名"))
			return
		}
		baseDomain := strings.TrimPrefix(domain, "*.")
		if net.ParseIP(baseDomain) != nil {
			badRequest(w, errors.New("ACME 证书不能签发给 IP 地址，请填写域名"))
			return
		}
		if len(domain) > 253 || baseDomain == "" {
			badRequest(w, errors.New("证书域名过长或为空"))
			return
		}
		if problem := publicHostnameProblem(baseDomain); problem != "" {
			badRequest(w, errors.New("证书域名无效："+problem))
			return
		}
		email := strings.TrimSpace(req.ACMEEmail)
		if email == "" {
			email = stored[certKeyACMEEmail]
		}
		if !strings.Contains(email, "@") {
			badRequest(w, errors.New("ACME 注册邮箱格式不正确"))
			return
		}
		challenge, err := acmedns.NormalizeChallenge(certificateChallengeInput(req.Challenge, stored))
		if err != nil {
			badRequest(w, err)
			return
		}
		if challenge == acmedns.ChallengeHTTP01 && strings.HasPrefix(domain, "*.") {
			badRequest(w, errors.New("HTTP-01 不支持通配符域名，请改用 DNS-01 或填写具体域名"))
			return
		}
		values[certKeyACMEChallenge] = challenge
		values[certKeySource] = certSourceACMEDNS
		values[certKeyACMEDomain] = domain
		values[certKeyACMEEmail] = email
		values[certKeyLastError] = ""
		if challenge == acmedns.ChallengeHTTP01 {
			// HTTP-01 靠 80 端口的文件验证，不经过任何 DNS 服务商，也不保存 API Token。
			values[certKeyACMEProvider] = ""
			values[certKeyACMEToken] = ""
		} else {
			providerInput := req.DNSProvider
			if strings.TrimSpace(providerInput) == "" {
				providerInput = stored[certKeyACMEProvider]
			}
			provider, err := dnsProviderName(providerInput)
			if err != nil {
				badRequest(w, err)
				return
			}
			storedProvider := strings.ToLower(strings.TrimSpace(stored[certKeyACMEProvider]))
			// A stored token belongs to the provider it was saved for, so switching the
			// provider requires a new token.
			providerChanged := provider != storedProvider
			token := strings.TrimSpace(req.DNSAPIToken)
			if token != "" {
				if strings.HasPrefix(token, "enc:v1:") {
					badRequest(w, errors.New("请填写有效的 DNS API Token"))
					return
				}
				if err := acmedns.CheckToken(provider, token); err != nil {
					badRequest(w, err)
					return
				}
				sealedToken, err := a.sealSettingSecret(token)
				if err != nil {
					respondError(w, http.StatusInternalServerError, "加密 DNS API Token 失败")
					return
				}
				values[certKeyACMEToken] = sealedToken
			} else if providerChanged {
				badRequest(w, errors.New("切换 DNS 服务商后请重新填写 API Token"))
				return
			} else if saved := a.openSettingSecret(stored[certKeyACMEToken]); strings.HasPrefix(saved, "enc:v1:") || acmedns.CheckToken(provider, saved) != nil {
				badRequest(w, errors.New("请重新填写 DNS API Token"))
				return
			}
			values[certKeyACMEProvider] = provider
		}
	default:
		badRequest(w, errors.New("证书来源只能是 none、manual 或 acme_dns"))
		return
	}

	if err := a.commitDomainCertificate(ctx, stored, values, now, fileWrite); err != nil {
		if errors.Is(err, errCertificateSettingsChanged) {
			respondError(w, http.StatusConflict, err.Error())
			return
		}
		a.log.Error("domain certificate update failed", "error", err)
		respondError(w, http.StatusInternalServerError, "保存域名证书设置失败")
		return
	}
	if transportChanged {
		a.updateConfig(func(c *Config) {
			c.PublicBaseURL = nextBaseURL
			c.PublicHostname = nextHostname
			c.AllowInsecureHTTP = nextAllowInsecure
		})
	}
	a.auditAdmin(r, "certificate.update", "")
	// 证书文件或访问地址变了才需要让 nginx 重新加载；纯改自动续期开关不需要。
	var applyStatus string
	if fileWrite != nil || transportChanged {
		applyStatus = a.applyTLSCertificate(context.WithoutCancel(ctx))
	}
	view, err := a.domainCertificateSnapshot(ctx)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "读取域名证书设置失败")
		return
	}
	view.ApplyStatus = applyStatus
	respondJSON(w, http.StatusOK, view)
}

// handleRenewDomainCertificate runs an ACME issuance now, without waiting
// for the daily worker.
func (a *App) handleRenewDomainCertificate(w http.ResponseWriter, r *http.Request) {
	applyStatus, err := a.renewDomainCertificate(r.Context())
	if err != nil {
		badRequest(w, err)
		return
	}
	a.auditAdmin(r, "certificate.renew", "")
	view, err := a.domainCertificateSnapshot(r.Context())
	if err != nil {
		respondError(w, http.StatusInternalServerError, "读取域名证书设置失败")
		return
	}
	view.ApplyStatus = applyStatus
	respondJSON(w, http.StatusOK, view)
}

// normalizeAccessURL accepts only an origin (scheme://host[:port]), which is the
// form the browser sends as Origin. Plain http is allowed for IP access.
func normalizeAccessURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return "", errors.New("访问地址必须是 http(s)://主机[:端口]，例如 http://203.0.113.5 或 https://mail.example.com")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errors.New("访问地址只能是 http 或 https")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" || strings.Trim(parsed.Path, "/") != "" {
		return "", errors.New("访问地址只接受源地址，不能带路径、查询参数或结尾斜杠")
	}
	return publicBaseURLOrigin(parsed), nil
}

func currentPublicBaseURLOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil {
		return raw
	}
	return publicBaseURLOrigin(parsed)
}

// X509KeyPair ignores non-certificate PEM blocks in its first input. Rebuild
// the public chain so a combined PEM never stores a key in plaintext.
func parseCertificateChain(chainPEM, keyPEM string, now time.Time) (*x509.Certificate, string, error) {
	chainPEM = strings.TrimSpace(chainPEM)
	keyPEM = strings.TrimSpace(keyPEM)
	if chainPEM == "" || keyPEM == "" {
		return nil, "", errors.New("需要同时提供证书链和私钥")
	}
	pair, err := tls.X509KeyPair([]byte(chainPEM), []byte(keyPEM))
	if err != nil {
		return nil, "", errors.New("证书链与私钥无法配对，请检查 PEM 内容（叶子证书需在最前）")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, "", errors.New("证书 PEM 无法解析")
	}
	if now.Before(leaf.NotBefore) {
		return nil, "", errors.New("证书尚未生效，请使用当前有效的证书")
	}
	if now.After(leaf.NotAfter) {
		return nil, "", errors.New("证书已过期，请上传有效证书")
	}
	var chain strings.Builder
	for i, der := range pair.Certificate {
		if i > 0 {
			if _, err := x509.ParseCertificate(der); err != nil {
				return nil, "", errors.New("无法解析中间证书")
			}
		}
		if err := pem.Encode(&chain, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
			return nil, "", errors.New("证书 PEM 无法编码")
		}
	}
	return leaf, strings.TrimSpace(chain.String()), nil
}

// parseLeafCertificate returns the first CERTIFICATE block in a stored chain.
func parseLeafCertificate(chainPEM string) (*x509.Certificate, error) {
	rest := []byte(chainPEM)
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			return nil, errors.New("no certificate")
		}
		if block.Type == "CERTIFICATE" {
			return x509.ParseCertificate(block.Bytes)
		}
	}
}

// certificateNeedsRenewal reports whether the certificate expires within the
// renewal window. A missing certificate always needs issuance.
func certificateNeedsRenewal(notAfter, now time.Time) bool {
	if notAfter.IsZero() {
		return true
	}
	return !now.Add(certRenewBefore).Before(notAfter)
}

func certificateSourceOf(stored map[string]string) string {
	if source := stored[certKeySource]; source != "" {
		return source
	}
	return certSourceNone
}

// certificateChallengeInput resolves which challenge a request wants. An
// explicit value wins, then the stored one, then a provider-based guess: a
// saved DNS provider means DNS-01, everything else means HTTP-01.
func certificateChallengeInput(requested string, stored map[string]string) string {
	if v := strings.TrimSpace(requested); v != "" {
		return v
	}
	if v := strings.TrimSpace(stored[certKeyACMEChallenge]); v != "" {
		return v
	}
	if strings.TrimSpace(stored[certKeyACMEProvider]) != "" {
		return acmedns.ChallengeDNS01
	}
	return acmedns.ChallengeHTTP01
}

// certificateChallengeOf returns the stored challenge, defaulting to DNS-01 for
// settings written before the challenge field existed.
func certificateChallengeOf(stored map[string]string) string {
	challenge, err := acmedns.NormalizeChallenge(certificateChallengeInput("", stored))
	if err != nil {
		return acmedns.ChallengeDNS01
	}
	return challenge
}

// acmeWebroot is the directory nginx serves on port 80 from. HTTP-01 writes its
// key authorization here.
func (a *App) acmeWebroot() string {
	return filepath.Join(a.config().DataDir, "acme")
}

// tlsApplyCommand is the in-image helper that selects the nginx config (HTTP or
// HTTPS), reloads nginx, and points Postfix and Dovecot at the same certificate
// files. It is absent when the API runs outside the container, so a missing
// binary is logged and ignored rather than failing the request.
var tlsApplyCommand = "/usr/local/bin/blue-mail-tls-apply"

// The helper can exit successfully after a service reload warning. Keep
// the signal without retaining any stderr text or private paths.
type tlsApplyStderr bool

func (seen *tlsApplyStderr) Write(p []byte) (int, error) {
	if len(p) > 0 {
		*seen = true
	}
	return len(p), nil
}

// applyTLSCertificate makes a freshly written certificate take effect. nginx
// holds the certificate in memory until it reloads; Postfix and Dovecot read it
// on reload as well.
func (a *App) applyTLSCertificate(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tlsApplyCommand)
	// 后台保存的域名存在 DB 里；调用时显式传进去，tls-apply 才能更新 nginx
	// 的 80→443 跳转与 Postfix myhostname，而不是永远读容器初始 env。
	cmd.Env = append(os.Environ(), "BLUE_MAIL_PUBLIC_HOSTNAME="+a.config().PublicHostname)
	var warnings tlsApplyStderr
	cmd.Stderr = &warnings
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		var missing *exec.Error
		if errors.As(err, &missing) || errors.Is(err, os.ErrNotExist) {
			a.log.Warn("tls apply helper not found, skipped")
			return "unavailable"
		}
		a.log.Warn("tls apply failed", "error", err)
		return "failed"
	}
	if warnings {
		a.log.Warn("tls apply helper completed with diagnostics; check service reloads")
		return "completed_with_warnings"
	}
	a.log.Info("tls apply helper completed")
	return "completed"
}

// A renewal compares only its own settings. Unrelated writes, including
// high-volume backup jobs in the same table, must not supersede it.
func (a *App) readCertificateSettings(ctx context.Context) (map[string]string, error) {
	return a.readSettingValues(ctx, certificateSettingKeys())
}

func certificateSettingKeys() []string {
	return []string{
		certKeySource, certKeyChainPEM, certKeyPrivateKey, certKeyACMEProvider, certKeyACMEToken,
		certKeyACMEChallenge, certKeyACMEDomain, certKeyACMEEmail, certKeyACMEAccount,
		certKeyAutoRenew, certKeyLastRenewed, certKeyLastError,
	}
}

var errCertificateSettingsChanged = errors.New("证书设置已变更，请刷新后重试")

// settingsUpdateMu is local to one process. Serialize cooperating instances
// on the source row before checking the complete certificate snapshot. This
// also covers settings (such as a new account key) that do not yet exist.
func (a *App) withCertificateUpdate(ctx context.Context, expected map[string]string, publish func(*sql.Tx) error) error {
	conn, err := a.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// Keep the lock through file rollback even if the request disconnects.
	// All SQL statements still use the request context.
	tx, err := conn.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	driver := a.config().DBDriver
	column := keyColumnSQL(driver)
	_, exists := expected[certKeySource]
	if exists {
		// Acquire the writer lock before reading on SQLite, too.
		_, err = tx.ExecContext(ctx, "UPDATE system_settings SET value=value WHERE "+column+"=?", certKeySource)
	} else {
		// Only the first writer may initialize an absent source.
		query := insertIgnoreSQL(driver, "INSERT INTO system_settings("+column+",value,updated_at) VALUES(?,?,?)", "("+column+")")
		var result sql.Result
		result, err = tx.ExecContext(ctx, query, certKeySource, certSourceNone, a.now().UTC().Format(time.RFC3339Nano))
		if err == nil {
			var n int64
			n, err = result.RowsAffected()
			if err == nil && n != 1 {
				err = errCertificateSettingsChanged
			}
		}
	}
	if err != nil {
		return err
	}
	// General settings can change on another instance without touching a
	// certificate row. Compare the persisted transport settings with the
	// local configuration used for validation before writing files or
	// copying any unchanged transport fields back to the database.
	keys := append(certificateSettingKeys(), "publicHostname", "publicBaseUrl", "allowInsecureHttp")
	current, err := a.lockedSettingValues(ctx, tx, keys)
	if err != nil {
		return err
	}
	cfg := a.config()
	if host, ok := current["publicHostname"]; ok && normalizeHostname(host) != normalizeHostname(cfg.PublicHostname) {
		return errCertificateSettingsChanged
	}
	if url, ok := current["publicBaseUrl"]; ok && currentPublicBaseURLOrigin(url) != currentPublicBaseURLOrigin(cfg.PublicBaseURL) {
		return errCertificateSettingsChanged
	}
	if insecure, ok := current["allowInsecureHttp"]; ok && insecure != strconv.FormatBool(cfg.AllowInsecureHTTP) {
		return errCertificateSettingsChanged
	}
	delete(current, "publicHostname")
	delete(current, "publicBaseUrl")
	delete(current, "allowInsecureHttp")
	if !exists {
		delete(current, certKeySource)
	}
	if !maps.Equal(expected, current) {
		return errCertificateSettingsChanged
	}
	return publish(tx)
}

// saveDomainCertificateValues upserts the given keys in one transaction, using
// the same upsert form as the instance settings writer.
func (a *App) saveDomainCertificateValues(ctx context.Context, values map[string]string, now time.Time) error {
	if len(values) == 0 {
		return nil
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := a.writeCertificateSettings(ctx, tx, values, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) writeCertificateSettings(ctx context.Context, tx *sql.Tx, values map[string]string, now time.Time) error {
	if len(values) == 0 {
		return nil
	}
	driver := a.config().DBDriver
	column := keyColumnSQL(driver)
	stamp := now.Format(time.RFC3339Nano)
	// A certificate change has a fixed, small set of settings. Bind the whole
	// update at once and acquire row locks in a consistent order.
	args := make([]any, 0, 3*len(values))
	for _, key := range slices.Sorted(maps.Keys(values)) {
		args = append(args, key, values[key], stamp)
	}
	tuples := strings.TrimSuffix(strings.Repeat("(?,?,?),", len(values)), ",")
	query := upsertSQL(driver, "INSERT INTO system_settings("+column+",value,updated_at) VALUES"+tuples, "("+column+")",
		"value=excluded.value,updated_at=excluded.updated_at", "value=VALUES(value),updated_at=VALUES(updated_at)")
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}

func (a *App) domainCertificateSnapshot(ctx context.Context) (domainCertificateView, error) {
	cfg := a.config()
	stored, err := a.readCertificateSettings(ctx)
	if err != nil {
		return domainCertificateView{}, err
	}
	token := a.openSettingSecret(stored[certKeyACMEToken])
	view := domainCertificateView{
		AccessURL:           cfg.PublicBaseURL,
		PublicHostname:      cfg.PublicHostname,
		Source:              certificateSourceOf(stored),
		ManagedFileState:    managedTLSFileState(cfg.DataDir),
		SecretKeyConfigured: strings.TrimSpace(cfg.NotificationSecretKey) != "",
		ACME: domainCertificateACME{
			DNSProvider:        stored[certKeyACMEProvider],
			Challenge:          certificateChallengeOf(stored),
			Domain:             stored[certKeyACMEDomain],
			Email:              stored[certKeyACMEEmail],
			APITokenConfigured: stored[certKeyACMEToken] != "",
			APITokenHint:       tokenHint(token),
			AutoRenew:          stored[certKeyAutoRenew] == "true",
			LastRenewedAt:      stored[certKeyLastRenewed],
			LastError:          stored[certKeyLastError],
		},
	}
	now := a.now().UTC()
	leaf, _ := parseLeafCertificate(stored[certKeyChainPEM])
	view.ACME.RenewalDue = automaticCertificateRenewalDue(stored, leaf, now)
	if leaf != nil {
		view.Certificate = describeDomainCertificate(leaf, cfg.PublicHostname, now)
	}
	return view, nil
}

// tokenHint shows the last four characters of a DNS token. A token that could
// not be decrypted (the key is missing or wrong) gets no hint, because the
// ciphertext tail would say nothing useful.
func tokenHint(token string) string {
	if token == "" || strings.HasPrefix(token, "enc:v1:") {
		return ""
	}
	runes := []rune(token)
	if len(runes) <= 8 {
		return "****"
	}
	return "****" + string(runes[len(runes)-4:])
}

// Call with settingsUpdateMu held. Only local file operations run under
// the database lock. ACME requests and service reloads run outside it.
func (a *App) commitDomainCertificate(ctx context.Context, expected, values map[string]string, now time.Time, changeFiles func(*os.Root) error) error {
	return a.withCertificateUpdate(ctx, expected, func(tx *sql.Tx) error {
		if err := a.writeCertificateSettings(ctx, tx, values, now); err != nil {
			return err
		}
		if changeFiles == nil {
			return tx.Commit()
		}
		dir, err := openManagedTLSDir(a.config().DataDir, true)
		if err != nil {
			return err
		}
		defer dir.Close()
		return a.publishCertificateFiles(dir, changeFiles, func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return tx.Commit()
		})
	})
}

// Keep the original inodes until both files and the transaction succeed.
// Hard links preserve ownership and permissions while staging.
func (a *App) publishCertificateFiles(dir *os.Root, changeFiles func(*os.Root) error, commit func() error) error {
	var staging string
	defer func() {
		if staging != "" {
			if err := dir.RemoveAll(staging); err != nil {
				a.log.Warn("could not remove TLS rollback directory", "error", err)
			}
		}
	}()
	type original struct{ path, backup string }
	var files []original
	for _, name := range []string{"fullchain.pem", "privkey.pem"} {
		path := name
		info, err := dir.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			files = append(files, original{path: path})
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return errors.New("证书文件类型异常")
		}
		if staging == "" {
			tmp := newID(".tls-rollback")
			if err := dir.Mkdir(tmp, 0700); err != nil {
				return err
			}
			staging = tmp
		}
		backup := filepath.Join(staging, name)
		if err := dir.Link(path, backup); err != nil {
			return err
		}
		files = append(files, original{path: path, backup: backup})
	}
	err := changeFiles(dir)
	if err == nil {
		err = commit()
	}
	if err == nil {
		return nil
	}
	var rollback error
	for _, file := range files {
		if file.backup != "" {
			rollback = errors.Join(rollback, dir.Rename(file.backup, file.path))
		} else if removeErr := dir.Remove(file.path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			rollback = errors.Join(rollback, removeErr)
		}
	}
	if rollback != nil {
		a.log.Error("could not restore previous TLS files", "error", rollback, "directory", staging)
		staging = "" // Keep the only remaining copy for operator recovery.
	}
	return errors.Join(err, rollback)
}

func writeManagedTLSPair(dir *os.Root, chainPEM, keyPEM string) error {
	if err := writeFileReplace(dir, "fullchain.pem", []byte(chainPEM+"\n"), 0644); err != nil {
		return err
	}
	return writeFileReplace(dir, "privkey.pem", []byte(keyPEM+"\n"), 0600)
}

func removeManagedTLSPair(dir *os.Root) error {
	for _, name := range []string{"fullchain.pem", "privkey.pem"} {
		if err := dir.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Rename a complete file into place so readers never see a partial PEM.
func writeFileReplace(dir *os.Root, name string, data []byte, mode os.FileMode) error {
	tmpName := newID(".tls")
	tmp, err := dir.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmpName)
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Chmod(mode)
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return dir.Rename(tmpName, name)
}
