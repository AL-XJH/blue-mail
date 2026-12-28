package app

import (
	"net/http"
	"slices"
	"testing"
)

func TestLane9InviteRegistrationRollsBackFolderProvisioning(t *testing.T) {
	a, admin, _ := newAdminPaginationTest(t)
	enableInviteRegistration(t, admin)
	group := createAssignableGroup(t, admin, "Invite mailbox provisioning", []string{PermissionMailAccess, PermissionMailRead})
	invite := createLane9RegistrationInvite(t, admin, 1, group.ID)
	const local = "folder-retry"
	const email = local + "@example.test"
	domain := mustDefaultDomainID(t, a)
	payload := map[string]string{
		"email": email, "password": "RegistrationFixture123!", "inviteCode": invite.Code,
		"domainId": domain, "localPart": local,
	}
	ctx := t.Context()
	readUIDValidity := func() int64 {
		t.Helper()
		var value int64
		if err := a.db.QueryRowContext(ctx, "SELECT CAST(value AS INTEGER) FROM system_settings WHERE key='imap.uid_validity'").Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	beforeUID := readUIDValidity()
	type counts struct{ uses, users, memberships, mailboxes, events, folders, sessions int }
	assertCounts := func(want counts) {
		t.Helper()
		var got counts
		err := a.db.QueryRowContext(ctx, `WITH account AS (SELECT id FROM users WHERE email=?),
			box AS (SELECT id FROM mailboxes WHERE domain_id=? AND local_part=?)
			SELECT used_count,(SELECT COUNT(*) FROM account),
			(SELECT COUNT(*) FROM user_permission_groups WHERE user_id IN (SELECT id FROM account)),
			(SELECT COUNT(*) FROM box),
			(SELECT COUNT(*) FROM mailbox_creation_events WHERE mailbox_id IN (SELECT id FROM box) OR user_id IN (SELECT id FROM account)),
			(SELECT COUNT(*) FROM folders WHERE mailbox_id IN (SELECT id FROM box)),
			(SELECT COUNT(*) FROM sessions WHERE user_id IN (SELECT id FROM account))
			FROM registration_invites WHERE id=?`, email, domain, local, invite.ID).
			Scan(&got.uses, &got.users, &got.memberships, &got.mailboxes, &got.events, &got.folders, &got.sessions)
		if err != nil || got != want {
			t.Fatalf("registration records: got %+v want %+v err=%v", got, want, err)
		}
	}
	// FAIL leaves earlier rows from the same statement in the transaction.
	// The application must roll back even after provisioning has begun.
	if _, err := a.db.ExecContext(ctx, `CREATE TRIGGER lane9_fail_trash_provisioning BEFORE INSERT ON folders
		WHEN NEW.role='trash' AND EXISTS (SELECT 1 FROM mailboxes WHERE id=NEW.mailbox_id AND local_part='folder-retry')
		BEGIN SELECT RAISE(FAIL,'synthetic folder write failure'); END`); err != nil {
		t.Fatal(err)
	}
	client := &testClient{t: t, server: admin.server}
	if status := client.do(http.MethodPost, "/api/auth/register", payload, nil); status != http.StatusInternalServerError || client.cookie != nil {
		t.Fatalf("failed registration: status=%d session=%t", status, client.cookie != nil)
	}
	assertCounts(counts{})
	if got := readUIDValidity(); got != beforeUID {
		t.Fatalf("failed registration changed the UIDVALIDITY high-water mark: got %d want %d", got, beforeUID)
	}

	if _, err := a.db.ExecContext(ctx, "DROP TRIGGER lane9_fail_trash_provisioning"); err != nil {
		t.Fatal(err)
	}
	var registered struct{ User User }
	if status := client.do(http.MethodPost, "/api/auth/register", payload, &registered); status != http.StatusCreated || client.cookie == nil {
		t.Fatalf("registration retry: status=%d session=%t", status, client.cookie != nil)
	}
	assertCounts(counts{uses: 1, users: 1, memberships: 1, mailboxes: 1, events: 1, folders: 6, sessions: 1})
	var me struct{ User User }
	if status := client.do(http.MethodGet, "/api/me", nil, &me); status != http.StatusOK || me.User.ID != registered.User.ID || !slices.Equal(me.User.PermissionGroupIDs, []string{group.ID}) {
		t.Fatalf("retried session: status=%d same user=%t groups=%v", status, me.User.ID == registered.User.ID, me.User.PermissionGroupIDs)
	}
	var mailboxes struct{ Items []Mailbox }
	if status := client.do(http.MethodGet, "/api/mail/mailboxes", nil, &mailboxes); status != http.StatusOK || len(mailboxes.Items) != 1 || mailboxes.Items[0].LocalPart != local {
		t.Fatalf("retried mailbox: status=%d count=%d", status, len(mailboxes.Items))
	}
	var folderPage struct{ Items []MailFolder }
	if status := client.do(http.MethodGet, "/api/mail/folders?mailboxId="+mailboxes.Items[0].ID, nil, &folderPage); status != http.StatusOK {
		t.Fatalf("retried folder listing: status=%d", status)
	}
	uid := readUIDValidity()
	if uid <= beforeUID {
		t.Fatalf("retry did not allocate a new UIDVALIDITY: got %d previous %d", uid, beforeUID)
	}
	var roles []string
	for _, folder := range folderPage.Items {
		roles = append(roles, folder.Role)
		if folder.UIDValidity != uid || folder.UIDNext != 1 || folder.HighestModSeq != 1 || folder.TotalCount != 0 {
			t.Errorf("unexpected initial folder metadata: %+v", folder)
		}
	}
	slices.Sort(roles)
	if want := []string{"archive", "drafts", "inbox", "sent", "spam", "trash"}; !slices.Equal(roles, want) {
		t.Errorf("folder roles after retry: got %v want %v", roles, want)
	}
}
