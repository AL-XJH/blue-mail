package app

import (
	"strings"
	"testing"
	"time"
)

func TestContactRevisionMatchesPreviousJSONBytes(t *testing.T) {
	base := Contact{ID: "contact-one", UserID: "user-one", Name: "姓名 <Team> & \"quotes\"", Email: "person@example.test", Note: "line one\n第二行\t\u2028\u2029", CreatedAt: time.Date(2027, 1, 2, 3, 4, 5, 123456789, time.FixedZone("test", 8*3600))}
	for _, tc := range []struct {
		name string
		item Contact
	}{
		{"empty", Contact{}},
		{"escaped fields and offset", base},
		{"invalid UTF-8", Contact{ID: base.ID, UserID: base.UserID, Name: "姓名\xff", Email: base.Email, Note: "bad\xfeUTF-8", CreatedAt: base.CreatedAt}},
		{"unrepresentable time", Contact{CreatedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Persisted revisions from the previous expression must remain usable.
			want := hashToken(jsonEncode(tc.item))
			if got := contactRevision(tc.item); got != want || !validContactRevision(got) {
				t.Errorf("revision=%q, want previous value %q", got, want)
			}
		})
	}
	want := contactRevision(base)
	for _, change := range []func(*Contact){
		func(c *Contact) { c.ID += "-other" },
		func(c *Contact) { c.UserID += "-other" },
		func(c *Contact) { c.Name += " new" },
		func(c *Contact) { c.Email = "other@example.test" },
		func(c *Contact) { c.Note += " new" },
		func(c *Contact) { c.CreatedAt = c.CreatedAt.Add(time.Nanosecond) },
	} {
		changed := base
		change(&changed)
		if contactRevision(changed) == want {
			t.Error("changed contact retained the previous revision")
		}
	}
}

var contactRevisionBenchSink string

func BenchmarkContactRevisionJSONBytes(b *testing.B) {
	for _, tc := range []struct{ name, note string }{
		{"emptyNote", ""},
		{"ascii1KiB", strings.Repeat("n", 1024)},
		{"unicode3KiB", strings.Repeat("姓名备注", 256)},
		{"escaped1KiB", strings.Repeat("<&>\n", 256)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			item := Contact{ID: "contact-one", UserID: "user-one", Name: "姓名", Email: "person@example.test", Note: tc.note, CreatedAt: time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)}
			b.ReportAllocs()
			for b.Loop() {
				contactRevisionBenchSink = contactRevision(item)
			}
		})
	}
}
