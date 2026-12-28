package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestProfileImageRevalidation(t *testing.T) {
	a := newTestApp(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	ctx := context.WithValue(t.Context(), userContextKey, user)
	ico := []byte{0, 0, 1, 0, 1, 0, 16, 16, 0, 0, 1, 0, 32, 0, 1, 0, 0, 0, 22, 0, 0, 0, 0x42}
	for _, tc := range []struct {
		name, path string
		data       []byte
		get        http.HandlerFunc
	}{
		{"avatar", a.avatarPath(user.ID), testAvatarPNG, a.handleGetAvatar},
		{"favicon", a.faviconPath(), ico, a.handleGetFavicon},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.MkdirAll(filepath.Dir(tc.path), 0700); err != nil {
				t.Fatal(err)
			}
			stamp := time.Unix(1700000000, 0).UTC()
			put := func(data []byte) {
				t.Helper()
				if err := os.WriteFile(tc.path, data, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(tc.path, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			get := func(tag string) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
				if tag != "" {
					req.Header.Set("If-None-Match", tag)
				}
				req.Header.Set("If-Modified-Since", stamp.Format(http.TimeFormat))
				w := httptest.NewRecorder()
				tc.get(w, req)
				return w
			}
			put(tc.data)
			first := get("")
			tag := first.Header().Get("ETag")
			if first.Code != 200 || tag == "" || !strings.Contains(first.Header().Get("Cache-Control"), "no-cache") {
				t.Fatalf("first status=%d tag=%q cache=%q", first.Code, tag, first.Header().Get("Cache-Control"))
			}
			if w := get(tag); w.Code != 304 || w.Body.Len() != 0 {
				t.Fatalf("unchanged status=%d", w.Code)
			}
			next := bytes.Clone(tc.data)
			next[len(next)-1] ^= 1
			put(next)
			if w := get(tag); w.Code != 200 || w.Header().Get("ETag") == tag || !bytes.Equal(w.Body.Bytes(), next) {
				t.Fatalf("replacement status=%d", w.Code)
			}
		})
	}
}

func TestAvatarRejectsInvalidStoredData(t *testing.T) {
	a := newTestApp(t)
	user, _ := defaultAdminUserAndMailbox(t, a)
	ctx := context.WithValue(t.Context(), userContextKey, user)
	path := a.avatarPath(user.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{[]byte("<html>invalid</html>"), append(bytes.Clone(testAvatarPNG), make([]byte, maxAvatarBytes)...)} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		a.handleGetAvatar(w, httptest.NewRequestWithContext(ctx, "GET", "/", nil))
		if w.Code != 404 || bytes.Contains(w.Body.Bytes(), data) {
			t.Fatalf("invalid stored avatar status=%d", w.Code)
		}
	}
}

func BenchmarkAvatarConditional(b *testing.B) {
	a := &App{}
	a.setConfig(Config{DataDir: b.TempDir()})
	user := &User{ID: "reader"}
	path := a.avatarPath(user.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		b.Fatal(err)
	}
	// Exercise the full content hash even when ServeContent can omit the body.
	data := make([]byte, maxAvatarBytes)
	copy(data, testAvatarPNG)
	if err := os.WriteFile(path, data, 0600); err != nil {
		b.Fatal(err)
	}
	ctx := context.WithValue(b.Context(), userContextKey, user)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/me/avatar", nil)
	first := httptest.NewRecorder()
	a.handleGetAvatar(first, req)
	if first.Code != 200 || first.Header().Get("ETag") == "" {
		b.Fatal("missing avatar")
	}
	req.Header.Set("If-None-Match", first.Header().Get("ETag"))
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		rec := httptest.NewRecorder()
		a.handleGetAvatar(rec, req)
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			b.Fatal("invalid conditional response")
		}
	}
}

func TestReadSizedImageRejectsSizeChanges(t *testing.T) {
	for _, tc := range []struct {
		body  string
		size  int64
		valid bool
	}{
		{"abc", 3, true}, {"abc", 2, false}, {"abc", 4, false}, {"abcd", 4, false}, {"", 0, false}, {"", 1, false},
	} {
		data, err := readSizedImage(strings.NewReader(tc.body), tc.size, 3)
		if tc.valid && (err != nil || string(data) != tc.body) || !tc.valid && (err != os.ErrNotExist || data != nil) {
			t.Fatalf("length=%d declared=%d data=%q err=%v", len(tc.body), tc.size, data, err)
		}
	}
}
