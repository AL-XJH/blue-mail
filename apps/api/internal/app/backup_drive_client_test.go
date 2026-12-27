package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"blue-mail-api/internal/backup/storage"
	"golang.org/x/oauth2"
)

func TestBackupDriveClientEncryptedCRUDAndGenerationInvalidation(t *testing.T) {
	a, id, _ := backupDriveOAuthFixture(t)
	client := backupLoggedInAdmin(t, a)
	a.config().BackupDriveClientID, a.config().BackupDriveClientSecret = "", ""
	var view backupDriveClientView
	if status := client.do("GET", "/api/admin/backups/drive/client", nil, &view); status != http.StatusOK || view.Source != "none" || !view.Editable || view.Configured || view.Revision != "0" || view.RedirectURI != "https://mail.example.test/api/admin/backups/drive/oauth/callback" {
		t.Fatalf("empty client view: status=%d view=%+v", status, view)
	}
	request := map[string]string{"revision": view.Revision, "clientId": "synthetic-db-client", "clientSecret": "synthetic-db-secret"}
	var response map[string]bool
	if status := client.do("POST", "/api/admin/backups/drive/client", request, &response); status != http.StatusOK || !response["ok"] {
		t.Fatalf("save database client: %d", status)
	}
	if status := client.do("GET", "/api/admin/backups/drive/client", nil, &view); status != http.StatusOK || view.Source != "database" || !view.Configured || !view.Editable || !view.ClientSecretSet || view.ClientID != request["clientId"] {
		t.Fatalf("saved client view: status=%d view=%+v", status, view)
	}
	encoded, _ := json.Marshal(view)
	if strings.Contains(string(encoded), "synthetic-db-secret") {
		t.Fatal("Drive client GET exposed secret")
	}
	var persisted backupDriveClientSecret
	raw, err := a.backupRead(t.Context(), backupDriveClientSetting, &persisted)
	if err != nil || strings.Contains(raw, "synthetic-db-secret") || persisted.ClientSecret != request["clientSecret"] || !backupDriveClientGenerationPattern.MatchString(persisted.Generation) {
		t.Fatal("OAuth setting was not encrypted", err)
	}

	a.config().BackupDriveClientID = "synthetic-old-client"
	a.config().BackupDriveClientSecret = "synthetic-old-secret"
	state, _ := driveAuthorizationState(t, a, "rotation-actor", id, backupRevision(func() string {
		_, v, e := a.loadBackupDestinationState(t.Context())
		if e != nil {
			t.Fatal(e)
		}
		return v
	}()))
	var before backupDriveOAuthState
	if _, err := a.backupRead(t.Context(), backupDriveStateKey("rotation-actor", id), &before); err != nil {
		t.Fatal(err)
	}
	a.config().BackupDriveClientID = ""
	a.config().BackupDriveClientSecret = ""
	current, err := a.backupDriveClient(t.Context())
	if err != nil || current.Source != "database" {
		t.Fatal("database client not effective", err)
	}
	newState := backupDriveClientSecret{Version: 1, ClientID: "synthetic-new-client", ClientSecret: "synthetic-new-secret", Generation: newID("bdc")}
	if err := a.backupCAS(t.Context(), a.db, backupDriveClientSetting, raw, newState); err != nil {
		t.Fatal(err)
	}
	var exchanges atomic.Int32
	err = a.processBackupDriveCallback(t.Context(), "rotation-actor", testDriveCookie(), state, "synthetic-code", "", func(context.Context, *oauth2.Config, string, string) (*oauth2.Token, error) {
		exchanges.Add(1)
		return nil, errors.New("must not exchange")
	})
	if err == nil || exchanges.Load() != 0 {
		t.Fatal("old callback reached provider after client rotation", err, exchanges.Load())
	}
}

