package storage

import "testing"

func TestDriveAppPropertyLegacyLanqinFallback(t *testing.T) {
	legacy := map[string]string{
		"lanqinDestination": "bkd_test",
		"lanqinSHA256":      "abc123",
	}
	if got := driveAppProperty(legacy, "blueMailDestination"); got != "bkd_test" {
		t.Fatalf("got %q", got)
	}
	if got := driveAppProperty(legacy, "blueMailSHA256"); got != "abc123" {
		t.Fatalf("got %q", got)
	}
	// 新键优先
	both := map[string]string{
		"blueMailDestination": "new-id",
		"lanqinDestination":   "old-id",
	}
	if got := driveAppProperty(both, "blueMailDestination"); got != "new-id" {
		t.Fatalf("expected new key precedence, got %q", got)
	}

	// 恢复索引兼容
	item := driveRecoveryFile{
		ID:         "1k62MZnAXQtbW68disNRvLcIh1Qv0WXz9",
		Name:       "lanqin-recovery-abc.age.index.json",
		Size:       "100",
		MIME:       "application/json",
		Properties: map[string]string{"lanqinRecoveryIndex": "1", "lanqinDestination": "bkd_test"},
	}
	d := Destination{Type: "drive", Drive: &DriveConfig{FolderID: "folder1"}}
	// 缺少 parent 时应为 false，加上 parent 后应为 true
	if validDriveRecoveryFile(d, item) {
		t.Fatal("expected false without parent")
	}
	item.Parents = []string{"folder1"}
	item.Name = "lanqin-recovery-1k62MZnAXQtbW68disNRvLcIh1Qv0WXz9.index.json"
	if !validDriveRecoveryFile(d, item) {
		t.Fatal("expected legacy recovery file valid")
	}
	if !validDriveRecoveryName("lanqin-recovery-1k62MZnAXQtbW68disNRvLcIh1Qv0WXz9.index.json", "1k62MZnAXQtbW68disNRvLcIh1Qv0WXz9") {
		t.Fatal("expected legacy name match")
	}
}
