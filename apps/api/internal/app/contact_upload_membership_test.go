package app

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func contactMembershipUpload(t *testing.T, format string, records int, distinctEmails, invalidGroup bool) string {
	t.Helper()
	groups := make([]string, maxContactGroups)
	for i := range groups {
		groups[i] = fmt.Sprintf("Team%03d", i)
	}
	groups[0], groups[1], groups[2] = "S", "Σ", "K"
	if invalidGroup {
		groups[len(groups)-1] = ""
	}
	var data bytes.Buffer
	writer := csv.NewWriter(&data)
	if format == "csv" {
		if err := writer.Write([]string{"Email", "Name", "Groups"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range records {
		email := "repeated@example.test"
		if distinctEmails {
			email = fmt.Sprintf("member%d@example.test", i)
		}
		if i%2 != 0 {
			email = strings.ToUpper(email)
		}
		names := slices.Clone(groups)
		if i%2 != 0 {
			for j, name := range names {
				names[j] = strings.ToUpper(name)
			}
			names[0], names[1], names[2] = "ſ", "ς", "K"
		}
		if format == "csv" {
			if err := writer.Write([]string{email, "First name", strings.Join(names, ";")}); err != nil {
				t.Fatal(err)
			}
		} else {
			fmt.Fprintf(&data, "BEGIN:VCARD\nVERSION:4.0\nFN:First name\nEMAIL:%s\nCATEGORIES:%s\nEND:VCARD\n", email, strings.Join(names, ","))
		}
	}
	if format == "csv" {
		writer.Flush()
		if err := writer.Error(); err != nil {
			t.Fatal(err)
		}
	}
	return data.String()
}

func TestContactUploadRepeatedMemberships(t *testing.T) {
	for _, format := range []string{"csv", "vcard"} {
		t.Run(format, func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			const records = maxContactMemberships/maxContactGroups + 1
			body := contactMembershipUpload(t, format, records, false, false)
			out := sendContactFile(t, owner, "text/"+format, body, 200)
			if out.Total != records || out.Imported != 1 || out.Duplicates != records-1 || out.Failed != 0 || out.GroupsCreated != maxContactGroups || out.MembershipsAdded != maxContactGroups {
				t.Fatalf("upload = %+v", out)
			}
			contacts := importedContacts(t, owner)
			contact := contacts["repeated@example.test"]
			if len(contacts) != 1 || contact.Name != "First name" {
				t.Fatal("incorrect imported contact")
			}
			groups := searchTestList[contactGroup](t, owner, contactGroupPath)
			if len(groups) != maxContactGroups {
				t.Fatalf("group count = %d", len(groups))
			}
			for _, group := range groups {
				if !slices.Equal(group.ContactIDs, []string{contact.ID}) {
					t.Fatalf("group %q has %d members", group.Name, len(group.ContactIDs))
				}
			}
			again := sendContactFile(t, owner, "text/"+format, body, 200)
			if again.Total != records || again.Imported != 0 || again.Duplicates != records || again.Failed != 0 || again.GroupsCreated != 0 || again.MembershipsAdded != 0 {
				t.Fatalf("replay = %+v", again)
			}
		})
	}
}

func TestContactUploadUniqueMembershipLimit(t *testing.T) {
	for _, format := range []string{"csv", "vcard"} {
		t.Run(format, func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			const records = maxContactMemberships / maxContactGroups
			body := contactMembershipUpload(t, format, records+1, true, false)
			sendContactFile(t, owner, "text/"+format, body, 413)
			if len(importedContacts(t, owner)) != 0 || len(searchTestList[contactGroup](t, owner, contactGroupPath)) != 0 {
				t.Fatal("over-limit upload saved partial data")
			}
			body = contactMembershipUpload(t, format, records, true, false)
			out := sendContactFile(t, owner, "text/"+format, body, 200)
			if out.Imported != records || out.Failed != 0 || out.GroupsCreated != maxContactGroups || out.MembershipsAdded != maxContactMemberships {
				t.Fatalf("boundary upload = %+v", out)
			}
		})
	}
}

func TestContactUploadRejectedGroupMemberships(t *testing.T) {
	for _, format := range []string{"csv", "vcard"} {
		t.Run(format, func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			const records = maxContactMemberships/maxContactGroups + 1
			body := contactMembershipUpload(t, format, records, false, true)
			out := sendContactFile(t, owner, "text/"+format, body, 200)
			if out.Total != records || out.Imported != 0 || out.Duplicates != 0 || out.Failed != records || out.GroupsCreated != 0 || out.MembershipsAdded != 0 || len(out.Errors) != maxContactImportErrors || !out.ErrorsTruncated {
				t.Fatalf("rejected upload = %+v", out)
			}
			for _, failure := range out.Errors {
				if failure.Error != "invalid group name" {
					t.Fatalf("unexpected error %q", failure.Error)
				}
			}
			if len(importedContacts(t, owner)) != 0 || len(searchTestList[contactGroup](t, owner, contactGroupPath)) != 0 {
				t.Fatal("rejected records saved contacts or groups")
			}
		})
	}
}
