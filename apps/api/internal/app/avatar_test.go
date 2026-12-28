package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

var testAvatarPNG, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")

func uploadTestAvatar(t *testing.T, client *testClient, data []byte, contentType string) (*http.Response, []byte) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "avatar.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", client.server.URL+"/api/me/avatar", &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if contentType != "" {
		req.Header.Set("X-Test-Content-Type", contentType)
	}
	req.AddCookie(client.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	return resp, payload
}

func TestAvatarUploadServeAndDelete(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{
		"email": "admin@blue-mail.local", "password": "ChangeMe123!",
	}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	var me struct {
		User User `json:"user"`
	}
	if code := client.do("GET", "/api/me", nil, &me); code != http.StatusOK {
		t.Fatalf("me code=%d", code)
	}
	if me.User.AvatarURL != "" {
		t.Fatalf("default avatarUrl=%q, want empty", me.User.AvatarURL)
	}

	resp, payload := uploadTestAvatar(t, client, testAvatarPNG, "image/png")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload code=%d body=%s", resp.StatusCode, payload)
	}
	var uploaded struct {
		AvatarURL string `json:"avatarUrl"`
	}
	if err := json.Unmarshal(payload, &uploaded); err != nil || uploaded.AvatarURL == "" {
		t.Fatalf("upload body=%s err=%v", payload, err)
	}
	req, _ := http.NewRequest("GET", ts.URL+uploaded.AvatarURL, nil)
	req.AddCookie(client.cookie)
	avatarResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	served, _ := io.ReadAll(avatarResp.Body)
	avatarResp.Body.Close()
	if avatarResp.StatusCode != http.StatusOK || !bytes.Equal(served, testAvatarPNG) {
		t.Fatalf("avatar response code=%d bytes=%d", avatarResp.StatusCode, len(served))
	}
	if got := avatarResp.Header.Get("Content-Type"); got != "image/png" {
		t.Fatalf("avatar content-type=%q", got)
	}
	if code := client.do("GET", "/api/me", nil, &me); code != http.StatusOK || me.User.AvatarURL == "" {
		t.Fatalf("me after upload code=%d url=%q", code, me.User.AvatarURL)
	}

	badResp, _ := uploadTestAvatar(t, client, []byte("<html>not an image</html>"), "text/html")
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid avatar code=%d, want 400", badResp.StatusCode)
	}
	if code := client.do("DELETE", "/api/me/avatar", nil, nil); code != http.StatusOK {
		t.Fatalf("delete avatar code=%d", code)
	}
	req, _ = http.NewRequest("GET", ts.URL+uploaded.AvatarURL, nil)
	req.AddCookie(client.cookie)
	after, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	after.Body.Close()
	if after.StatusCode != http.StatusNotFound {
		t.Fatalf("avatar after delete code=%d, want 404", after.StatusCode)
	}
	var afterMe struct {
		User User `json:"user"`
	}
	if code := client.do("GET", "/api/me", nil, &afterMe); code != http.StatusOK || afterMe.User.AvatarURL != "" {
		t.Fatalf("me after delete code=%d url=%q", code, afterMe.User.AvatarURL)
	}
}

func TestAvatarRejectsOversizedUpload(t *testing.T) {
	a := newTestApp(t)
	ts := httptest.NewServer(a.Router())
	defer ts.Close()
	client := &testClient{t: t, server: ts}
	if code := client.do("POST", "/api/auth/login", map[string]string{
		"email": "admin@blue-mail.local", "password": "ChangeMe123!",
	}, nil); code != http.StatusOK {
		t.Fatalf("login code=%d", code)
	}
	resp, _ := uploadTestAvatar(t, client, bytes.Repeat([]byte{0x89}, maxAvatarBytes+1), "image/png")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("oversized avatar code=%d, want 400", resp.StatusCode)
	}
	if strings.Contains(resp.Header.Get("Content-Type"), "json") {
		// response body is consumed by the helper; status is the contract.
	}
}

func TestAvatarRevalidationOnRapidReplacement(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	user, _ := defaultAdminUserAndMailbox(t, a)
	path := a.avatarPath(user.ID)
	stamp := time.Unix(1712345678, 0)
	upload := func(data []byte) {
		t.Helper()
		if resp, body := uploadTestAvatar(t, client, data, ""); resp.StatusCode != 200 {
			t.Fatalf("upload=%d %s", resp.StatusCode, body)
		}
		// 同一秒内的上传，或仅支持秒级时间戳的存储。
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	get := func(tag string, wantStatus int, want []byte) string {
		t.Helper()
		req, err := http.NewRequest("GET", client.server.URL+"/api/me/avatar", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(client.cookie)
		if tag != "" {
			req.Header.Set("If-None-Match", "W/"+tag)
			req.Header.Set("If-Modified-Since", stamp.UTC().Format(http.TimeFormat))
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != wantStatus || !bytes.Equal(data, want) {
			t.Fatalf("status=%d bytes=%d err=%v", res.StatusCode, len(data), err)
		}
		if cache := res.Header.Get("Cache-Control"); !strings.Contains(cache, "private") || !strings.Contains(cache, "no-cache") {
			t.Errorf("avatar cache=%q", cache)
		}
		if res.Header.Get("ETag") == "" {
			t.Fatal("missing ETag")
		}
		return res.Header.Get("ETag")
	}
	upload(testAvatarPNG)
	tag := get("", 200, testAvatarPNG)
	if got := get(tag, 304, nil); got != tag {
		t.Fatalf("304 etag=%q want %q", got, tag)
	}
	gif, err := base64.StdEncoding.DecodeString("R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw==")
	if err != nil {
		t.Fatal(err)
	}
	upload(gif)
	next := get(tag, 200, gif)
	if next == tag {
		t.Fatal("stale avatar validator")
	}
	get(next, 304, nil)
}

func TestAvatarRejectsInvalidStoredContent(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	user, _ := defaultAdminUserAndMailbox(t, a)
	if res, _ := uploadTestAvatar(t, client, testAvatarPNG, ""); res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	for _, data := range [][]byte{[]byte("<html>broken</html>"), nil, append(bytes.Clone(testAvatarPNG), make([]byte, maxAvatarBytes)...)} {
		if err := os.WriteFile(a.avatarPath(user.ID), data, 0600); err != nil {
			t.Fatal(err)
		}
		if status := client.do("GET", "/api/me/avatar", nil, nil); status != http.StatusNotFound {
			t.Errorf("size=%d status=%d", len(data), status)
		}
		if len(data) > maxAvatarBytes && a.userAvatarURL(user.ID) != "" {
			t.Error("oversized avatar advertised")
		}
	}
}
