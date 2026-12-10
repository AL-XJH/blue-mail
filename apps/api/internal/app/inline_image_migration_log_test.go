package app

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 迁移遇到读得到但解析不了的原文时以前静默 continue 再写 marker：那封信的
// 内嵌图永远修不回来，日志里也查不出原因。标记语义保持「解析不了就不重试」
// （文件本身坏了，重试不会变好），但必须留痕。
func TestInlineImageMigrationLogsUnparsableMessage(t *testing.T) {
	a, ctx, mailboxID := invariantFixture(t)
	id, _, _ := insertInboxMessage(t, a, ctx, mailboxID, "<broken-inline@example.test>", true)
	base := filepath.Join(a.config().MaildirRoot, "broken")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	rawPath := filepath.Join(base, "broken.eml")
	// 头块第一行不是「名字: 值」：net/mail 直接判 malformed；Content-ID
	// 出现在正文里，文件仍会进入迁移候选。
	raw := "this is not a header\r\n\r\nContent-ID: <broken@example.test>\r\nbody\r\n"
	if err := os.WriteFile(rawPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.ExecContext(ctx, `UPDATE messages SET raw_path=?, has_attachments=1 WHERE id=?`, rawPath, id); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	a.log = slog.New(slog.NewTextHandler(&logs, nil))
	// newTestApp 启动时已经跑过一次迁移并写下 marker，这里要重跑。
	if _, err := a.db.ExecContext(ctx, `DELETE FROM system_settings WHERE key=?`, inlineImageMigrationMarker); err != nil {
		t.Fatal(err)
	}
	if err := a.migrateInlineImageContentIDs(ctx); err != nil {
		t.Fatalf("migration: %v", err)
	}
	output := logs.String()
	if !strings.Contains(output, "skipped unparsable message") || !strings.Contains(output, id) {
		t.Fatalf("migration must log the unparsable message %s, logs:\n%s", id, output)
	}
	var marker string
	if err := a.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key=?`, inlineImageMigrationMarker).Scan(&marker); err != nil {
		t.Fatalf("marker: %v", err)
	}
	if marker != "v1" {
		t.Fatalf("marker=%q, want v1 (a permanently broken raw must not block the migration forever)", marker)
	}
}
