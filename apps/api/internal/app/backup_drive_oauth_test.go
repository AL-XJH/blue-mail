package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
	"golang.org/x/oauth2"
)

func backupDriveOAuthFixture(t *testing.T) (*App, string, string) {
	t.Helper()
	a := newTestApp(t)
	a.config().BackupSecretKey = backupTestKey
	a.config().PublicBaseURL = "https://mail.example.test"
	a.config().BackupDriveClientID = "synthetic-client"
	a.config().BackupDriveClientSecret = "synthetic-client-secret"
	record := backupDestinationRecord{Config: storage.Destination{ID: "bkd_drive", Name: "Synthetic Drive", Type: "drive", Drive: &storage.DriveConfig{}}}
	if err := a.saveBackupDestinationState(t.Context(), "", backupDestinationState{Version: 1, Items: []backupDestinationRecord{record}}); err != nil {
		t.Fatal(err)
	}
	_, raw, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return a, record.Config.ID, backupRevision(raw)
}

func testDriveCookie() *http.Cookie { return &http.Cookie{Value: "test-session"} }

func driveCallbackAdmin(t *testing.T, a *App) (string, *http.Cookie) {
	t.Helper()
	id := mustAdminUserID(t, a)
	cookie, err := a.insertSession(httptest.NewRequest("GET", "/", nil), a.db, id)
	if err != nil {
		t.Fatal(err)
	}
	return id, cookie
}

func driveAuthorizationState(t *testing.T, a *App, actor, id, revision string) (string, url.Values) {
	t.Helper()
	link, err := a.beginBackupDriveOAuth(t.Context(), actor, backupDriveSessionBinding(testDriveCookie()), id, revision)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	client, err := a.backupDriveClient(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "accounts.google.com" || q.Get("scope") != backupDriveScope || q.Get("access_type") != "offline" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("redirect_uri") != "https://mail.example.test/api/admin/backups/drive/oauth/callback" || strings.Contains(link, client.ClientSecret) {
		t.Fatal("unsafe OAuth authorization request")
	}
	return q.Get("state"), q
}

func TestBackupDriveOAuthStateIsBoundEncryptedSingleUseAndPKCE(t *testing.T) {
	a, id, revision := backupDriveOAuthFixture(t)
	value, q := driveAuthorizationState(t, a, "actor-one", id, revision)
	var stored backupDriveOAuthState
	raw, err := a.backupRead(t.Context(), backupDriveStateKey("actor-one", id), &stored)
	if err != nil || strings.Contains(raw, stored.Verifier) || strings.Contains(raw, value) || strings.Contains(raw, "synthetic-client") {
		t.Fatal("OAuth state not encrypted", err)
	}
	config, err := a.backupDriveOAuthConfig()
	if err != nil {
		t.Fatal(err)
	}
	if config.AuthCodeURL("test", oauth2.S256ChallengeOption(stored.Verifier)) == "" || q.Get("code_challenge") != oauth2.S256ChallengeFromVerifier(stored.Verifier) {
		t.Fatal("PKCE verifier not bound")
	}
	if _, _, err := a.consumeBackupDriveOAuth(t.Context(), "actor-other", backupDriveSessionBinding(testDriveCookie()), value); err == nil {
		t.Fatal("state crossed administrator session")
	}
	var successes atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if _, _, err := a.consumeBackupDriveOAuth(t.Context(), "actor-one", backupDriveSessionBinding(testDriveCookie()), value); err == nil {
				successes.Add(1)
			}
		})
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatal("single-use state replay accepted", successes.Load())
	}
	if _, _, err := a.consumeBackupDriveOAuth(t.Context(), "actor-one", backupDriveSessionBinding(testDriveCookie()), value); err == nil {
		t.Fatal("consumed state replayed")
	}
	var consumed backupDriveOAuthState
	if _, err := a.backupRead(t.Context(), backupDriveStateKey("actor-one", id), &consumed); err != nil || !consumed.Used || consumed.Verifier != "" {
		t.Fatal("verifier retained after consumption", err)
	}
}

