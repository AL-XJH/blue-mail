package backup

import (
	"errors"
	"testing"
)

// TestSourceRelativeAcceptsColonInAttachmentNames 回归：备份侧允许附件名带冒号
// （TestBackupDraftAttachmentPathAllowsColon），恢复侧若整段禁冒号，含冒号的附件
// 会让整次恢复以 ErrUnsafeRestore 失败。
func TestSourceRelativeAcceptsColonInAttachmentNames(t *testing.T) {
	for _, name := range []string{
		"a:stream",
		"attachments/msg_1/Report: 2024.pdf",
		"attachments/msg_1/Meeting 10:30.txt",
		"avatars/user:1.png",
	} {
		rel, err := SourceRelative("/srv/data", "/srv/data/"+name, "data")
		if err != nil {
			t.Fatalf("%q rejected: %v", name, err)
		}
		if rel != name {
			t.Fatalf("%q returned %q", name, rel)
		}
	}
}

// TestSourceRelativeRejectsDrivePrefix 保证盘符式前缀仍然被拦：那才是冒号校验
// 真正要防的形态（Windows 绝对路径/备用数据流）。
func TestSourceRelativeRejectsDrivePrefix(t *testing.T) {
	for _, name := range []string{"C:/temp/x", "c:/evil.txt"} {
		if _, err := SourceRelative("/srv/data", "/srv/data/"+name, "data"); !errors.Is(err, ErrUnsafeRestore) {
			t.Fatalf("%q should be rejected, got %v", name, err)
		}
	}
}

func TestSourceRelativeAcceptsRootAndTrailingSeparator(t *testing.T) {
	tests := []struct {
		root string
		name string
		want string
	}{
		{root: "/", name: "/data/attachments/a.txt", want: "data/attachments/a.txt"},
		{root: "/srv/data/", name: "/srv/data/attachments/a.txt", want: "attachments/a.txt"},
	}
	for _, test := range tests {
		got, err := SourceRelative(test.root, test.name, "data")
		if err != nil || got != test.want {
			t.Errorf("SourceRelative(%q, %q) = %q, %v; want %q", test.root, test.name, got, err, test.want)
		}
	}
}
