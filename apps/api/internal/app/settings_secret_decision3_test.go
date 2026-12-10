package app

import (
	"context"
	"testing"
)

// 决策3：配置了密钥时落库的必须是密文；未配置时 sealSettingSecret 只原样保留历史值。
func TestSaveSystemSettingsNeverStoresNewPlaintextWithKey(t *testing.T) {
	a := newTestApp(t)
	cfg := *a.config()
	cfg.SummaryAIKey = "synthetic-summary-key"
	if err := a.saveSystemSettings(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := a.db.QueryRow(`SELECT value FROM system_settings WHERE key='summaryAiKey'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) < 7 || stored[:7] != "enc:v1:" {
		t.Fatalf("summaryAiKey stored unencrypted: %q", stored)
	}
}
