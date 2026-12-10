package app

import (
	"testing"
	"time"
)

func TestMaildirScanIntervalFollowsLiveConfig(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.MaildirScanSeconds = 30 })
	if got := a.maildirScanInterval(); got != 30*time.Second {
		t.Fatalf("interval=%v, want 30s", got)
	}
	// 模拟管理页保存新值：不重启进程，下一次读取就要拿到新间隔。
	a.updateConfig(func(cfg *Config) { cfg.MaildirScanSeconds = 1 })
	if got := a.maildirScanInterval(); got != time.Second {
		t.Fatalf("interval=%v, want 1s after settings change", got)
	}
	a.updateConfig(func(cfg *Config) { cfg.MaildirScanSeconds = 0 })
	if got := a.maildirScanInterval(); got != defaultMaildirScanSeconds*time.Second {
		t.Fatalf("interval=%v, want default %ds for invalid value", got, defaultMaildirScanSeconds)
	}
}

func TestExternalIMAPSyncIntervalFollowsLiveConfig(t *testing.T) {
	a := newTestApp(t)
	a.updateConfig(func(cfg *Config) { cfg.ExternalIMAPSyncSeconds = 300 })
	if got := a.externalIMAPSyncInterval(); got != 5*time.Minute {
		t.Fatalf("interval=%v, want 5m", got)
	}
	a.updateConfig(func(cfg *Config) { cfg.ExternalIMAPSyncSeconds = 60 })
	if got := a.externalIMAPSyncInterval(); got != time.Minute {
		t.Fatalf("interval=%v, want 1m after settings change", got)
	}
	a.updateConfig(func(cfg *Config) { cfg.ExternalIMAPSyncSeconds = 0 })
	if got := a.externalIMAPSyncInterval(); got != 5*time.Minute {
		t.Fatalf("interval=%v, want 5m fallback for invalid value", got)
	}
}

func TestWorkerRunDueUsesFreshInterval(t *testing.T) {
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		lastRun  time.Time
		interval time.Duration
		want     bool
	}{
		{"never ran", time.Time{}, 5 * time.Second, true},
		{"waiting", now.Add(-3 * time.Second), 5 * time.Second, false},
		{"due", now.Add(-5 * time.Second), 5 * time.Second, true},
		{"overdue", now.Add(-time.Minute), 5 * time.Second, true},
		// 同一时刻把间隔改短，必须立刻按新间隔判定（配置生效不重启的关键）。
		{"shortened interval due now", now.Add(-3 * time.Second), time.Second, true},
		// 把间隔改长，即使已超过旧间隔也不能提前跑。
		{"lengthened interval not due", now.Add(-3 * time.Second), 10 * time.Second, false},
		{"non-positive interval always due", now.Add(-time.Second), 0, true},
	}
	for _, tc := range cases {
		if got := workerRunDue(tc.lastRun, tc.interval, now); got != tc.want {
			t.Fatalf("%s: workerRunDue=%v, want %v", tc.name, got, tc.want)
		}
	}
}
