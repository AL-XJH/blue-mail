package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"blue-mail-api/internal/acmedns"
)

func (a *App) renewDomainCertificate(ctx context.Context) error {
	return a.issueDomainCertificate(ctx, false, acmedns.Issue)
}

// Serialize orders, including the automatic eligibility check. Settings
// edits remain available while the CA is processing the order.
func (a *App) issueDomainCertificate(ctx context.Context, automatic bool, issue func(context.Context, acmedns.Options) (*acmedns.Result, error)) error {
	a.certRenewMu.Lock()
	defer a.certRenewMu.Unlock()
	stored, err := a.readCertificateSettings(ctx)
	if err != nil {
		return errors.New("读取证书设置失败")
	}
	if automatic {
		if certificateSourceOf(stored) != certSourceACMEDNS || stored[certKeyAutoRenew] != "true" {
			return nil
		}
		// A domain edit keeps the old pair live until issuance succeeds.
		// Only a certificate usable for the requested domain can defer renewal.
		now := a.now().UTC()
		if leaf, err := parseLeafCertificate(stored[certKeyChainPEM]); err == nil && !now.Before(leaf.NotBefore) &&
			!certificateNeedsRenewal(leaf.NotAfter, now) && leaf.VerifyHostname(stored[certKeyACMEDomain]) == nil {
			return nil
		}
	}
	if certificateSourceOf(stored) != certSourceACMEDNS {
		return errors.New("只有来源为 ACME 时才能续期")
	}
	if strings.TrimSpace(a.config().NotificationSecretKey) == "" {
		return a.recordCertificateError(ctx, "", errors.New("未配置 BLUE_MAIL_NOTIFICATION_SECRET_KEY，拒绝签发证书"))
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
	result, issueErr := issue(ctx, acmedns.Options{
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
	// Never publish an obsolete order or write its error over a newer
	// manual installation, credential rotation or change of challenge.
	a.settingsUpdateMu.Lock()
	defer a.settingsUpdateMu.Unlock()
	current, err := a.readCertificateSettings(ctx)
	if err != nil {
		return errors.New("读取证书设置失败")
	}
	if !maps.Equal(stored, current) {
		return errors.New("证书设置已变更，已忽略本次签发结果")
	}
	if issueErr != nil {
		return a.recordCertificateError(ctx, token, issueErr)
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
	changeFiles := func() error {
		return writeTLSFiles(a.config().DataDir, chainPEM, strings.TrimSpace(string(result.PrivateKeyPEM)))
	}
	now := a.now().UTC()
	if err := a.commitDomainCertificate(ctx, map[string]string{
		certKeyChainPEM:    chainPEM,
		certKeyPrivateKey:  sealedKey,
		certKeyACMEAccount: sealedAccount,
		certKeyLastRenewed: now.Format(time.RFC3339),
		certKeyLastError:   "",
	}, now, changeFiles); err != nil {
		a.log.Error("failed to persist ACME certificate", "error", err)
		return a.recordCertificateError(ctx, token, errors.New("保存证书失败"))
	}
	a.applyTLSCertificate(ctx)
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
	if err := a.issueDomainCertificate(ctx, true, acmedns.Issue); err != nil && ctx.Err() == nil {
		a.log.Warn("domain certificate check failed", "error", err)
	}
}