func TestBackupDriveClientValidationAndEnvironmentLock(t *testing.T) {
	a, id, _ := backupDriveOAuthFixture(t)
	client := backupLoggedInAdmin(t, a)
	var view backupDriveClientView
	var out map[string]any
	if status := client.do("GET", "/api/admin/backups/drive/client", nil, &view); status != 200 || view.Source != "environment" || !view.Configured || view.Editable {
		t.Fatal("environment client precedence", status, view)
	}
	a.config().BackupDriveClientSecret = ""
	if status := client.do("GET", "/api/admin/backups/drive/client", nil, &view); status != 200 || view.Source != "environment" || view.Configured || view.Editable {
		t.Fatal("partial environment not locked", status, view)
	}
	if status := client.do("POST", "/api/admin/backups/drive/client", map[string]string{"revision": "environment", "clientId": "db-client", "clientSecret": "db-secret"}, &out); status != http.StatusConflict {
		t.Fatal("partial environment was overridden", status)
	}

	a.config().BackupDriveClientID, a.config().BackupDriveClientSecret = "", ""
	if err := a.saveBackupDriveClient(t.Context(), "0", "synthetic-client", "synthetic-secret"); err != nil {
		t.Fatal(err)
	}
	var stored backupDriveClientSecret
	raw, err := a.backupRead(t.Context(), backupDriveClientSetting, &stored)
	if err != nil {
		t.Fatal(err)
	}
	revision := backupRevision(raw)
	for _, bad := range []struct{ id, secret string }{{" changed", "new-secret"}, {"changed", ""}, {"client", "secret\n"}, {"bad\x00client", "new"}, {"client", "   "}} {
		if err := a.saveBackupDriveClient(t.Context(), revision, bad.id, bad.secret); err == nil {
			t.Fatal("invalid/partial client update accepted")
		}
	}
	if err := a.saveBackupDriveClient(t.Context(), "stale", "changed", "new-secret"); !errors.Is(err, errBackupDriveClientConflict) {
		t.Fatal("stale revision accepted", err)
	}
	if err := a.saveBackupDriveClient(t.Context(), revision, "synthetic-client", ""); err != nil {
		t.Fatal("blank same-client secret did not retain existing secret", err)
	}
	var after backupDriveClientSecret
	if _, err := a.backupRead(t.Context(), backupDriveClientSetting, &after); err != nil || after.ClientSecret != stored.ClientSecret || after.Generation != stored.Generation {
		t.Fatal("same-client blank secret changed grant generation", err)
	}
	_ = id
}

func TestBackupDriveClientRouteAuthorizationAndMasterKey(t *testing.T) {
	a := newTestApp(t)
	a.config().BackupSecretKey = ""
	a.config().PublicBaseURL = "https://mail.example.test"
	admin := backupLoggedInAdmin(t, a)
	server := admin.server
	var out map[string]any
	if status := admin.do("GET", "/api/admin/backups/drive/client", nil, &out); status != http.StatusServiceUnavailable {
		t.Fatal("missing encryption key exposed editable database config", status)
	}
	if status := admin.do("POST", "/api/admin/backups/drive/client", map[string]string{"revision": "0", "clientId": "synthetic", "clientSecret": "synthetic"}, &out); status != http.StatusServiceUnavailable {
		t.Fatal("missing encryption key stored OAuth secret", status)
	}
	a.config().BackupSecretKey = backupTestKey
	group := createAssignableGroup(t, admin, "synthetic Drive operator", []string{PermissionSettingsView, PermissionSettingsUpdate})
	var user AdminUser
	if status := admin.do("POST", "/api/admin/users", map[string]any{"email": "drive-ops@example.test", "displayName": "Synthetic Drive operator", "role": "user", "password": "SyntheticDrive123!", "permissionGroupIds": []string{group.ID}}, &user); status != http.StatusCreated {
		t.Fatal(status)
	}
	operator := &testClient{t: t, server: server}
	if status := operator.do("POST", "/api/auth/login", map[string]string{"email": user.Email, "password": "SyntheticDrive123!"}, &out); status != 200 {
		t.Fatal(status)
	}
	if status := operator.do("GET", "/api/admin/backups/drive/client", nil, &out); status != http.StatusForbidden {
		t.Fatal("settings operator could read Drive OAuth status", status)
	}
	if status := operator.do("POST", "/api/admin/backups/drive/client", map[string]string{"revision": "0", "clientId": "synthetic", "clientSecret": "synthetic"}, &out); status != http.StatusForbidden {
		t.Fatal("settings operator could set Drive OAuth", status)
	}
	token := createTestAPIToken(t, admin, "synthetic Drive token")
	for _, denied := range []*testClient{{t: t, server: server}, {t: t, server: server, bearer: token}} {
		for _, method := range []string{"GET", "POST"} {
			if status := denied.do(method, "/api/admin/backups/drive/client", map[string]string{"revision": "0", "clientId": "synthetic", "clientSecret": "synthetic"}, &out); status != http.StatusUnauthorized && status != http.StatusForbidden {
				t.Fatal("non-session reached Drive client route", status)
			}
		}
	}
	if status := admin.do("POST", "/api/admin/backups/drive/client", map[string]string{"revision": "0", "clientId": "synthetic", "clientSecret": "synthetic", "endpoint": "https://synthetic-secret-do-not-echo.invalid"}, &out); status != http.StatusBadRequest || strings.Contains(jsonEncode(out), "synthetic-secret-do-not-echo") {
		t.Fatal("unknown configuration field accepted or echoed", status)
	}
}

