package app

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAutomaticLabelColorsRespectStoredColorCase(t *testing.T) {
	for _, tc := range []struct {
		name       string
		colors     []string
		historical bool
	}{
		{"explicit uppercase", []string{"#8E354A"}, false},
		{"explicit lowercase", []string{"#8e354a"}, false},
		{"explicit mixed case", []string{"#8e354A"}, false},
		{"mixed historical colors", []string{"#8E354A", "#ca7a2c", "#42602D"}, true},
		{"palette exhausted", labelPalette, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, client, mailbox := newAdminPaginationTest(t)
			path := "/api/mail/labels?mailboxId=" + mailbox.ID
			create := func(name, color string) MailLabel {
				t.Helper()
				var label MailLabel
				if status := client.do("POST", path, map[string]string{"name": name, "color": color}, &label); status != http.StatusCreated {
					t.Fatalf("create %q: status=%d", name, status)
				}
				return label
			}
			stored := make(map[string]string)
			var firstID string
			for i, color := range tc.colors {
				label := create(fmt.Sprintf("Explicit %d", i), color)
				if label.Color != strings.ToLower(color) {
					t.Fatalf("explicit color=%q, want %q", label.Color, strings.ToLower(color))
				}
				if i == 0 {
					firstID = label.ID
				}
				stored[label.ID] = label.Color
				if tc.historical {
					if _, err := a.db.ExecContext(t.Context(), "UPDATE mail_labels SET color=? WHERE id=?", color, label.ID); err != nil {
						t.Fatal(err)
					}
					stored[label.ID] = color
				}
			}

			automatic := create("Automatic", "")
			if want := labelColorForIndex(len(tc.colors)); automatic.Color != want {
				t.Fatalf("automatic color=%q, want %q after %d occupied colors", automatic.Color, want, len(tc.colors))
			}
			stored[automatic.ID] = automatic.Color
			if again := create("Automatic", "#ffffff"); again.ID != automatic.ID || again.Color != automatic.Color {
				t.Fatalf("repeated creation changed label: before=%+v after=%+v", automatic, again)
			}
			var labels struct{ Items []MailLabel }
			if status := client.do("GET", path, nil, &labels); status != http.StatusOK || len(labels.Items) != len(stored) {
				t.Fatalf("list: status=%d count=%d, want %d", status, len(labels.Items), len(stored))
			}
			for _, label := range labels.Items {
				if want, ok := stored[label.ID]; !ok || label.Color != want {
					t.Fatalf("stored label changed: id=%q color=%q want=%q", label.ID, label.Color, want)
				}
				var color string
				if err := a.db.QueryRowContext(t.Context(), "SELECT color FROM mail_labels WHERE id=?", label.ID).Scan(&color); err != nil || color != label.Color {
					t.Fatalf("persisted color=%q, response=%q err=%v", color, label.Color, err)
				}
			}

			if len(tc.colors) < len(labelPalette) {
				if status := client.do("DELETE", "/api/mail/labels/"+firstID+"?mailboxId="+mailbox.ID, nil, nil); status != http.StatusOK {
					t.Fatalf("delete explicit label: status=%d", status)
				}
				if reused := create("Reused", ""); reused.Color != labelColorForIndex(0) {
					t.Fatalf("color after deletion=%q, want %q", reused.Color, labelColorForIndex(0))
				}
			}
			if stats := a.db.Stats(); stats.InUse != 0 {
				t.Fatalf("connections still in use: %d", stats.InUse)
			}
		})
	}
}
