package app

import (
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestExternalIMAPMetadata(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			ctx := t.Context()
			if _, err := a.db.Exec("UPDATE folders SET uid_next=0,highest_modseq=-1 WHERE id='f'"); err != nil {
				t.Fatal(err)
			}
			if _, err := a.nextIMAPMetadata(ctx, a.db, "b", "f"); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("foreign mailbox: %v", err)
			}
			if _, err := a.bumpFolderModSeq(ctx, "missing"); err == nil {
				t.Fatal("advanced missing folder")
			}
			tx, err := a.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if got, err := a.nextIMAPMetadata(ctx, tx, "a", "f"); err != nil || got != (imapMetadata{1, 1}) {
				t.Fatalf("allocation: %+v %v", got, err)
			}
			if n, err := a.bumpFolderModSeqWithDB(ctx, tx, "f"); err != nil || n != 2 {
				t.Fatalf("bump: %d %v", n, err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			const count = 12
			var wg sync.WaitGroup
			got := make([]imapMetadata, count)
			for i := range got {
				wg.Go(func() {
					meta, err := a.nextIMAPMetadata(ctx, a.db, "a", "f")
					if err != nil {
						t.Error(err)
						return
					}
					got[i] = meta
				})
			}
			wg.Wait()
			seen := map[int64]bool{}
			for _, m := range got {
				if m.UID < 1 || m.UID > count || seen[m.UID] || m.UID != m.ModSeq {
					t.Fatalf("allocations after rollback: %+v", got)
				}
				seen[m.UID] = true
			}
			if n, err := a.bumpFolderModSeq(ctx, "f"); err != nil || n != count+1 {
				t.Fatalf("bump: %d %v", n, err)
			}
			now := time.Now().UTC()
			id, err := a.insertMessage(ctx, storedMessage{MailboxID: "a", FolderID: "f", MessageUID: newID("test"), ReceivedAt: now, SentAt: now}, nil)
			if err != nil {
				t.Fatal(err)
			}
			var m imapMetadata
			if err := a.db.QueryRow("SELECT imap_uid,imap_modseq FROM messages WHERE id=?", id).Scan(&m.UID, &m.ModSeq); err != nil || m != (imapMetadata{count + 1, count + 2}) {
				t.Fatalf("inserted metadata: %+v %v", m, err)
			}
		})
	}
}

func TestExternalThreadReference(t *testing.T) {
	for _, driver := range []string{databaseDriverPostgres, databaseDriverMySQL} {
		t.Run(driver, func(t *testing.T) {
			a := labelFixture(t, driver)
			if _, err := a.db.Exec("UPDATE messages SET message_id='<Parent@example.test>',thread_id='root' WHERE id='m'"); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			id, err := a.insertMessage(t.Context(), storedMessage{MailboxID: "a", MessageUID: newID("test"), MessageID: "<reply@example.test>", InReplyTo: "<parent@example.test>", ReceivedAt: now, SentAt: now}, nil)
			if err != nil {
				t.Fatal(err)
			}
			var thread string
			if err := a.db.QueryRow("SELECT thread_id FROM messages WHERE id=?", id).Scan(&thread); err != nil || thread != "root" {
				t.Fatalf("thread %q: %v", thread, err)
			}
		})
	}
}