func TestBackupDriveOAuthRefusesExpiredSupersededAndChangedTargets(t *testing.T) {
	for _, scenario := range []string{"expired", "superseded", "changed-target", "changed-client", "denied"} {
		t.Run(scenario, func(t *testing.T) {
			a, id, revision := backupDriveOAuthFixture(t)
			state, _ := driveAuthorizationState(t, a, "actor", id, revision)
			switch scenario {
			case "expired":
				now := a.now()
				a.setNow(func() time.Time { return now.Add(11 * time.Minute) })
			case "superseded":
				driveAuthorizationState(t, a, "actor", id, revision)
			case "changed-client":
				a.config().BackupDriveClientID = "another-client"
			case "changed-target":
				vault, raw, err := a.loadBackupDestinationState(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				vault.Items[0].Config.Disabled = true
				if err := a.saveBackupDestinationState(t.Context(), raw, vault); err != nil {
					t.Fatal(err)
				}
			}
			var exchanges int
			exchange := func(context.Context, *oauth2.Config, string, string) (*oauth2.Token, error) {
				exchanges++
				return nil, errBackupDriveOAuth
			}
			providerError := ""
			if scenario == "denied" {
				providerError = "untrusted-provider-error-with-private-data"
			}
			if err := a.processBackupDriveCallback(t.Context(), "actor", testDriveCookie(), state, "synthetic-code", providerError, exchange); err == nil || strings.Contains(err.Error(), "private-data") {
				t.Fatal("invalid authorization accepted or provider body exposed")
			}
			if exchanges != 0 {
				t.Fatal("invalid state reached token exchange")
			}
			if scenario == "denied" {
				if _, _, err := a.consumeBackupDriveOAuth(t.Context(), "actor", backupDriveSessionBinding(testDriveCookie()), state); err == nil {
					t.Fatal("denial left reusable state")
				}
			}
		})
	}
}

func TestBackupDriveOAuthTLSExchangeBindsVerifierAndRejectsPartialScope(t *testing.T) {
	for _, scenario := range []string{"success", "scope-missing", "scope-wrong", "refresh-missing", "provider-error"} {
		t.Run(scenario, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil {
					t.Error(err)
				}
				if r.Method != "POST" || r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "synthetic-code" || r.Form.Get("code_verifier") != "synthetic-verifier" || r.Form.Get("client_id") != "synthetic-client" || r.Form.Get("client_secret") != "synthetic-secret" || r.Form.Get("redirect_uri") != "https://mail.example.test/callback" {
					t.Error("token exchange omitted binding")
				}
				w.Header().Set("Content-Type", "application/json")
				body := map[string]any{"access_token": "synthetic-access", "refresh_token": "synthetic-refresh", "token_type": "Bearer", "expires_in": 3600, "scope": backupDriveScope}
				switch scenario {
				case "scope-missing":
					delete(body, "scope")
				case "scope-wrong":
					body["scope"] = "https://www.googleapis.com/auth/drive.metadata.readonly"
				case "refresh-missing":
					delete(body, "refresh_token")
				case "provider-error":
					w.WriteHeader(http.StatusBadRequest)
					body = map[string]any{"error": "invalid_grant", "error_description": "synthetic-secret-must-not-leak"}
				}
				json.NewEncoder(w).Encode(body)
			}))
			defer server.Close()
			config := &oauth2.Config{ClientID: "synthetic-client", ClientSecret: "synthetic-secret", RedirectURL: "https://mail.example.test/callback", Endpoint: oauth2.Endpoint{TokenURL: server.URL, AuthStyle: oauth2.AuthStyleInParams}}
			token, err := exchangeBackupDriveCode(t.Context(), config, "synthetic-code", "synthetic-verifier", server.Client())
			if scenario == "success" {
				if err != nil || token.RefreshToken != "synthetic-refresh" {
					t.Fatal("TLS exchange failed", err)
				}
			} else if err == nil || strings.Contains(err.Error(), "synthetic-secret") || token != nil {
				t.Fatal("bad grant accepted or secret exposed")
			}
		})
	}
}

func TestBackupDriveOAuthConfigRefusesInsecureOrUntrustedCallbacks(t *testing.T) {
	a, _, _ := backupDriveOAuthFixture(t)
	for _, base := range []string{"http://mail.example.test", "https://user:password@mail.example.test", "https://mail.example.test/?secret=x", "https://mail.example.test/#fragment", "https://mail.example.test/other-path"} {
		a.config().PublicBaseURL = base
		if _, err := a.backupDriveOAuthConfig(); err == nil || strings.Contains(err.Error(), "password") {
			t.Fatal("unsafe callback configuration accepted")
		}
	}
}

