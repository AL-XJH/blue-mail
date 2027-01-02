package online

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkSQLiteOnlineSnapshot(b *testing.B) {
	for _, mib := range []int{8, 32} {
		b.Run(fmt.Sprintf("%dMiB", mib), func(b *testing.B) {
			dir := b.TempDir()
			source, out := filepath.Join(dir, "live.db"), filepath.Join(dir, "snapshot.db")
			db, err := sql.Open("sqlite", source)
			if err != nil {
				b.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			if _, err := db.Exec(`PRAGMA journal_mode=WAL;
				CREATE TABLE payload(id INTEGER PRIMARY KEY, body BLOB);
				WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<?)
				INSERT INTO payload SELECT n,zeroblob(1048576) FROM seq`, mib); err != nil {
				b.Fatal(err)
			}
			var pages, pageSize int64
			if err := db.QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
				b.Fatal(err)
			}
			if err := db.QueryRow("PRAGMA page_size").Scan(&pageSize); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(pages * pageSize)
			for b.Loop() {
				if err := SnapshotSQLite(b.Context(), source, out, 64<<20); err != nil {
					b.Fatal(err)
				}
				if err := os.Remove(out); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
