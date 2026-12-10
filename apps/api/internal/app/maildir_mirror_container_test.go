package app

import (
	"os"
	"path/filepath"
	"testing"
)

// Gmail 的 `[Gmail]` 是早期镜像层级留下的空容器，里面可能只剩一个空的
// 子文件夹目录。清理必须递归确认没有邮件文件，不能因为有子目录就永久保留。
func TestMaildirScanRemovesEmptyNestedMirrorContainer(t *testing.T) {
	a, mb, dir := prepareIncrementalMaildirTest(t)
	base := filepath.Dir(dir)
	container := filepath.Join(base, ".外部 · Gmail · [Gmail]")
	child := filepath.Join(container, "所有邮件")
	for _, folder := range []string{child, filepath.Join(child, "cur"), filepath.Join(child, "new"), filepath.Join(child, "tmp")} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(child, "dovecot-uidlist"), []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ensureFolder(t.Context(), mb.ID, "外部 · Gmail · [Gmail]"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.syncMaildirOnceDetailed(t.Context()); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM folders WHERE mailbox_id=? AND name='外部 · Gmail · [Gmail]'`, mb.ID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("empty nested mirror container rows = %d, want 0", rows)
	}
	if _, err := os.Stat(container); !os.IsNotExist(err) {
		t.Fatalf("empty nested mirror container survived cleanup: %v", err)
	}
}
