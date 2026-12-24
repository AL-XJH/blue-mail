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
	"strings"
	"testing"
	"time"
)

func TestIsLoopbackSMTPHost(t *testing.T) {
	for _, h := range []string{"127.0.0.1", "::1", "[::1]", "localhost", "LOCALHOST"} {
		if !isLoopbackSMTPHost(h) {
			t.Fatalf("expected loopback: %s", h)
		}
	}
	for _, h := range []string{"mail.alxjh.cn", "10.0.0.1", "192.168.1.5", "smtp.qq.com"} {
		if isLoopbackSMTPHost(h) {
			t.Fatalf("expected non-loopback: %s", h)
		}
	}
}

func startLocalStartTLSSMTP(t *testing.T, certDNS string) (addr, port string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: certDNS},
		DNSNames:     []string{certDNS},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, _ := x509.MarshalECPrivateKey(key)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	_, port, _ = net.SplitHostPort(ln.Addr().String())

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				write := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
				read := func() string {
					buf := make([]byte, 1024)
					_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
					n, _ := c.Read(buf)
					return string(buf[:n])
				}
				write("220 test ESMTP")
				read() // EHLO
				write("250-localhost\r\n250 STARTTLS")
				read() // STARTTLS
				write("220 go ahead")
				tlsConn := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
				if err := tlsConn.Handshake(); err != nil {
					return
				}
				write("250 OK")
				read() // EHLO again
				write("250-localhost\r\n250 OK")
				read() // MAIL FROM
				write("250 OK")
				read() // RCPT TO
				write("250 OK")
				read() // DATA
				write("354 end with .")
				read()
				write("250 OK")
				read() // QUIT
				write("221 Bye")
			}(conn)
		}
	}()
	return ln.Addr().String(), port
}

func TestSendSMTPLoopbackVerifiesCertificateByPublicHostname(t *testing.T) {
	// 证书只签给 mail.example.test（不含 127.0.0.1 IP SAN），模拟本机 Postfix 证书。
	// Go 默认校验系统根池，自签证书会被拒——这个测试反向验证：ServerName 确实用的是
	// PublicHostname 而不是 127.0.0.1（报 unknown authority 而不是 wrong host）。
	_, port := startLocalStartTLSSMTP(t, "mail.example.test")
	cfg := Config{
		SMTPHost:       "127.0.0.1",
		SMTPPort:       port,
		SMTPRequireTLS: false,
		PublicHostname: "mail.example.test",
	}
	_, err := sendSMTPWithConfig(cfg, "a@example.test", []string{"b@remote.test"}, []byte("Subject: t\r\n\r\nhi\r\n"))
	if err == nil {
		t.Fatal("expected self-signed verification error")
	}
	// 若代码拿 127.0.0.1 校验，x509 错误信息会是 "cannot validate certificate for 127.0.0.1"
	// 修好后应只报证书链不受信（unknown authority）或 host 名不匹配 mail.example.test 以外的主机。
	if contains := strings.Contains(err.Error(), "for 127.0.0.1"); contains {
		t.Fatalf("loopback TLS still validated against 127.0.0.1: %v", err)
	}
}