func TestBackupDriveClientRotationDuringCallbackAndRefreshRejectsStaleResults(t *testing.T) {
	for _, phase := range []string{"before-callback", "during-exchange", "during-refresh"} {
		t.Run(phase, func(t *testing.T) {
			a, id, revision := backupDriveOAuthFixture(t)
			a.config().BackupDriveClientID, a.config().BackupDriveClientSecret = "", ""
			if err := a.saveBackupDriveClient(t.Context(), "0", "synthetic-database-client", "synthetic-original-secret"); err != nil {
				t.Fatal(err)
			}
			config, gen, err := a.backupDriveOAuthConfigFor(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			rotate := func() {
				view, err := a.backupDriveClient(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if err := a.saveBackupDriveClient(t.Context(), view.Revision, config.ClientID, "synthetic-rotated-secret"); err != nil {
					t.Fatal(err)
				}
			}
			var networkCalls atomic.Int32
			if phase == "during-refresh" {
				vault, raw, err := a.loadBackupDestinationState(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				vault.Items[0].Config.Drive.FolderID = "synthetic-folder"
				vault.Items[0].Credentials.DriveClientID = config.ClientID
				vault.Items[0].Credentials.DriveClientGeneration = gen
				vault.Items[0].Credentials.DriveAuthID = "synthetic-grant"
				vault.Items[0].Credentials.DriveRefreshToken = "synthetic-refresh"
				vault.Items[0].Credentials.DriveAccessToken = "old-access"
				if err := a.saveBackupDestinationState(t.Context(), raw, vault); err != nil {
					t.Fatal(err)
				}
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					networkCalls.Add(1)
					rotate()
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(map[string]any{"access_token": "late-token-must-not-save", "refresh_token": "rotated-refresh-must-not-save", "token_type": "Bearer", "expires_in": 3600, "scope": backupDriveScope})
				}))
				defer server.Close()
				a.backupDriveOAuthClient = backupDriveTLSClient(t, server)
				if token, err := a.backupDriveToken(t.Context(), id); err == nil || token != "" || networkCalls.Load() != 1 {
					t.Fatal("client secret rotation returned stale refreshed token", err, networkCalls.Load())
				}
				current, _, err := a.loadBackupDestinationState(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if current.Items[0].Credentials.DriveAccessToken != "old-access" || current.Items[0].Credentials.DriveRefreshToken != "synthetic-refresh" {
					t.Fatal("stale refreshed credentials persisted")
				}
				if token, err := a.backupDriveToken(t.Context(), id); err == nil || token != "" || networkCalls.Load() != 1 {
					t.Fatal("stale stored generation made another provider request")
				}
				return
			}
			link, err := a.beginBackupDriveOAuth(t.Context(), "same-client-rotation", backupDriveSessionBinding(testDriveCookie()), id, revision)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := url.Parse(link)
			if err != nil || parsed.Query().Get("client_id") != config.ClientID || parsed.Query().Get("code_challenge_method") != "S256" || strings.Contains(link, config.ClientSecret) {
				t.Fatal("database client did not generate a safe bound authorization URL", err)
			}
			state := parsed.Query().Get("state")
			if phase == "before-callback" {
				rotate()
			}
			a.backupDriveOAuthClient = &http.Client{Transport: backupDriveTestTransport(func(*http.Request) (*http.Response, error) {
				networkCalls.Add(1)
				return nil, errors.New("unexpected folder network")
			})}
			var exchanges atomic.Int32
			err = a.processBackupDriveCallback(t.Context(), "same-client-rotation", testDriveCookie(), state, "synthetic-code", "", func(context.Context, *oauth2.Config, string, string) (*oauth2.Token, error) {
				exchanges.Add(1)
				rotate()
				return (&oauth2.Token{AccessToken: "late-token-must-not-bind", RefreshToken: "synthetic-refresh", TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}).WithExtra(map[string]any{"scope": backupDriveScope}), nil
			})
			if err == nil || networkCalls.Load() != 0 || phase == "before-callback" && exchanges.Load() != 0 || phase == "during-exchange" && exchanges.Load() != 1 {
				t.Fatal("rotated callback bound token or contacted folder endpoint", err, networkCalls.Load(), exchanges.Load())
			}
			current, _, err := a.loadBackupDestinationState(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if current.Items[0].Credentials.DriveRefreshToken != "" || current.Items[0].Config.Drive.FolderID != "" {
				t.Fatal("rotated OAuth callback changed destination")
			}
		})
	}
}

func TestBackupDriveClientDatabaseConfigurationCompletesOAuthAndRefreshTLS(t *testing.T) {
	a, id, revision := backupDriveOAuthFixture(t)
	a.config().BackupDriveClientID, a.config().BackupDriveClientSecret = "", ""
	if err := a.saveBackupDriveClient(t.Context(), "0", "database-positive-client", "database-positive-secret"); err != nil {
		t.Fatal(err)
	}
	var folderCalls, refreshCalls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/drive/v3/files":
			folderCalls.Add(1)
			if r.Host != "www.googleapis.com" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer initial-database-access" {
				t.Error("unsafe folder creation request")
			}
			json.NewEncoder(w).Encode(map[string]string{"id": "database-positive-folder"})
		case "/token":
			refreshCalls.Add(1)
			if r.ParseForm() != nil || r.Host != "oauth2.googleapis.com" || r.Method != "POST" || r.Form.Get("client_id") != "database-positive-client" || r.Form.Get("client_secret") != "database-positive-secret" || r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "database-positive-refresh" {
				t.Error("database client/secret not applied to refresh")
			}
			json.NewEncoder(w).Encode(map[string]any{"access_token": "refreshed-database-access", "refresh_token": "rotated-database-refresh", "token_type": "Bearer", "expires_in": 3600, "scope": backupDriveScope})
		default:
			t.Error("unexpected Google API path")
			http.Error(w, "unexpected", 404)
		}
	}))
	defer server.Close()
	a.backupDriveOAuthClient = backupDriveTLSClient(t, server)
	actor, cookie := driveCallbackAdmin(t, a)
	link, err := a.beginBackupDriveOAuth(t.Context(), actor, backupDriveSessionBinding(cookie), id, revision)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link)
	if err != nil || parsed.Query().Get("client_id") != "database-positive-client" || parsed.Query().Get("code_challenge_method") != "S256" {
		t.Fatal("database OAuth URL missing client or PKCE", err)
	}
	err = a.processBackupDriveCallback(t.Context(), actor, cookie, parsed.Query().Get("state"), "synthetic-code", "", func(_ context.Context, c *oauth2.Config, code, verifier string) (*oauth2.Token, error) {
		if c.ClientID != "database-positive-client" || c.ClientSecret != "database-positive-secret" || code != "synthetic-code" || verifier == "" {
			t.Fatal("database client was not used for authorization-code exchange")
		}
		return (&oauth2.Token{AccessToken: "initial-database-access", RefreshToken: "database-positive-refresh", TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}).WithExtra(map[string]any{"scope": backupDriveScope}), nil
	})
	if err != nil || folderCalls.Load() != 1 {
		t.Fatal("database-backed OAuth failed", err, folderCalls.Load())
	}
	vault, raw, err := a.loadBackupDestinationState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	bound := vault.Items[0]
	if bound.Credentials.DriveClientID != "database-positive-client" || bound.Credentials.DriveClientGeneration == "" || bound.Config.Drive.FolderID != "database-positive-folder" || strings.Contains(raw, "database-positive-refresh") {
		t.Fatal("database OAuth binding missing or plaintext")
	}
	fingerprint := backupTargetFingerprint(bound)
	if token, err := a.backupDriveToken(t.Context(), id, fingerprint); err != nil || token != "refreshed-database-access" || refreshCalls.Load() != 1 {
		t.Fatal("database-backed token refresh failed", err, refreshCalls.Load())
	}
	after, _, err := a.loadBackupDestinationState(t.Context())
	if err != nil || after.Items[0].Credentials.DriveRefreshToken != "rotated-database-refresh" || backupTargetFingerprint(after.Items[0]) != fingerprint {
		t.Fatal("refresh lost binding or changed authorization fingerprint", err)
	}
}

