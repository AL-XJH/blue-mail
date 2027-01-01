package app

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestContactUploadLongEmailDisplayNames(t *testing.T) {
	domain := strings.Repeat("d", 60) + ".example.org"
	address := func(letter string) string { return strings.Repeat(letter, 60) + "@" + domain }
	for _, format := range []string{"csv", "vcard"} {
		t.Run(format, func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			var original Contact
			owner.check(t, "POST", contactPath, jsonEncode(map[string]string{"email": address("a"), "note": "keep"}), 201, &original)
			if original.Name != original.Email {
				t.Fatal("single-contact save did not use the email as the name")
			}
			var data bytes.Buffer
			var writer *csv.Writer
			if format == "csv" {
				writer = csv.NewWriter(&data)
				if err := writer.Write([]string{"Email", "Name", "Note", "Groups"}); err != nil {
					t.Fatal(err)
				}
				writer.Flush()
			}
			want := map[string]string{original.Email: original.Name}
			var wantErrors []contactImportError
			for _, tc := range []struct {
				email, name, problem string
				omitName             bool
			}{
				{email: original.Email, omitName: true},
				{email: address("b"), omitName: true},
				{email: address("c"), name: "  "},
				{email: address("d"), name: address("d")},
				{email: address("e"), name: "  " + address("e") + "  "},
				{email: address("f"), name: "Custom name"},
				{email: "ascii@example.test", name: strings.Repeat("x", 120)},
				{email: "unicode@example.test", name: strings.Repeat("名", 120)},
				{email: "long-ascii@example.test", name: strings.Repeat("x", 121), problem: "invalid name"},
				{email: "long-unicode@example.test", name: strings.Repeat("名", 121), problem: "invalid name"},
				{email: address("g"), name: address("h"), problem: "invalid name"},
				{email: "broken", problem: "invalid email"},
			} {
				row := bytes.Count(data.Bytes(), []byte("\n")) + 1
				group := "Imported"
				if tc.problem != "" {
					group = "Rejected"
					wantErrors = append(wantErrors, contactImportError{Row: row, Error: tc.problem})
				} else {
					name := strings.TrimSpace(tc.name)
					if name == "" {
						name = tc.email
					}
					want[tc.email] = name
				}
				if writer != nil {
					if err := writer.Write([]string{tc.email, tc.name, "from file", group}); err != nil {
						t.Fatal(err)
					}
					writer.Flush()
				} else {
					fmt.Fprintf(&data, "BEGIN:VCARD\nVERSION:4.0\nEMAIL:%s\nNOTE:from file\nCATEGORIES:%s\n", tc.email, group)
					if !tc.omitName {
						fmt.Fprintf(&data, "FN:%s\n", tc.name)
					}
					data.WriteString("END:VCARD\n")
				}
			}
			typ := "text/csv"
			if format == "vcard" {
				typ = "text/vcard"
			}
			out := sendContactFile(t, owner, typ, data.String(), 200)
			if out.Total != 12 || out.Imported != len(want)-1 || out.Duplicates != 1 || out.Failed != len(wantErrors) ||
				out.GroupsCreated != 1 || out.MembershipsAdded != len(want) || !slices.Equal(out.Errors, wantErrors) {
				t.Errorf("upload = %+v, want %d contacts and errors %v", out, len(want), wantErrors)
			}
			items := importedContacts(t, owner)
			if len(items) != len(want) || items[original.Email] != original {
				t.Errorf("saved %d contacts, want %d, or existing contact changed", len(items), len(want))
			}
			for email, name := range want {
				item, ok := items[email]
				if !ok || item.Name != name || (email != original.Email && item.Note != "from file") {
					t.Errorf("contact %q missing or fields differ", email)
				}
			}
			groups := searchTestList[contactGroup](t, owner, contactGroupPath)
			if len(groups) != 1 || groups[0].Name != "Imported" || len(groups[0].ContactIDs) != len(want) {
				t.Errorf("groups = %+v, want one group with %d contacts", groups, len(want))
			} else {
				for email := range want {
					if !slices.Contains(groups[0].ContactIDs, items[email].ID) {
						t.Errorf("group missing %q", email)
					}
				}
			}
			again := sendContactFile(t, owner, typ, data.String(), 200)
			if again.Total != out.Total || again.Imported != 0 || again.Duplicates != len(want) || again.Failed != len(wantErrors) ||
				again.GroupsCreated != 0 || again.MembershipsAdded != 0 || !slices.Equal(again.Errors, wantErrors) {
				t.Errorf("replay = %+v", again)
			}
			if after := importedContacts(t, owner); len(after) != len(items) {
				t.Error("replay changed contact count")
			} else {
				for email, item := range items {
					if after[email] != item {
						t.Errorf("replay changed %q", email)
					}
				}
			}
		})
	}
}

