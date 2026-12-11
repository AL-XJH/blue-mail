package app

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeSelfSignedPair 写一份自签证书+私钥，用来模拟 /admin 签发后落到 /data/tls 的文件。
func writeSelfSignedPair(t *testing.T, certPath, keyPath, cn string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成私钥: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     []string{cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:         true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("生成证书: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("序列化私钥: %v", err)
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatalf("写证书: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("写私钥: %v", err)
	}
}

// snakeoilUsable 判断能否真正读到 snakeoil 证书与私钥：只 stat 不够，CI 上
// runner 用户能看到文件但读不了私钥（0600 root），LoadServerTLSConfig 会直接失败。
func snakeoilUsable() bool {
	for _, p := range []string{snakeoilCertFile, snakeoilKeyFile} {
		f, err := os.Open(p)
		if err != nil {
			return false
		}
		f.Close()
	}
	return true
}

func servedCommonName(t *testing.T, cfg *tls.Config) string {
	t.Helper()
	cert, err := cfg.GetCertificate(nil)
	if err != nil {
		t.Fatalf("GetCertificate: %v", err)
	}
	if len(cert.Certificate) == 0 {
		t.Fatal("GetCertificate 返回空证书链")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatalf("解析证书: %v", err)
	}
	return leaf.Subject.CommonName
}

// 证书文件在启动时还不存在（首次安装、还没申请）时先用 snakeoil，
// 之后 /admin 把证书写进同一路径，握手要能自动换成新证书 —— 这正是
// 「网页证书与邮件证书同一份文件、签发后不用重启」的实现前提。
func TestLoadServerTLSConfigPicksUpCertificateWrittenLater(t *testing.T) {
	if !snakeoilUsable() {
		t.Skip("本机没有可读的 snakeoil 证书，跳过（CI 上 runner 用户读不到 /etc/ssl/private）")
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "fullchain.pem")
	keyPath := filepath.Join(dir, "privkey.pem")

	cfg, err := LoadServerTLSConfig(Config{TLSCertFile: certPath, TLSKeyFile: keyPath})
	if err != nil {
		t.Fatalf("LoadServerTLSConfig: %v", err)
	}
	if cn := servedCommonName(t, cfg); cn != "localhost" {
		t.Fatalf("证书未生成时应先用 snakeoil（CN=localhost），实际 CN=%q", cn)
	}

	writeSelfSignedPair(t, certPath, keyPath, "mail.blue-mail.local")
	if cn := servedCommonName(t, cfg); cn != "mail.blue-mail.local" {
		t.Fatalf("写入证书后应热切到新证书，实际 CN=%q", cn)
	}

	// 再换一张，确认不是只在第一次生效。
	time.Sleep(10 * time.Millisecond)
	writeSelfSignedPair(t, certPath, keyPath, "mail2.blue-mail.local")
	if cn := servedCommonName(t, cfg); cn != "mail2.blue-mail.local" {
		t.Fatalf("再次替换后应继续热切，实际 CN=%q", cn)
	}

	// 证书被删掉时不能抛错，继续用上一份。
	if err := os.Remove(certPath); err != nil {
		t.Fatalf("删证书: %v", err)
	}
	if cn := servedCommonName(t, cfg); cn != "mail2.blue-mail.local" {
		t.Fatalf("证书缺失时应沿用上一份，实际 CN=%q", cn)
	}
}

// 这两条覆盖一个真实的坑：crypto/tls 只在 len(Certificates)==0 或客户端发了 SNI 时
// 才调 GetCertificate。465 隐式 TLS 的邮件客户端基本不发 SNI，所以 TLS 配置里
// 预置 Certificates 会让证书热载永远失效（一直发 snakeoil）。
func TestLoadServerTLSConfigDefersToGetCertificate(t *testing.T) {
	if !snakeoilUsable() {
		t.Skip("本机没有可读的 snakeoil 证书，跳过（CI 上 runner 用户读不到 /etc/ssl/private）")
	}
	dir := t.TempDir()
	cfg, err := LoadServerTLSConfig(Config{
		TLSCertFile: filepath.Join(dir, "fullchain.pem"),
		TLSKeyFile:  filepath.Join(dir, "privkey.pem"),
	})
	if err != nil {
		t.Fatalf("LoadServerTLSConfig: %v", err)
	}
	if len(cfg.Certificates) != 0 {
		t.Fatalf("TLS 配置不应预置 Certificates（会让无 SNI 的握手跳过 GetCertificate），实际有 %d 份", len(cfg.Certificates))
	}
	if cfg.GetCertificate == nil {
		t.Fatal("TLS 配置必须设置 GetCertificate")
	}
}

func TestSubmissionTLSHandshakeWithoutSNI(t *testing.T) {
	if !snakeoilUsable() {
		t.Skip("本机没有可读的 snakeoil 证书，跳过（CI 上 runner 用户读不到 /etc/ssl/private）")
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "fullchain.pem")
	keyPath := filepath.Join(dir, "privkey.pem")
	cfg, err := LoadServerTLSConfig(Config{TLSCertFile: certPath, TLSKeyFile: keyPath})
	if err != nil {
		t.Fatalf("LoadServerTLSConfig: %v", err)
	}

	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatalf("监听: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.(*tls.Conn).Handshake()
			}(conn)
		}
	}()

	handshake := func() string {
		// 不设 ServerName：与真实邮件客户端的 465 握手一致。
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			t.Fatalf("握手: %v", err)
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0].Subject.CommonName
	}

	if cn := handshake(); cn != "localhost" {
		t.Fatalf("证书未生成时应先用 snakeoil（CN=localhost），实际 CN=%q", cn)
	}
	writeSelfSignedPair(t, certPath, keyPath, "mail.blue-mail.local")
	if cn := handshake(); cn != "mail.blue-mail.local" {
		t.Fatalf("证书落盘后无 SNI 的握手应换成新证书，实际 CN=%q", cn)
	}
}
