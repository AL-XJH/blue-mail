package app

import (
	"net/http"
	"testing"
)

func TestSMTPTestEndpointDeliveryGuidance(t *testing.T) {
	a := newTelegramTestApp(t)
	ts, admin := loginTelegramTestAdmin(t, a)
	defer ts.Close()
	relay := startQueueFakeSMTP(t)
	host, port := relay.addr()
	const recipient = "private@example.test"
	a.updateConfig(func(cfg *Config) {
		cfg.SMTPHost, cfg.SMTPPort = host, port
		cfg.SMTPRequireTLS = false
		cfg.SMTPUsername = ""
	})
	for _, tc := range []struct {
		name        string
		rcpt, final int
		want        string
	}{
		{"lost final reply", 250, 0, "SMTP 投递结果未知，请先检查收件箱和垃圾邮件，避免重复发送"},
		{"temporary data failure", 250, 451, "SMTP 服务器暂时拒绝（451），请稍后重试"},
		{"temporary recipient failure", 450, 250, "SMTP 服务器暂时拒绝（450），请稍后重试"},
		{"permanent recipient failure", 550, 250, "SMTP 服务器拒绝（550）"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relay.setRcptCode(recipient, tc.rcpt)
			relay.setFinal(tc.final)
			var out struct{ Error string }
			code := admin.do("POST", "/api/admin/settings/test-smtp", map[string]string{"to": recipient}, &out)
			if code != http.StatusBadGateway || out.Error != tc.want {
				t.Fatalf("status=%d error=%q, want 502 %q", code, out.Error, tc.want)
			}
		})
	}
}