func TestBackupDriveOAuthCallbackRequiresInitiatingSession(t *testing.T) {
	a, id, revision := backupDriveOAuthFixture(t)
	first, second := backupLoggedInAdmin(t, a), backupLoggedInAdmin(t, a)
	var result struct{ AuthorizationURL string }
	if code := first.do("POST", "/api/admin/backups/destinations/"+id+"/drive/authorize", map[string]string{"revision": revision}, &result); code != http.StatusOK {
		t.Fatal(code)
	}
	link, err := url.Parse(result.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	state := link.Query().Get("state")
	if state == "" {
		t.Fatal("missing OAuth state")
	}
	key := backupDriveStateKey(mustAdminUserID(t, a), id)
	// Denials also consume state, without contacting the provider.
	for _, c := range []*testClient{second, first} {
		req := httptest.NewRequest("GET", "/api/admin/backups/drive/oauth/callback?error=access_denied&state="+url.QueryEscape(state), nil)
		req.AddCookie(c.cookie)
		w := httptest.NewRecorder()
		a.Router().ServeHTTP(w, req)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin?section=backups&driveOAuth=failed" {
			t.Fatalf("response %d location %q", w.Code, w.Header().Get("Location"))
		}
		var record backupDriveOAuthState
		if _, err := a.backupRead(t.Context(), key, &record); err != nil {
			t.Fatal(err)
		}
		if record.Used != (c == first) {
			t.Fatalf("initiating session=%v used=%v", c == first, record.Used)
		}
	}
}

func TestBackupDriveCallbackRechecksAdminAtCommit(t *testing.T) {
	for _, mode := range []string{"success", "logout", "demotion", "expired-state", "expired-session"} {
		t.Run(mode, func(t *testing.T) {
			a, id, revision := backupDriveOAuthFixture(t)
			stopTestWorkers(a)
			admin := backupLoggedInAdmin(t, a)
			actor := mustAdminUserID(t, a)
			now := a.now().UTC()
			a.setNow(func() time.Time { return now })
			link, err := a.beginBackupDriveOAuth(t.Context(), actor, backupDriveSessionBinding(admin.cookie), id, revision)
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(link)
			if err != nil {
				t.Fatal(err)
			}
			var created, deleted atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /token":
					json.NewEncoder(w).Encode(map[string]any{"access_token": "access", "refresh_token": "refresh", "token_type": "Bearer", "expires_in": 3600, "scope": backupDriveScope})
				case "POST /drive/v3/files":
					created.Add(1)
					var err error
					switch mode {
					case "logout":
						_, err = a.db.Exec("DELETE FROM sessions WHERE user_id=?", actor)
					case "demotion":
						_, err = a.db.Exec("UPDATE users SET role='user' WHERE id=?", actor)
					case "expired-state":
						a.setNow(func() time.Time { return now.Add(10 * time.Minute) })
					case "expired-session":
						_, err = a.db.Exec("UPDATE sessions SET expires_at=? WHERE user_id=?", messageTimestamp(now), actor)
					}
					if err != nil {
						t.Error(err)
					}
					json.NewEncoder(w).Encode(map[string]string{"id": "callback-folder"})
				case "DELETE /drive/v3/files/callback-folder":
					deleted.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			a.backupDriveOAuthClient = backupDriveTLSClient(t, server)
			req := httptest.NewRequest("GET", "/api/admin/backups/drive/oauth/callback?code=test&state="+url.QueryEscape(u.Query().Get("state")), nil)
			req.AddCookie(admin.cookie)
			w := httptest.NewRecorder()
			a.Router().ServeHTTP(w, req)
			want, cleanup := "failed", int32(1)
			if mode == "success" {
				want, cleanup = "success", 0
			}
			_, raw, err := a.loadBackupDestinationState(t.Context())
			if err != nil || w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin?section=backups&driveOAuth="+want || created.Load() != 1 || deleted.Load() != cleanup || (backupRevision(raw) != revision) != (mode == "success") {
				t.Fatalf("status=%d result=%s created=%d deleted=%d changed=%t err=%v", w.Code, w.Header().Get("Location"), created.Load(), deleted.Load(), backupRevision(raw) != revision, err)
			}
			var state backupDriveOAuthState
			if _, err := a.backupRead(t.Context(), backupDriveStateKey(actor, id), &state); err != nil || !state.Used || state.Verifier != "" {
				t.Fatal("callback state not consumed", err)
			}
		})
	}
}
