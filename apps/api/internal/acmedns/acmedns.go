// Package acmedns issues certificates from an ACME CA with the DNS-01
// challenge. The challenge TXT record is written through the API of one DNS
// provider, chosen by name (see provider.go). Each provider is called directly
// over HTTP with its own credentials. The package depends on the standard
// library and golang.org/x/crypto/acme only.
package acmedns

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/acme"
)

// DefaultDirectoryURL is the Let's Encrypt production directory.
const DefaultDirectoryURL = "https://acme-v02.api.letsencrypt.org/directory"

const (
	// renewBefore is how long before expiry a certificate is renewed.
	renewBefore = 30 * 24 * time.Hour
	// cleanupTimeout bounds the removal of challenge TXT records. Removal runs
	// after the request context may already be done, so it gets its own deadline.
	cleanupTimeout = 30 * time.Second
)

// Options describes one issuance request.
type Options struct {
	// Domain is the DNS name to certify. An IP address is rejected.
	Domain string
	// Email is the ACME account contact address.
	Email string
	// Provider names the DNS provider. It must be one of ProviderNames().
	Provider string
	// APIToken is the credential for Provider, in the format that provider
	// expects. See the token format in each provider's file. It is unused for
	// the HTTP-01 challenge.
	APIToken string
	// Challenge selects the validation method, "dns-01" or "http-01". An empty
	// value means DNS-01, so settings written before HTTP-01 existed keep working.
	Challenge string
	// WebrootDir is the directory nginx serves on port 80. HTTP-01 writes the
	// key authorization under <WebrootDir>/.well-known/acme-challenge/.
	WebrootDir string
	// Logf receives non-fatal warnings, such as a failed HTTP-01 reachability
	// probe. It may be nil.
	Logf func(string, ...any)
	// AccountKeyPEM is the ACME account key from an earlier issuance. When it is
	// empty, a new key is generated and returned in Result.AccountKeyPEM.
	AccountKeyPEM []byte
	// DirectoryURL overrides DefaultDirectoryURL, for example to use a staging
	// directory.
	DirectoryURL string
}

// Result is a finished issuance. All fields are PEM except NotAfter.
type Result struct {
	// CertificatePEM is the leaf certificate followed by the issuer chain.
	CertificatePEM []byte
	// PrivateKeyPEM is the EC private key that matches the leaf certificate.
	PrivateKeyPEM []byte
	// AccountKeyPEM is the ACME account key to store for the next renewal.
	AccountKeyPEM []byte
	// NotAfter is the expiry time of the leaf certificate.
	NotAfter time.Time
}

// NeedsRenewal reports whether a certificate that expires at notAfter should be
// renewed at now, which is when 30 days or less remain. A zero notAfter means
// there is no certificate yet, so issuance is needed.
func NeedsRenewal(notAfter, now time.Time) bool {
	if notAfter.IsZero() {
		return true
	}
	return !now.Add(renewBefore).Before(notAfter)
}

// Issue runs one ACME issuance for opts.Domain. It completes the challenge
// named by opts.Challenge: DNS-01 writes the _acme-challenge TXT record through
// the chosen DNS provider, HTTP-01 writes a file under opts.WebrootDir that the
// same host serves on port 80. Each challenge artifact is removed before it
// returns.
//
// Registering the account and ordering the certificate both accept the CA's
// terms of service. The administrator starts the issuance on purpose, so the
// package does not ask again.
func Issue(ctx context.Context, opts Options) (*Result, error) {
	return issueWithDNSProvider(ctx, opts, newDNSProvider)
}

