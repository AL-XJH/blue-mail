package app

import (
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"strings"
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
	t.Run("required STARTTLS unavailable", func(t *testing.T) {
		relay.setRcptCode(recipient, 250)
		var out struct{ Error string }
		code := admin.do("POST", "/api/admin/settings/test-smtp", map[string]any{"to": recipient, "smtpRequireTLS": true}, &out)
		if code != http.StatusBadGateway || !strings.Contains(out.Error, "STARTTLS") || strings.Contains(out.Error, host) || strings.Contains(out.Error, recipient) {
			t.Fatalf("status=%d expected fixed STARTTLS guidance", code)
		}
	})
}

func TestSMTPTestEnhancedStatusGuidance(t *testing.T) {
	for _, tc := range []struct {
		code           int
		enhanced, hint string
	}{
		{550, "5.1.1", "收件地址"},
		{552, "5.2.2", "邮箱已满"},
		{552, "5.3.4", "大小上限"},
		{550, "5.7.1", "投递权限"},
		{452, "4.2.2", "稍后重试"},
		{535, "5.7.8", "认证失败"},
		{550, "5.1.10", "SMTP 服务器拒绝（550）"},
		{550, "4.2.2", "SMTP 服务器拒绝（550）"},
		{451, "5.1.1", "暂时拒绝"},
	} {
		err := fmt.Errorf("relay: %w", &textproto.Error{Code: tc.code, Msg: tc.enhanced + " hidden@example.test backend.invalid"})
		got := smtpTestErrorMessage(err)
		if !strings.Contains(got, tc.hint) || strings.Contains(got, "@") || strings.Contains(got, "backend.invalid") {
			t.Errorf("%d %s unexpected guidance %q", tc.code, tc.enhanced, got)
		}
		if got := smtpTestErrorMessage(errors.Join(err, errDeliveryUnknown)); !strings.Contains(got, "避免重复发送") {
			t.Errorf("unknown outcome: %q", got)
		}
	}
}