func TestContactUploadRecipientAddresses(t *testing.T) {
	addresses := []string{
		"o'brien@example.test",
		"new'contact@example.test",
		"customer/department=shipping@example.test",
		"alerts!daily@example.test",
		"ordinary.name+tag@example.test",
	}
	for _, format := range []string{"csv", "vcard"} {
		t.Run(format, func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			saved := createGroupedContactFixture(t, owner, addresses[0])
			var target contactGroup
			owner.check(t, "POST", contactGroupPath, `{"name":"Target"}`, 201, &target)
			var data strings.Builder
			row := 1
			if format == "csv" {
				data.WriteString("Name,Email,Note,Groups\n")
				row++
			}
			for _, email := range addresses {
				raw := "  " + strings.ToUpper(email) + "  "
				if format == "csv" {
					fmt.Fprintf(&data, "Uploaded,%s,from file,Work\n", raw)
					row++
				} else {
					fmt.Fprintf(&data, "BEGIN:VCARD\nVERSION:4.0\nFN:Uploaded\nEMAIL:%s\nNOTE:from file\nCATEGORIES:Work\nEND:VCARD\n", raw)
					row += 7
				}
			}
			if format == "csv" {
				data.WriteString("Invalid,broken,ignored,Unused\n")
			} else {
				data.WriteString("BEGIN:VCARD\nVERSION:4.0\nEMAIL:broken\nCATEGORIES:Unused\nEND:VCARD\n")
			}
			body := jsonEncode(contactUpload{Format: format, Data: data.String(), GroupID: target.ID})
			wantErrors := []contactImportError{{Row: row, Error: "invalid email"}}
			out := sendContactFile(t, owner, "application/json", body, 200)
			if out.Total != len(addresses)+1 || out.Imported != len(addresses)-1 || out.Duplicates != 1 || out.Failed != 1 ||
				out.GroupsCreated != 1 || out.MembershipsAdded != 2*len(addresses) || !slices.Equal(out.Errors, wantErrors) {
				t.Fatalf("upload = %+v", out)
			}
			items := importedContacts(t, owner)
			if len(items) != len(addresses) || items[saved.Email] != saved {
				t.Fatal("incorrect contact count or existing contact changed")
			}
			for _, email := range addresses[1:] {
				item, ok := items[email]
				if !ok || item.Name != "Uploaded" || item.Note != "from file" {
					t.Errorf("contact %q missing or fields differ", email)
				}
			}
			groups := searchTestList[contactGroup](t, owner, contactGroupPath)
			if len(groups) != 2 {
				t.Fatalf("group count = %d, want 2", len(groups))
			}
			for _, group := range groups {
				if len(group.ContactIDs) != len(addresses) {
					t.Errorf("group %q has %d contacts, want %d", group.Name, len(group.ContactIDs), len(addresses))
				}
				for _, email := range addresses {
					if !slices.Contains(group.ContactIDs, items[email].ID) {
						t.Errorf("group %q missing %q", group.Name, email)
					}
				}
			}
			again := sendContactFile(t, owner, "application/json", body, 200)
			if again.Imported != 0 || again.Duplicates != len(addresses) || again.Failed != 1 ||
				again.GroupsCreated != 0 || again.MembershipsAdded != 0 || !slices.Equal(again.Errors, wantErrors) {
				t.Fatalf("replay = %+v", again)
			}
		})
	}
}
