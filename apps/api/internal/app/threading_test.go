package app

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func TestMigrateMessageThreadsWithUnregisteredMail(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	// Reproduce the pre-threading schema, including valid unregistered mail.
	if _, err := db.ExecContext(ctx, `CREATE TABLE messages (
		id TEXT PRIMARY KEY, mailbox_id TEXT, message_id TEXT NOT NULL, received_at TEXT NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE system_settings (
		key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL
	)`); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		id, messageID string
		mailboxID     any
	}{
		{"unregistered", "<Orphan@example.test>", nil},
		{"missing-message-id", "", nil},
		{"registered", "<Registered@example.test>", "mailbox-1"},
	} {
		if _, err := db.ExecContext(ctx, `INSERT INTO messages (id,mailbox_id,message_id,received_at) VALUES (?,?,?,?)`,
			item.id, item.mailboxID, item.messageID, "2026-09-19T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{db: db}
	for run := 0; run < 2; run++ {
		if err := a.migrateMessageThreads(ctx); err != nil {
			t.Fatalf("migration run %d: %v", run, err)
		}
		for id, want := range map[string]string{
			"unregistered":       "orphan@example.test",
			"missing-message-id": "missing-message-id",
			"registered":         "registered@example.test",
		} {
			var got string
			if err := db.QueryRowContext(ctx, `SELECT thread_id FROM messages WHERE id=?`, id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("%s: thread_id=%q, want %q", id, got, want)
			}
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE mailbox_id IS NULL`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 2 {
			t.Fatalf("unregistered mail ownership changed: got %d NULL mailboxes", count)
		}
	}
}

func TestNormalizeMessageID(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{" <ABC@example.test> ", "abc@example.test"},
		{"bad", ""},
		{"<bad\n@example.test>", ""},
	} {
		if got := normalizeMessageID(tc.in); got != tc.want {
			t.Errorf("normalizeMessageID(%q)=%q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMessageIDList(t *testing.T) {
	got := messageIDList("<Root@example.test>  <Parent@example.test> <root@example.test>")
	if len(got) != 2 || got[0] != "root@example.test" || got[1] != "parent@example.test" {
		t.Fatalf("unexpected ids: %#v", got)
	}
	got = messageIDList("<Root@example.test>,<Parent@example.test>;<root@example.test>")
	if len(got) != 2 || got[0] != "root@example.test" || got[1] != "parent@example.test" {
		t.Fatalf("unexpected ids without whitespace: %#v", got)
	}
}

func TestResolveThreadIDReturnsLookupError(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	a := &App{db: db}
	got, err := a.resolveThreadID(context.Background(), "mailbox-1", "<message@example.test>", "", "<parent@example.test>")
	if err == nil {
		t.Fatal("expected thread lookup error")
	}
	if got != "" {
		t.Fatalf("thread id = %q on lookup error, want empty", got)
	}
}

func BenchmarkResolveThreadReference(b *testing.B) {
	a, ctx, mb := benchSeed(b, 5000)
	stopTestWorkers(a)
	for b.Loop() {
		got, err := a.resolveThreadID(ctx, mb, "<reply@example.test>", "<BENCH-4701@example.test>", "<unknown@example.test> <bench-2@example.test>")
		if err != nil || got != "thr-1175" {
			b.Fatalf("thread %q, err %v", got, err)
		}
	}
}

func TestThreadReferenceQueryPlan(t *testing.T) {
	a, ctx, mb := benchSeed(t, 500)
	stopTestWorkers(a)
	rows, err := a.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+threadReferenceQuery(databaseDriverSQLite, "?,?"), mb, "bench-120@example.test", "missing@example.test")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Log(plan)
	if !strings.Contains(strings.Join(plan, " "), "idx_messages_thread_reference") {
		t.Fatalf("missing reference index: %v", plan)
	}
	got, err := a.resolveThreadID(ctx, mb, "<reply@example.test>", "<BENCH-120@example.test>", "<bench-2@example.test>")
	if err != nil || got != "thr-30" {
		t.Fatalf("thread %q err %v", got, err)
	}
}

func TestAdjacentReferencesResolveAndRebuild(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	folder := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	parent := insertSearchProbeMessage(t, a, mb.ID, folder, "<parent@example.test>", "parent", nil, nil)
	if _, err := a.db.Exec("UPDATE messages SET thread_id='local-root' WHERE id=?", parent); err != nil {
		t.Fatal(err)
	}
	raw := []byte("From: a@example.test\r\nMessage-ID: <child@example.test>\r\nReferences: <old@example.test><Parent@example.test>\r\n\t<parent@example.test>\r\n\r\nreply")
	msg, _, err := a.parseMaildirMessage(raw, mb.Address)
	if err != nil {
		t.Fatal(err)
	}
	msg.MailboxID, msg.FolderID = mb.ID, folder
	id, err := a.insertMessage(t.Context(), msg, nil)
	if err != nil {
		t.Fatal(err)
	}
	child, err := a.messageByID(t.Context(), id, false)
	if err != nil || child.ThreadID != "local-root" {
		t.Fatalf("reply=%+v err=%v", child, err)
	}
	if got := normalizeReferencesHeader(msg.References); got != "<old@example.test> <parent@example.test>" {
		t.Errorf("rebuilt references=%q", got)
	}
	if got, err := a.resolveThreadID(t.Context(), mb.ID, "<reply@example.test>", "", "<old@example.test><parent@example.test>"); err != nil || got != "local-root" {
		t.Errorf("adjacent references resolved to %q err=%v", got, err)
	}
}

func TestMalformedMessageIDCannotClaimReferenceOrExactSearch(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	for _, header := range []string{"<parent@example.test", "parent@example.test>", "<<parent@example.test>>", "<pa rent@example.test>", "<parent@>", "<@example.test>", "<pa\x00rent@example.test>", "<a@b@c>"} {
		if got := formatMessageIDHeader(header); got != "" {
			t.Errorf("malformed header %q became %q", header, got)
		}
		insertSearchProbeMessage(t, a, mb.ID, inbox, header, "broken parent", nil, nil)
	}
	got, err := a.resolveThreadID(t.Context(), mb.ID, "<child@example.test>", "<parent@example.test>", "<root@example.test>")
	if err != nil || got != "root@example.test" {
		t.Fatalf("thread=%q err=%v", got, err)
	}
	for _, endpoint := range []string{"messages", "threads"} {
		page := getMailMessagePage(t, client, "/api/mail/"+endpoint+"?mailboxId="+mb.ID+"&headerMessageId=parent@example.test")
		if len(page.Items) != 0 {
			t.Errorf("%s matched %d malformed headers", endpoint, len(page.Items))
		}
	}
}

func TestThreadReferencesIgnoreComments(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	for _, name := range []string{"comment", "parent"} {
		id := insertSearchProbeMessage(t, a, mb.ID, inbox, "<"+name+"@example.test>", name, nil, nil)
		if _, err := a.db.Exec("UPDATE messages SET thread_id=? WHERE id=?", name+"-thread", id); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ refs, parents, wantHeader string }{
		{`<root@example.test>(forwarded by <comment@example.test> )<parent@example.test>`, "", "<root@example.test> <parent@example.test>"},
		{`<parent@example.test> (see (ignored \) ) <comment@example.test> )`, "", "<parent@example.test>"},
		{`<parent@example.test> (unclosed <comment@example.test> `, "", "<parent@example.test>"},
		{"<root@example.test>", `(from comment@example.test )<parent@example.test>`, "<root@example.test>"},
	} {
		got, err := a.resolveThreadID(t.Context(), mb.ID, "<reply@example.test>", tc.parents, tc.refs)
		if err != nil || got != "parent-thread" {
			t.Errorf("%+v thread=%q err=%v", tc, got, err)
		}
		if header := normalizeReferencesHeader(tc.refs); header != tc.wantHeader {
			t.Errorf("rebuilt references=%q want=%q", header, tc.wantHeader)
		}
	}
}

func TestThreadConflictingMessageIDsUseUnambiguousReferences(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	_, mb := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mb.ID, "Inbox", "inbox")
	add := func(header, thread string) {
		t.Helper()
		id := insertSearchProbeMessage(t, a, mb.ID, inbox, header, "parent copy", nil, nil)
		if _, err := a.db.Exec("UPDATE messages SET thread_id=? WHERE id=?", thread, id); err != nil {
			t.Fatal(err)
		}
	}
	add("<root@example.test>", "known-root")
	add("<parent@example.test>", "first-thread")
	add("<PARENT@example.test>", "second-thread")
	add("<parent@example.test>", "third-thread")
	add("<copy@example.test>", "same-thread")
	add("<COPY@example.test>", "same-thread")
	for _, order := range []string{"OFF", "ON"} {
		if _, err := a.db.Exec("PRAGMA reverse_unordered_selects=" + order); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ parent, refs, want string }{
			{"parent", "<root@example.test> <parent@example.test>", "known-root"},
			{"parent", "<missing@example.test> <parent@example.test>", "missing@example.test"},
			{"parent", "", "parent@example.test"},
			{"copy", "<root@example.test> <copy@example.test>", "same-thread"},
		} {
			raw := "From: sender@example.test\r\nMessage-ID: <" + newID("reply") + "@example.test>\r\nIn-Reply-To: <" + tc.parent + "@example.test>\r\nReferences: " + tc.refs + "\r\n\r\nreply"
			msg, _, err := a.parseMaildirMessage([]byte(raw), mb.Address)
			if err != nil {
				t.Fatal(err)
			}
			msg.MailboxID, msg.FolderID = mb.ID, inbox
			id, err := a.insertMessage(t.Context(), msg, nil)
			if err != nil {
				t.Fatal(err)
			}
			var thread string
			if err := a.db.QueryRow("SELECT thread_id FROM messages WHERE id=?", id).Scan(&thread); err != nil || thread != tc.want {
				t.Errorf("reverse=%s parent=%s refs=%q got %q want %q err=%v", order, tc.parent, tc.refs, thread, tc.want, err)
			}
		}
	}
}
