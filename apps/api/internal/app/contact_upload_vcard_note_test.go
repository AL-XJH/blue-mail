package app

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestContactUploadVCardDuplicateNotes(t *testing.T) {
	owner, _ := searchTestUsers(t, newTestApp(t))
	original := createGroupedContactFixture(t, owner, "existing@example.test")
	var data strings.Builder
	card := func(fields string) int {
		row := strings.Count(data.String(), "\n") + 1
		data.WriteString("BEGIN:VCARD\nVERSION:4.0\n" + fields + "\nEND:VCARD\n")
		return row
	}
	card("FN:Single\nNOTE:first\\nsecond\nEMAIL:single@example.test\nCATEGORIES:Accepted")
	wantErrors := []contactImportError{}
	for _, tc := range []struct {
		notes  string
		emails []string
	}{
		{"NOTE:first\nNOTE:second", []string{"different-one@example.test", "different-two@example.test"}},
		{"NOTE:keep\nNOTE:", []string{"empty-last@example.test"}},
		{"NOTE:\nNOTE:later", []string{"empty-first@example.test"}},
		{"NOTE:\nNOTE:", []string{"both-empty@example.test"}},
		{"NOTE:same\nNOTE:same", []string{"same@example.test"}},
		{"item1.note;LANGUAGE=zh:备注\nitem2.NOTE;LANGUAGE=en:Other", []string{"grouped@example.test"}},
		{"NOTE:first\\nline\n continuation\nNOTE;ENCODING=QUOTED-PRINTABLE:=E5=A4=87=E6=B3=A8", []string{"encoded@example.test"}},
		{"NOTE:first\nNOTE:second", nil},
		{"NOTE:first\nNOTE:second", []string{original.Email, "new@example.test"}},
	} {
		fields := "FN:Rejected\n" + tc.notes + "\nCATEGORIES:Rejected"
		for _, email := range tc.emails {
			fields += "\nEMAIL:" + email
		}
		row := card(fields)
		for range max(1, len(tc.emails)) {
			wantErrors = append(wantErrors, contactImportError{Row: row, Error: "multiple NOTE properties"})
		}
	}
	card("FN:No note\nEMAIL:none@example.test\nCATEGORIES:Accepted")
	card("FN:Empty note\nNOTE:\nEMAIL:empty@example.test\nCATEGORIES:Accepted")
	wantContacts := map[string]Contact{original.Email: original}
	wantNotes := map[string]string{
		"single@example.test": "first\nsecond",
		"none@example.test":   "",
		"empty@example.test":  "",
	}
	out := sendContactFile(t, owner, "text/vcard", data.String(), 200)
	if out.Total != len(wantErrors)+len(wantNotes) || out.Imported != len(wantNotes) || out.Duplicates != 0 || out.Failed != len(wantErrors) || out.GroupsCreated != 1 || out.MembershipsAdded != len(wantNotes) || out.ErrorsTruncated || !slices.Equal(out.Errors, wantErrors) {
		t.Errorf("upload = %+v, want errors %v", out, wantErrors)
	}
	items := importedContacts(t, owner)
	for email, note := range wantNotes {
		item, ok := items[email]
		if !ok || item.Note != note {
			t.Errorf("contact %s note=%q present=%t, want %q", email, item.Note, ok, note)
		}
		wantContacts[email] = item
	}
	if !maps.Equal(items, wantContacts) {
		t.Error("rejected cards inserted contacts or changed the existing contact")
	}
	groups := searchTestList[contactGroup](t, owner, contactGroupPath)
	wantMembers := []string{items["single@example.test"].ID, items["none@example.test"].ID, items["empty@example.test"].ID}
	slices.Sort(wantMembers)
	if len(groups) != 1 {
		t.Fatalf("groups=%d, want only the group from accepted cards", len(groups))
	}
	members := slices.Clone(groups[0].ContactIDs)
	slices.Sort(members)
	if groups[0].Name != "Accepted" || !slices.Equal(members, wantMembers) {
		t.Error("group membership includes rejected cards or omits accepted cards")
	}
	again := sendContactFile(t, owner, "application/json", jsonEncode(contactUpload{Format: "vcard", Data: data.String()}), 200)
	if again.Total != out.Total || again.Imported != 0 || again.Duplicates != len(wantNotes) || again.Failed != len(wantErrors) || again.GroupsCreated != 0 || again.MembershipsAdded != 0 || again.ErrorsTruncated || !slices.Equal(again.Errors, wantErrors) {
		t.Errorf("replay = %+v", again)
	}
	if !maps.Equal(importedContacts(t, owner), items) {
		t.Error("replay changed contacts")
	}
	if replayGroups := searchTestList[contactGroup](t, owner, contactGroupPath); len(replayGroups) != 1 || replayGroups[0].ID != groups[0].ID || !slices.Equal(replayGroups[0].ContactIDs, groups[0].ContactIDs) {
		t.Error("replay changed groups")
	}
	const corrected = "BEGIN:VCARD\nVERSION:4.0\nFN:Corrected\nNOTE:kept after correction\nEMAIL:different-one@example.test\nEMAIL:different-two@example.test\nCATEGORIES:Corrected\nEND:VCARD\n"
	retry := sendContactFile(t, owner, "text/vcard", corrected, 200)
	if retry.Total != 2 || retry.Imported != 2 || retry.Duplicates != 0 || retry.Failed != 0 || len(retry.Errors) != 0 || retry.GroupsCreated != 1 || retry.MembershipsAdded != 2 {
		t.Errorf("corrected upload = %+v", retry)
	}
	items = importedContacts(t, owner)
	for _, email := range []string{"different-one@example.test", "different-two@example.test"} {
		if item, ok := items[email]; !ok || item.Name != "Corrected" || item.Note != "kept after correction" {
			t.Errorf("corrected contact %s was not imported with its name and note", email)
		}
	}
	if items[original.Email] != original {
		t.Error("corrected upload changed the existing contact")
	}
}
