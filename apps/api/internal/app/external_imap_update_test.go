package app

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestExternalIMAPAccountUpdatePreservesOmittedSettings(t *testing.T) {
	a := newExternalOAuthTestApp(t)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{"email": "admin@blue-mail.local", "password": "ChangeMe123!"}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d, want 200", code)
	}
	const accountsPath = "/api/me/external-imap-accounts"
	base := map[string]any{
		"name":     "Remote account",
		"host":     "imap.example.test",
		"port":     993,
		"tlsMode":  externalIMAPTLS,
		"username": "user@example.test",
	}
	create := cloneAnyMap(base)
	create["mailboxId"] = mailbox.ID
	create["password"] = "test-imap-password"
	create["storageMode"] = externalIMAPStorageRemote
	create["syncReadState"] = false
	create["enabled"] = false
	var created ExternalIMAPAccount
	if code := client.do("POST", accountsPath, create, &created); code != http.StatusCreated {
		t.Fatalf("create code=%d, want 201", code)
	}
	if created.StorageMode != externalIMAPStorageRemote || created.Enabled || created.SyncReadState {
		t.Fatalf("unexpected initial settings: mode=%q enabled=%t syncReadState=%t", created.StorageMode, created.Enabled, created.SyncReadState)
	}

	folders := []externalIMAPRemoteFolder{{Name: "INBOX", UIDValidity: 42}}
	a.saveExternalIMAPFolderSnapshot(t.Context(), created.ID, folders)
	if _, _, ok := a.loadExternalIMAPFolderSnapshot(t.Context(), created.ID); !ok {
		t.Fatal("folder snapshot was not saved")
	}

	updatePath := accountsPath + "/" + created.ID
	base["name"] = "Renamed account"
	var updated ExternalIMAPAccount
	if code := client.do("POST", updatePath, base, &updated); code != http.StatusOK {
		t.Fatalf("rename code=%d, want 200", code)
	}
	if updated.Name != base["name"] || updated.MailboxID != mailbox.ID {
		t.Errorf("rename returned name=%q mailbox=%q, want %q and %q", updated.Name, updated.MailboxID, base["name"], mailbox.ID)
	}
	if updated.StorageMode != externalIMAPStorageRemote || updated.Enabled || updated.SyncReadState {
		t.Errorf("rename changed settings: mode=%q enabled=%t syncReadState=%t", updated.StorageMode, updated.Enabled, updated.SyncReadState)
	}
	if saved, _, ok := a.loadExternalIMAPFolderSnapshot(t.Context(), created.ID); !ok || !slices.Equal(saved, folders) {
		t.Errorf("rename did not preserve the folder snapshot: %+v", saved)
	}

	base["storageMode"] = externalIMAPStorageLocal
	base["syncReadState"] = true
	base["enabled"] = true
	if code := client.do("POST", updatePath, base, &updated); code != http.StatusOK {
		t.Fatalf("explicit update code=%d, want 200", code)
	}
	if updated.StorageMode != externalIMAPStorageLocal || !updated.Enabled || !updated.SyncReadState {
		t.Errorf("explicit settings did not apply: mode=%q enabled=%t syncReadState=%t", updated.StorageMode, updated.Enabled, updated.SyncReadState)
	}
	if _, _, ok := a.loadExternalIMAPFolderSnapshot(t.Context(), created.ID); ok {
		t.Error("changing storage mode must invalidate the old folder snapshot")
	}
}
