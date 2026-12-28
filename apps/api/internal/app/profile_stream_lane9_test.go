package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 两台设备都已通过路由鉴权，但 JSON 尚未收完。第三台设备通过实际
// 会话管理接口撤销前两台并保存新设置。迟到的请求必须给前端过期信号。
func TestLane9RevokeSessionsDuringProfileUpload(t *testing.T) {
	a, active, box := newAdminPaginationTest(t)
	const sessions = "/api/me/sessions"
	const profile = "/api/me/profile"
	const preferences = "/api/me/preferences"
	type me struct {
		User        User
		Preferences UserPreferences
	}
	type pending struct {
		sessionID string
		writer    *io.PipeWriter
		response  <-chan *httptest.ResponseRecorder
	}
	start := func(path, body string) pending {
		t.Helper()
		device := loginAs(t, active.server, box.Address, a.config().AdminPassword)
		var list struct{ Items []sessionView }
		if code := device.do("GET", sessions, nil, &list); code != http.StatusOK || len(list.Items) == 0 || !list.Items[0].Current || list.Items[0].ID == "" {
			t.Fatalf("device session list status=%d", code)
		}
		reader, writer := io.Pipe()
		req := httptest.NewRequest("POST", path, reader)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(device.cookie)
		response := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			defer reader.Close()
			defer close(response)
			w := httptest.NewRecorder()
			active.server.Config.Handler.ServeHTTP(w, req)
			response <- w
		}()
		t.Cleanup(func() { writer.Close(); <-response })
		// Pipe.Write returns only after the handler has read this prefix.
		if _, err := io.WriteString(writer, body[:len(body)-1]); err != nil {
			t.Fatal(err)
		}
		return pending{list.Items[0].ID, writer, response}
	}
	name := start(profile, `{"displayName":"Earlier name"}`)
	images := start(preferences, `{"showRemoteImages":false}`)
	var revoked struct {
		OK              bool
		DeletedSessions int
	}
	if code := active.do("POST", sessions+"/revoke", map[string]any{"sessionIds": []string{name.sessionID, images.sessionID}, "currentPassword": active.password}, &revoked); code != http.StatusOK || !revoked.OK || revoked.DeletedSessions != 2 {
		t.Fatalf("revoke status=%d deleted=%d", code, revoked.DeletedSessions)
	}
	if code := active.do("POST", preferences, map[string]bool{"showRemoteImages": true}, nil); code != http.StatusOK {
		t.Fatal(code)
	}
	const currentName = "Current device"
	var saved me
	if code := active.do("POST", profile, map[string]string{"displayName": currentName}, &saved); code != http.StatusOK || saved.User.DisplayName != currentName || !saved.Preferences.ShowRemoteImages {
		t.Fatalf("save status=%d lost user or preferences", code)
	}
	for _, p := range []pending{images, name} {
		if _, err := io.WriteString(p.writer, "}"); err != nil {
			t.Fatal(err)
		}
		if err := p.writer.Close(); err != nil {
			t.Fatal(err)
		}
		w := <-p.response
		if w.Code != http.StatusUnauthorized || w.Header().Get("X-BlueMail-Session") != "expired" {
			t.Fatalf("delayed update status=%d session=%q", w.Code, w.Header().Get("X-BlueMail-Session"))
		}
	}
	var after me
	if code := active.do("GET", "/api/me", nil, &after); code != http.StatusOK || after.User.ID != box.UserID || after.User.DisplayName != currentName || !after.Preferences.ShowRemoteImages {
		t.Fatalf("profile changed after late writes status=%d", code)
	}
	var list struct{ Items []sessionView }
	if code := active.do("GET", sessions, nil, &list); code != http.StatusOK || len(list.Items) != 1 || !list.Items[0].Current {
		t.Fatalf("surviving sessions status=%d count=%d", code, len(list.Items))
	}
}
