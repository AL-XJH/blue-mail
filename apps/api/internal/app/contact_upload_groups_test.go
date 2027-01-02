package app

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func contactGroupUploadData(t *testing.T, format string, groups []string, repeatedProperties bool) string {
	t.Helper()
	if format == "csv" {
		var data bytes.Buffer
		writer := csv.NewWriter(&data)
		if err := writer.WriteAll([][]string{{"Email", "Groups"}, {"grouped@example.test", strings.Join(groups, ";")}}); err != nil {
			t.Fatal(err)
		}
		return data.String()
	}
	categories := strings.Join(groups, ",")
	if repeatedProperties {
		categories = strings.Join(groups, "\nCATEGORIES:")
	}
	return "BEGIN:VCARD\nVERSION:4.0\nEMAIL:grouped@example.test\nCATEGORIES:" + categories + "\nEND:VCARD\n"
}

func TestContactUploadDuplicateGroupNames(t *testing.T) {
	var repeated, want []string
	for i := range 100 {
		name := fmt.Sprintf("Team%03d", i)
		want = append(want, name)
		repeated = append(repeated, name, strings.ToUpper(name))
	}
	repeated = append(repeated, "Late One", "Late Two")
	want = append(want, "Late One", "Late Two")
	for _, tc := range []struct {
		label              string
		groups, want       []string
		repeatedProperties bool
	}{
		{"late distinct groups", repeated, want, false},
		{"unicode case folding", append(slices.Repeat([]string{"S", "ſ", "s", "Σ", "σ", "ς", "K", "K", "k"}, 30), "Last"), []string{"S", "Σ", "K", "Last"}, false},
		{"repeated category properties", repeated, want, true},
	} {
		for _, format := range []string{"csv", "vcard"} {
			t.Run(format+"/"+tc.label, func(t *testing.T) {
				owner, _ := searchTestUsers(t, newTestApp(t))
				body := contactGroupUploadData(t, format, tc.groups, tc.repeatedProperties)
				typ := "text/" + format
				out := sendContactFile(t, owner, typ, body, 200)
				if out.Total != 1 || out.Imported != 1 || out.Failed != 0 || out.GroupsCreated != len(tc.want) || out.MembershipsAdded != len(tc.want) {
					t.Fatalf("upload = %+v, want %d groups", out, len(tc.want))
				}
				contact := importedContacts(t, owner)["grouped@example.test"]
				groups := searchTestList[contactGroup](t, owner, contactGroupPath)
				if len(groups) != len(tc.want) {
					t.Fatalf("saved %d groups, want %d", len(groups), len(tc.want))
				}
				for i, group := range groups {
					if group.Name != tc.want[i] || !slices.Equal(group.ContactIDs, []string{contact.ID}) {
						t.Errorf("group %d name=%q members=%d, want name=%q and one member", i, group.Name, len(group.ContactIDs), tc.want[i])
					}
				}
				again := sendContactFile(t, owner, typ, body, 200)
				if again.Imported != 0 || again.Duplicates != 1 || again.Failed != 0 || again.GroupsCreated != 0 || again.MembershipsAdded != 0 {
					t.Fatalf("replay = %+v", again)
				}
			})
		}
	}
}

func TestContactUploadDistinctGroupLimit(t *testing.T) {
	var names []string
	for i := 0; i <= maxContactGroups; i++ {
		names = append(names, fmt.Sprintf("Team%03d", i))
	}
	for _, format := range []string{"csv", "vcard"} {
		t.Run(format, func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			body := contactGroupUploadData(t, format, names, false)
			status := 413
			if format == "csv" {
				status = 409
			}
			sendContactFile(t, owner, "text/"+format, body, status)
			if len(importedContacts(t, owner)) != 0 || len(searchTestList[contactGroup](t, owner, contactGroupPath)) != 0 {
				t.Fatal("over-limit upload saved partial data")
			}
			body = contactGroupUploadData(t, format, names[:maxContactGroups], false)
			out := sendContactFile(t, owner, "text/"+format, body, 200)
			if out.Imported != 1 || out.GroupsCreated != maxContactGroups || out.MembershipsAdded != maxContactGroups {
				t.Fatalf("boundary upload = %+v", out)
			}
		})
	}
}
