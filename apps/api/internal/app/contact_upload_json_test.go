package app

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestContactUploadJSONEscapedUnicode(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	owner, _ := searchTestUsers(t, a)
	const count = 400
	note := strings.Repeat("😀", 2000)
	var data strings.Builder
	data.WriteString("email,name,note\n")
	for i := range count {
		fmt.Fprintf(&data, "unicode%d@example.test,Example,%s\n", i, note)
	}
	if data.Len() > maxContactImportBytes {
		t.Fatal("fixture exceeds the decoded file limit")
	}
	body := strings.ReplaceAll(jsonEncode(contactUpload{Format: "csv", Data: data.String()}), "😀", `\ud83d\ude00`)
	if len(body) <= 2*maxContactImportBytes {
		t.Fatal("fixture does not exceed the old JSON request budget")
	}
	result := sendContactFile(t, owner, "application/json", body, 200)
	if result.Total != count || result.Imported != count || result.Failed != 0 {
		t.Fatalf("import = %+v", result)
	}
	rows, err := a.db.QueryContext(t.Context(), "SELECT note FROM contacts WHERE email LIKE 'unicode%@example.test'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var saved int
	for rows.Next() {
		var got string
		if err := rows.Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != note {
			t.Error("saved note differs from the original Unicode text")
		}
		saved++
	}
	err = rows.Err()
	rows.Close()
	if err != nil || saved != count {
		t.Fatalf("saved=%d err=%v", saved, err)
	}
	again := sendContactFile(t, owner, "text/csv", data.String(), 200)
	if again.Imported != 0 || again.Duplicates != count || again.Failed != 0 {
		t.Fatalf("raw CSV replay = %+v", again)
	}
}

func TestReadContactUploadJSONEncodedBudget(t *testing.T) {
	for _, tc := range []struct {
		name, encoded string
		wantLen       int
		wantLimit     bool
	}{
		{"six byte escapes at file limit", strings.Repeat(`\u0061`, maxContactImportBytes), maxContactImportBytes, false},
		{"decoded file over limit", strings.Repeat("a", maxContactImportBytes+1), 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", contactImportPath, strings.NewReader(`{"format":"csv","data":"`+tc.encoded+`"}`))
			r.Header.Set("Content-Type", "application/json")
			upload, err := readContactUpload(httptest.NewRecorder(), r)
			if tc.wantLimit {
				if !errors.Is(err, errContactImportLimit) {
					t.Fatalf("error=%v, want decoded file limit", err)
				}
				return
			}
			if err != nil || len(upload.Data) != tc.wantLen || upload.Format != "csv" {
				t.Fatalf("decoded bytes=%d format=%q err=%v", len(upload.Data), upload.Format, err)
			}
		})
	}
}