func TestBackupDriveRotationFencesAdmission(t *testing.T) {
	ctx := t.Context()
	a, ids := backupDriveRefreshFixture(t)
	stopTestWorkers(a)
	admin := backupLoggedInAdmin(t, a)
	if !backupList(t, admin).Items[0].CredentialsSet {
		t.Fatal("legacy environment binding unavailable")
	}
	drives, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entry, _, _ := backupJobFixture(t, a)
	_, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(c *Config) { c.BackupDriveClientID = ""; c.BackupDriveClientSecret = "" })
	clientID := drives.Items[0].Credentials.DriveClientID
	if err := a.saveBackupDriveClient(ctx, "0", clientID, "original"); err != nil {
		t.Fatal(err)
	}
	client, err := a.backupDriveClient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	drives.Items[0].Credentials.DriveClientGeneration = client.Generation
	if err := a.saveBackupDestinationState(ctx, raw, drives); err != nil {
		t.Fatal(err)
	}
	list := backupList(t, admin)
	if !list.Items[0].CredentialsSet || list.Items[1].CredentialsSet {
		t.Fatal("database client must match the saved generation")
	}
	id := ids[0]
	upload := func(request string) backupJob {
		t.Helper()
		job, err := a.enqueueBackupUpload(ctx, "actor", request, entry.ID, []string{id})
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	claim := func() *backupLease {
		t.Helper()
		lease, err := a.claimBackupUpload(ctx)
		if err != nil || lease == nil {
			t.Fatal("claim", err)
		}
		return lease
	}
	source := upload("drive-rotation-restore")
	now := a.now().UTC()
	if err := a.finishBackupUpload(ctx, *claim(), []storage.Result{{DestinationID: id, State: "succeeded", CompletedAt: &now, ObjectKey: "synthetic-object"}}, ""); err != nil {
		t.Fatal(err)
	}
	selection := backupRestoreSelection{SourceJobID: source.ID, DestinationID: id, ExpectedSHA256: entry.SHA256, DestinationsRevision: list.Revision}
	root := privateBackupTestDir(t)
	if _, err := a.checkBackupRestore(ctx, root, selection); err != nil {
		t.Fatal(err)
	}
	failed := upload("drive-rotation-resume")
	lease := claim()
	store := backupTransferStore{app: a, lease: *lease}
	if err := store.Save(ctx, id, storage.Checkpoint{Version: 1, Type: "drive", SHA256: entry.SHA256, Bytes: entry.Bytes, Phase: "uploading", Offset: 1}); err != nil {
		t.Fatal(err)
	}
	if err := a.finishBackupUpload(ctx, *lease, nil, "upload_failed"); err != nil {
		t.Fatal(err)
	}
	failed, _, err = a.backupReadJob(ctx, failed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.checkBackupResume(ctx, failed, list.Revision); err != nil {
		t.Fatal(err)
	}
	active := upload("drive-rotation-active")
	lease = claim()
	store = backupTransferStore{app: a, lease: *lease}
	if _, err := store.Load(ctx, id); err != nil {
		t.Fatal("valid Drive transfer refused", err)
	}
	worker := interleaveBeforeTransaction(t, a, func() {
		if err := a.saveBackupDriveClient(ctx, client.Revision, clientID, "rotated"); err != nil {
			t.Fatal(err)
		}
	})
	discovery := backupDiscoveryRequest{DestinationID: id, DestinationsRevision: list.Revision, RequestID: "drive-rotation-discovery"}
	if _, err := worker.enqueueBackupDiscovery(ctx, "actor", discovery); !errors.Is(err, errBackupConflict) {
		t.Fatalf("rotation during admission: %v", err)
	}
	if current := backupList(t, admin); current.Revision != list.Revision || current.Items[0].CredentialsSet {
		t.Fatal("stale grant reported as usable")
	}
	if _, err := store.Load(ctx, id); !errors.Is(err, errBackupConflict) {
		t.Error("transfer allowed after client rotation", err)
	}
	if err := a.guardBackupRecoveryIndex(ctx, *lease, active.Targets[0]); !errors.Is(err, errBackupConflict) {
		t.Error("index publication allowed after client rotation", err)
	}
	if err := a.finishBackupUpload(ctx, *lease, nil, "upload_failed"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.enqueueBackupDiscovery(ctx, "actor", discovery); !errors.Is(err, errBackupAuth) {
		t.Fatalf("discover: %v", err)
	}
	if _, err := a.enqueueBackupUpload(ctx, "actor", "drive-rotation-upload", entry.ID, []string{id}); !errors.Is(err, errBackupAuth) {
		t.Fatalf("upload: %v", err)
	}
	if _, err := a.checkBackupRestore(ctx, root, selection); !errors.Is(err, errBackupRestoreSource) {
		t.Fatalf("restore: %v", err)
	}
	if _, err := a.resumeBackupUpload(ctx, failed.ID, "actor", list.Revision); !errors.Is(err, errBackupResume) {
		t.Fatalf("resume: %v", err)
	}
	if err := a.saveBackupSchedule(ctx, id, backupScheduleRequest{Revision: "0", DestinationsRevision: list.Revision, Enabled: true, Time: "10:00", Timezone: "UTC"}); !errors.Is(err, errBackupAuth) {
		t.Fatalf("schedule: %v", err)
	}
	registry, _, err := a.backupRegistry(ctx)
	if err != nil || registry.Active != nil || len(registry.Pending) != 0 {
		t.Fatal("stale requests changed queue", err)
	}
}

// Bind a test grant to the database client so changing just the client secret
// invalidates the grant without changing the destination ciphertext.
func bindTestDriveClient(t *testing.T, a *App, drives backupDestinationState) func() {
	t.Helper()
	ctx := t.Context()
	a.updateConfig(func(c *Config) { c.BackupDriveClientID = ""; c.BackupDriveClientSecret = "" })
	id := drives.Items[0].Credentials.DriveClientID
	if err := a.saveBackupDriveClient(ctx, "0", id, "original"); err != nil {
		t.Fatal(err)
	}
	client, err := a.backupDriveClient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range drives.Items {
		drives.Items[i].Credentials.DriveClientGeneration = client.Generation
	}
	_, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.saveBackupDestinationState(ctx, raw, drives); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := a.saveBackupDriveClient(ctx, client.Revision, id, "rotated"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBackupDiscoveryRejectsClientRotationDuringPublish(t *testing.T) {
	a, ids := backupDriveRefreshFixture(t)
	stopTestWorkers(a)
	ctx := t.Context()
	drives, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rotate := bindTestDriveClient(t, a, drives)
	_, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	job, err := a.enqueueBackupDiscovery(ctx, "actor", backupDiscoveryRequest{DestinationID: ids[0], DestinationsRevision: backupRevision(raw), RequestID: "rotation-during-discovery"})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := a.claimBackupUpload(ctx)
	if err != nil || lease == nil {
		t.Fatal("claim", err)
	}
	worker := interleaveBeforeTransaction(t, a, rotate)
	if err := worker.publishBackupDiscovery(ctx, *lease, []storage.RecoveryIndexEntry{{ObjectKey: "synthetic-object"}}); !errors.Is(err, errBackupConflict) {
		t.Fatalf("publication after rotation: %v", err)
	}
	stored, _, err := a.backupReadJob(ctx, job.ID)
	if err != nil || stored.Discovery.Ready || stored.Discovery.Pages != 0 {
		t.Fatal("published stale inventory", err)
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM system_settings WHERE key=?", backupDiscoveryPageKey(job.ID, 0)).Scan(&count); err != nil || count != 0 {
		t.Fatalf("published pages=%d err=%v", count, err)
	}
}