func issueWithDNSProvider(ctx context.Context, opts Options, openDNS func(string, string) (dnsProvider, error)) (*Result, error) {
	domain := strings.ToLower(strings.TrimSpace(opts.Domain))
	email := strings.TrimSpace(opts.Email)
	if err := validate(domain, email); err != nil {
		return nil, err
	}
	challenge, err := NormalizeChallenge(opts.Challenge)
	if err != nil {
		return nil, err
	}
	baseDomain, wildcard := strings.CutPrefix(domain, "*.")
	if challenge == ChallengeHTTP01 && wildcard {
		return nil, errors.New("HTTP-01 不支持通配符域名，请改用 DNS-01 或填写具体域名")
	}
	// The provider check runs before the ACME account is touched, so a bad
	// provider name or token format fails without a network call to the CA.
	// HTTP-01 does not use a DNS provider at all.
	var dns dnsProvider
	if challenge == ChallengeDNS01 {
		dns, err = openDNS(opts.Provider, opts.APIToken)
		if err != nil {
			return nil, err
		}
	}
	accountKey, accountPEM, err := accountKeyFromPEM(opts.AccountKeyPEM)
	if err != nil {
		return nil, err
	}
	directoryURL := opts.DirectoryURL
	if directoryURL == "" {
		directoryURL = DefaultDirectoryURL
	}
	client := &acme.Client{Key: accountKey, DirectoryURL: directoryURL}
	_, err = client.Register(ctx, &acme.Account{Contact: []string{"mailto:" + email}}, acme.AcceptTOS)
	if err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return nil, fmt.Errorf("注册 ACME 账号失败: %w", err)
	}

	order, err := client.AuthorizeOrder(ctx, acme.DomainIDs(domain))
	if err != nil {
		return nil, fmt.Errorf("创建 ACME 订单失败: %w", err)
	}

	var removals []func(context.Context) error
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		// A failed removal leaves a stray TXT record. CAs ignore TXT values that
		// do not match the current challenge, so the error is not returned.
		for _, remove := range removals {
			_ = remove(cleanupCtx)
		}
	}()

	for _, authzURL := range order.AuthzURLs {
		authz, err := client.GetAuthorization(ctx, authzURL)
		if err != nil {
			return nil, fmt.Errorf("读取域名授权失败: %w", err)
		}
		// A wildcard order names *.example.com, while its authorization and
		// DNS challenge use example.com (RFC 8555, sections 7.1.3 and 8.4).
		if authz.Identifier.Type != "dns" || !strings.EqualFold(authz.Identifier.Value, baseDomain) || authz.Wildcard != wildcard {
			return nil, errors.New("CA 返回的授权与证书域名不一致")
		}
		if authz.Status == acme.StatusValid {
			continue
		}
		if authz.Status != acme.StatusPending {
			return nil, fmt.Errorf("域名授权状态异常：%s", authz.Status)
		}
		chal := findChallenge(authz, challenge)
		if chal == nil {
			return nil, fmt.Errorf("CA 没有提供 %s 挑战", challenge)
		}
		var remove func(context.Context) error
		switch challenge {
		case ChallengeDNS01:
			value, err := client.DNS01ChallengeRecord(chal.Token)
			if err != nil {
				return nil, fmt.Errorf("计算 DNS-01 记录值失败: %w", err)
			}
			remove, err = dns.present(ctx, baseDomain, value)
			if err != nil {
				return nil, err
			}
		default:
			keyAuth, err := client.HTTP01ChallengeResponse(chal.Token)
			if err != nil {
				return nil, fmt.Errorf("计算 HTTP-01 校验内容失败: %w", err)
			}
			remove, err = presentHTTP01(ctx, opts.WebrootDir, domain, chal.Token, keyAuth, opts.Logf)
			if err != nil {
				return nil, err
			}
		}
		removals = append(removals, remove)
		// There is no wait for the challenge to become visible before Accept.
		// If the CA looks too early, the authorization fails and a retry starts
		// a new order.
		if _, err := client.Accept(ctx, chal); err != nil {
			return nil, fmt.Errorf("提交 %s 挑战失败: %w", challenge, err)
		}
		if _, err := client.WaitAuthorization(ctx, authzURL); err != nil {
			return nil, fmt.Errorf("域名验证失败: %w", err)
		}
	}

	ready, err := client.WaitOrder(ctx, order.URI)
	if err != nil {
		return nil, fmt.Errorf("等待 ACME 订单就绪失败: %w", err)
	}

	certKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("生成证书私钥失败: %w", err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:  pkix.Name{CommonName: domain},
		DNSNames: []string{domain},
	}, certKey)
	if err != nil {
		return nil, fmt.Errorf("生成证书请求失败: %w", err)
	}
	ders, _, err := client.CreateCertFromOrder(ctx, ready, csr, true)
	if err != nil {
		return nil, fmt.Errorf("ACME 签发证书失败: %w", err)
	}
	if len(ders) == 0 {
		return nil, errors.New("CA 返回的证书为空")
	}
	leaf, err := x509.ParseCertificate(ders[0])
	if err != nil {
		return nil, fmt.Errorf("解析签发的证书失败: %w", err)
	}
	if err := leaf.VerifyHostname(domain); err != nil {
		return nil, fmt.Errorf("签发的证书不包含域名 %s: %w", domain, err)
	}
	keyDER, err := x509.MarshalECPrivateKey(certKey)
	if err != nil {
		return nil, fmt.Errorf("编码证书私钥失败: %w", err)
	}
	var chainPEM []byte
	for _, der := range ders {
		chainPEM = append(chainPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	return &Result{
		CertificatePEM: chainPEM,
		PrivateKeyPEM:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		AccountKeyPEM:  accountPEM,
		NotAfter:       leaf.NotAfter,
	}, nil
}

// validate checks the domain and the contact address. The DNS provider and its
// token are checked by newDNSProvider.
func validate(domain, email string) error {
	if domain == "" {
		return errors.New("请填写用于证书的域名")
	}
	if net.ParseIP(strings.TrimPrefix(domain, "*.")) != nil {
		return errors.New("ACME 证书不能签发给 IP 地址，请填写域名")
	}
	if !strings.Contains(email, "@") {
		return errors.New("ACME 注册邮箱格式不正确")
	}
	return nil
}

// accountKeyFromPEM parses a stored ACME account key. When stored is empty, it
// generates a key. It returns the key and the PEM the caller should store for
// the next issuance. A stored key that cannot be parsed is an error, so the
// account is not silently replaced.
func accountKeyFromPEM(stored []byte) (*ecdsa.PrivateKey, []byte, error) {
	if len(bytes.TrimSpace(stored)) == 0 {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, nil, fmt.Errorf("生成 ACME 账号密钥失败: %w", err)
		}
		der, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, nil, fmt.Errorf("编码 ACME 账号密钥失败: %w", err)
		}
		return key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
	}
	block, _ := pem.Decode(stored)
	if block == nil {
		return nil, nil, errors.New("ACME 账号密钥不是有效的 PEM")
	}
	key, err := parseECKey(block)
	if err != nil {
		return nil, nil, fmt.Errorf("ACME 账号密钥无法解析: %w", err)
	}
	return key, stored, nil
}

func parseECKey(block *pem.Block) (*ecdsa.PrivateKey, error) {
	switch block.Type {
	case "EC PRIVATE KEY":
		return x509.ParseECPrivateKey(block.Bytes)
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		key, ok := parsed.(*ecdsa.PrivateKey)
		if !ok {
			return nil, errors.New("只支持 ECDSA 账号密钥")
		}
		return key, nil
	default:
		return nil, fmt.Errorf("不支持的 PEM 类型 %q", block.Type)
	}
}

func findChallenge(authz *acme.Authorization, typ string) *acme.Challenge {
	for _, chal := range authz.Challenges {
		if chal.Type == typ {
			return chal
		}
	}
	return nil
}
