package app

import (
	"database/sql"
	"fmt"
	"reflect"
	"testing"
)

func newMaildirMailboxReadApp(t testing.TB, count int) *App {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`
		CREATE TABLE domains(id TEXT PRIMARY KEY, name TEXT, status TEXT);
		CREATE TABLE mailboxes(id TEXT PRIMARY KEY, address TEXT, local_part TEXT, domain_id TEXT, status TEXT);
		INSERT INTO domains VALUES('domain','example.test','active');
	`); err != nil {
		t.Fatal(err)
	}
	if count > 0 {
		if _, err := db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<?)
			INSERT INTO mailboxes SELECT printf('box-%05d',i), printf('user%05d@example.test',i),
			printf('user%05d',i), 'domain', 'active' FROM seq`, count); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{db: db}
	a.cfgPtr.Store(&Config{DBDriver: databaseDriverSQLite})
	return a
}

func TestMaildirMailboxReadsReflectCurrentRows(t *testing.T) {
	a := newMaildirMailboxReadApp(t, 40)
	read := func(want int) []maildirMailbox {
		t.Helper()
		got, err := a.maildirMailboxes(t.Context())
		if err != nil || len(got) != want {
			t.Fatalf("mailboxes=%d want=%d err=%v", len(got), want, err)
		}
		return got
	}
	first := read(40)
	second := read(40)
	if !reflect.DeepEqual(first, second) || first[0].Address != "user00001@example.test" || first[39].Address != "user00040@example.test" {
		t.Fatal("repeated read changed rows or order")
	}
	second[0].Address = "caller copy"
	if first[0].Address != "user00001@example.test" || read(40)[0].Address != first[0].Address {
		t.Fatal("mailbox reads share row storage")
	}
	if _, err := a.db.Exec(`UPDATE mailboxes SET status='disabled' WHERE id!='box-00001';
		INSERT INTO domains VALUES('other','other.test','active'),('disabled','disabled.test','disabled');
		INSERT INTO mailboxes VALUES('other-box','other@other.test','other','other','active'),
		('hidden','hidden@disabled.test','hidden','disabled','active')`); err != nil {
		t.Fatal(err)
	}
	a.updateConfig(func(cfg *Config) { cfg.CatchAllEnabled = true })
	rows := read(4)
	if rows[0].ID != "other-box" || rows[1].ID != "box-00001" {
		t.Errorf("normal rows no longer sorted or filtered: %+v", rows[:2])
	}
	for i, domain := range []string{"example.test", "other.test"} {
		row := rows[i+2]
		if !row.Unregistered || row.Domain != domain || row.RecipientDomain != domain || row.Address != "__unregistered__@"+domain {
			t.Errorf("catch-all row=%+v, want %s", row, domain)
		}
	}
	if _, err := a.db.Exec(`UPDATE mailboxes SET status='disabled'`); err != nil {
		t.Fatal(err)
	}
	read(2) // Catch-all domains still appear when there are no normal rows.
	a.updateConfig(func(cfg *Config) { cfg.CatchAllEnabled = false })
	if got := read(0); got != nil {
		t.Errorf("empty result=%v, want nil", got)
	}
	if _, err := a.db.Exec(`UPDATE mailboxes SET status='active' WHERE id='box-00001'`); err != nil {
		t.Fatal(err)
	}
	read(1)
	if _, err := a.db.Exec(`UPDATE mailboxes SET address=NULL WHERE id='box-00001'`); err != nil {
		t.Fatal(err)
	}
	if got, err := a.maildirMailboxes(t.Context()); err == nil || got != nil {
		t.Errorf("scan failure returned rows=%+v err=%v", got, err)
	}
	if _, err := a.db.Exec(`UPDATE mailboxes SET address='renamed@example.test' WHERE id='box-00001'`); err != nil {
		t.Fatal(err)
	}
	if got := read(1); got[0].Address != "renamed@example.test" {
		t.Errorf("read after failure used old contents: %+v", got)
	}
}

func TestMaildirMailboxConcurrentReads(t *testing.T) {
	a := newMaildirMailboxReadApp(t, 32)
	for i := range 8 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			for range 3 {
				rows, err := a.maildirMailboxes(t.Context())
				if err != nil || len(rows) != 32 || rows[0].Address != "user00001@example.test" {
					t.Errorf("concurrent result length=%d err=%v", len(rows), err)
					return
				}
				rows[0].Address = "caller copy"
			}
		})
	}
}

func TestMaildirMailboxReadLargePopulationChange(t *testing.T) {
	a := newMaildirMailboxReadApp(t, 17000)
	for range 2 {
		rows, err := a.maildirMailboxes(t.Context())
		if err != nil || len(rows) != 17000 {
			t.Fatalf("large read=%d err=%v", len(rows), err)
		}
		if rows[16999].Address != "user17000@example.test" {
			t.Fatalf("last mailbox=%+v", rows[16999])
		}
	}
	if _, err := a.db.Exec(`DELETE FROM mailboxes WHERE id!='box-00001'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		rows, err := a.maildirMailboxes(t.Context())
		if err != nil || len(rows) != 1 || rows[0].Address != "user00001@example.test" {
			t.Fatalf("read after shrink=%d err=%v", len(rows), err)
		}
	}
}

func BenchmarkMaildirMailboxRead(b *testing.B) {
	for _, count := range []int{0, 10, 1000, 10000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			a := newMaildirMailboxReadApp(b, count)
			if rows, err := a.maildirMailboxes(b.Context()); err != nil || len(rows) != count {
				b.Fatalf("warm read=%d err=%v", len(rows), err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if rows, err := a.maildirMailboxes(b.Context()); err != nil || len(rows) != count {
					b.Fatalf("read=%d err=%v", len(rows), err)
				}
			}
		})
	}
}
