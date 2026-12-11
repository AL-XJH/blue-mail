package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"blue-mail-api/internal/acmedns"
)

// renewDomainCertificate issues or renews the certificate with ACME DNS-01 and
// stores the result. A failure is recorded in acmeLastError, and the previous
// certificate stays in place.
func (a *App) renewDomainCertificate(ctx context.Context) error {
	a.certRenewMu.Lock()
	defer a.certRenewMu.Unlock()
	stored, err := a.readSystemSettingMap(ctx)
	if err != nil {
		return errors.New("读取证书设置失败")
	}
	if certificateSourceOf(stored) != certSourceACMEDNS {
		return errors.New("只有来源为 ACME DNS-01 时才能续期")
	}
	challenge := certificateChallengeOf(stored)
	token := a.openSettingSecret(stored[certKeyACMEToken])
	if challenge == acmedns.ChallengeDNS01 {
		if token == "" || strings.HasPrefix(token, "enc:v1:") {
			return errors.New("DNS API Token 不可用，请在「域名证书」里重新填写并保存")
		}
	} else {
		// HTTP-01 不需要任何 DNS 凭据。
		token = ""
	}
	accountKey := a.openSettingSecret(stored[certKeyACMEAccount])
	if strings.HasPrefix(accountKey, "enc:v1:") {
		// An unreadable account key is replaced by a new ACME account for the
		// same contact address.
		accountKey = ""
	}
	result, err := acmedns.Issue(ctx, acmedns.Options{
		Domain:        stored[certKeyACMEDomain],
		Email:         stored[certKeyACMEEmail],
		AccountKeyPEM: []byte(accountKey),
		Provider:      stored[certKeyACMEProvider],
		APIToken:      token,
		Challenge:     challenge,
		WebrootDir:    a.acmeWebroot(),
		Logf: func(format string, args ...any) {
			a.log.Warn(fmt.Sprintf(format, args...))
		},
	})
	if err != nil {
		return a.recordCertificateError(ctx, token, err)
	}
	sealedKey, err := a.sealSettingSecret(string(result.PrivateKeyPEM))
	if err != nil {
		return a.recordCertificateError(ctx, token, err)
	}
	sealedAccount, err := a.sealSettingSecret(string(result.AccountKeyPEM))
	if err != nil {
		return a.recordCertificateError(ctx, token, err)
	}
	chainPEM := strings.TrimSpace(string(result.CertificatePEM))
	if err := writeTLSFiles(a.config().DataDir, chainPEM, strings.TrimSpace(string(result.PrivateKeyPEM))); err != nil {
		return a.recordCertificateError(ctx, token, err)
	}
	// 新证书写到 /data/tls 后让 nginx/Postfix/Dovecot 立刻用上，续期不需要重启容器。
	a.applyTLSCertificate(ctx)
	now := a.now().UTC()
	if err := a.saveDomainCertificateValues(ctx, map[string]string{
		certKeyChainPEM:    chainPEM,
		certKeyPrivateKey:  sealedKey,
		certKeyACMEAccount: sealedAccount,
		certKeyLastRenewed: now.Format(time.RFC3339),
		certKeyLastError:   "",
	}, now); err != nil {
		return errors.New("保存证书失败")
	}
	a.log.Info("domain certificate renewed", "domain", stored[certKeyACMEDomain], "not_after", result.NotAfter.UTC().Format(time.RFC3339))
	return nil
}

// recordCertificateError stores a short failure reason for the admin page. The
// DNS token is scrubbed in case a lower layer echoed it back.
func (a *App) recordCertificateError(ctx context.Context, token string, cause error) error {
	msg := cause.Error()
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "[已隐藏]")
	}
	if runes := []rune(msg); len(runes) > certLastErrorMax {
		msg = string(runes[:certLastErrorMax])
	}
	if err := a.saveDomainCertificateValues(ctx, map[string]string{certKeyLastError: msg}, a.now().UTC()); err != nil {
		a.log.Warn("failed to record certificate error", "error", err)
	}
	a.log.Warn("domain certificate issuance failed", "error", msg)
	return errors.New(msg)
}

// domainCertificateWorker checks the expiry date once a day and renews an ACME
// certificate that is within 30 days of expiry, when auto-renew is on.
func (a *App) domainCertificateWorker(ctx context.Context) {
	a.log.Info("domain certificate worker started")
	ticker := time.NewTicker(certCheckInterval)
	defer ticker.Stop()
	for {
		a.checkDomainCertificateExpiry(ctx)
		select {
		case <-ctx.Done():
			a.log.Info("domain certificate worker stopped")
			return
		case <-ticker.C:
		}
	}
}

func (a *App) checkDomainCertificateExpiry(ctx context.Context) {
	stored, err := a.readSystemSettingMap(ctx)
	if err != nil {
		a.log.Warn("domain certificate check: failed to read settings", "error", err)
		return
	}
	if certificateSourceOf(stored) != certSourceACMEDNS || stored[certKeyAutoRenew] != "true" {
		return
	}
	var notAfter time.Time
	if leaf, err := parseLeafCertificate(stored[certKeyChainPEM]); err == nil {
		notAfter = leaf.NotAfter
	}
	if !certificateNeedsRenewal(notAfter, a.now().UTC()) {
		return
	}
	// The failure is already logged and stored in acmeLastError.
	_ = a.renewDomainCertificate(ctx)
}
