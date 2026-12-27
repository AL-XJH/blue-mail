package app

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeJSONWithLimitRequiresOneCompleteDocument(t *testing.T) {
	const body = `{"id":"a"}`
	const limit = 4096
	for _, tt := range []struct {
		suffix           string
		valid, oversized bool
	}{
		{"", true, false}, {"\r\n \t", true, false}, {strings.Repeat(" ", limit-len(body)), true, false},
		{strings.Repeat(" ", limit-len(body)+1), false, true},
		{"{}", false, false}, {" null", false, false}, {"\u00a0", false, false}, {strings.Repeat(" ", 2048) + "trailing", false, false},
	} {
		req := httptest.NewRequest("POST", "/", strings.NewReader(body+tt.suffix))
		var got struct{ ID string }
		err := decodeJSONWithLimit(req, &got, limit)
		var tooLarge *http.MaxBytesError
		if (err == nil) != tt.valid || errors.As(err, &tooLarge) != tt.oversized || got.ID != "a" {
			t.Fatalf("suffix length %d got %+v err=%v", len(tt.suffix), got, err)
		}
	}
}

func TestAuthLoginRejectsTrailingDataBeforeSessionCreation(t *testing.T) {
	a := newTestApp(t)
	handler := a.Router()
	body := jsonEncode(map[string]string{"email": a.config().AdminEmail, "password": a.config().AdminPassword})
	for _, suffix := range []string{` {"email":"other@example.com"}`, "invalid", strings.Repeat(" ", int(maxAuthRequestBodyBytes))} {
		req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(body+suffix))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 400 || len(w.Result().Cookies()) != 0 {
			t.Fatalf("status %d, body %s", w.Code, w.Body.String())
		}
	}
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
