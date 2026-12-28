package acmedns

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestIssueWildcardUsesBaseNameForDNSChallenge(t *testing.T) {
	const base, domain = "example.test", "*.example.test"
	var accepted, presented, removed atomic.Bool
	var certPEM atomic.Pointer[[]byte]
	ca := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := "http://" + r.Host
		w.Header().Set("Replay-Nonce", "a-valid-nonce")
		reply := func(value any) { _ = json.NewEncoder(w).Encode(value) }
		decodePayload := func(value any) bool {
			var jws struct{ Payload string }
			if err := json.NewDecoder(r.Body).Decode(&jws); err != nil {
				t.Error(err)
				return false
			}
			decoded, err := base64.RawURLEncoding.DecodeString(jws.Payload)
			if err == nil {
				err = json.Unmarshal(decoded, value)
			}
			if err != nil {
				t.Error(err)
				return false
			}
			return true
		}
		switch r.URL.Path {
		case "/directory":
			reply(map[string]string{"newAccount": origin + "/account", "newNonce": origin + "/nonce", "newOrder": origin + "/new-order"})
		case "/nonce":
			w.WriteHeader(http.StatusNoContent)
		case "/account":
			w.Header().Set("Location", origin+"/account/1")
			w.WriteHeader(http.StatusCreated)
			reply(map[string]string{"status": "valid"})
		case "/new-order":
			var order struct {
				Identifiers []struct{ Type, Value string }
			}
			if !decodePayload(&order) || len(order.Identifiers) != 1 || order.Identifiers[0].Type != "dns" || order.Identifiers[0].Value != domain {
				t.Error("order did not request wildcard identifier")
				w.WriteHeader(400)
				return
			}
			w.Header().Set("Location", origin+"/order/1")
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{"status": "pending", "finalize": origin + "/finalize", "authorizations": []string{origin + "/authz"}})
		case "/authz":
			status := "pending"
			if accepted.Load() {
				status = "valid"
			}
			reply(map[string]any{"status": status, "identifier": map[string]string{"type": "dns", "value": base}, "wildcard": true, "challenges": []map[string]string{{"type": "dns-01", "url": origin + "/challenge", "token": "example-token", "status": status}}})
		case "/challenge":
			if !presented.Load() {
				t.Error("accepted without a challenge TXT record")
				w.WriteHeader(400)
				return
			}
			accepted.Store(true)
			reply(map[string]string{"type": "dns-01", "url": origin + "/challenge", "status": "processing"})
		case "/order/1":
			reply(map[string]string{"status": "ready", "finalize": origin + "/finalize"})
		case "/finalize":
			var request struct{ CSR string }
			if !decodePayload(&request) {
				w.WriteHeader(400)
				return
			}
			der, _ := base64.RawURLEncoding.DecodeString(request.CSR)
			csr, err := x509.ParseCertificateRequest(der)
			if err != nil || len(csr.DNSNames) != 1 || csr.DNSNames[0] != domain {
				t.Error("CSR did not request wildcard SAN", err)
				w.WriteHeader(400)
				return
			}
			now := time.Now()
			template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: csr.DNSNames, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour)}
			// Sign the public key from the CSR with a temporary CA key.
			signTestACMECert(t, w, template, csr, &certPEM, reply, origin)
		case "/cert":
			if cert := certPEM.Load(); cert != nil {
				_, _ = w.Write(*cert)
			} else {
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer ca.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := issueWithDNSProvider(ctx, Options{Domain: domain, Email: "admin@example.test", DirectoryURL: ca.URL + "/directory"}, func(string, string) (dnsProvider, error) {
		return testDNSPresenter(func(_ context.Context, name, value string) (func(context.Context) error, error) {
			if name != base || value == "" {
				t.Errorf("unexpected DNS challenge name %q", name)
			}
			presented.Store(true)
			return func(context.Context) error { removed.Store(true); return nil }, nil
		}), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(result.CertificatePEM)
	if block == nil {
		t.Fatal("missing certificate")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil || leaf.VerifyHostname("mail."+base) != nil || !removed.Load() {
		t.Fatal("wildcard certificate or challenge cleanup missing", err)
	}
}

type testDNSPresenter func(context.Context, string, string) (func(context.Context) error, error)

func (f testDNSPresenter) present(ctx context.Context, domain, value string) (func(context.Context) error, error) {
	return f(ctx, domain, value)
}

func signTestACMECert(t *testing.T, w http.ResponseWriter, template *x509.Certificate, csr *x509.CertificateRequest, certPEM *atomic.Pointer[[]byte], reply func(any), origin string) {
	t.Helper()
	key, _, err := accountKeyFromPEM(nil)
	if err != nil {
		t.Error(err)
		w.WriteHeader(500)
		return
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, csr.PublicKey, key)
	if err != nil {
		t.Error(err)
		w.WriteHeader(500)
		return
	}
	encoded := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	certPEM.Store(&encoded)
	reply(map[string]string{"status": "valid", "certificate": origin + "/cert"})
}
