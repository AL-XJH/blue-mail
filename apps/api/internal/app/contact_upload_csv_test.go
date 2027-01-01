package app

import (
	"bytes"
	"encoding/csv"
	"errors"
	"mime/multipart"
	"slices"
	"strings"
	"testing"
)

func TestContactUploadCSVSpreadsheetDelimiters(t *testing.T) {
	for _, tc := range []struct {
		name, transport string
		separator       rune
		declared        bool
	}{
		{"comma", "raw", ',', false},
		{"semicolon", "json", ';', false},
		{"tab", "multipart", '\t', false},
		{"declared comma", "multipart", ',', true},
		{"declared semicolon", "raw", ';', true},
		{"declared tab", "json", '\t', true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, _ := searchTestUsers(t, newTestApp(t))
			var data bytes.Buffer
			offset := 0
			if tc.declared {
				data.WriteString("\ufeffSEP=" + string(tc.separator) + "\r\n")
				offset = 1
			}
			writer := csv.NewWriter(&data)
			writer.Comma = tc.separator
			writer.UseCRLF = tc.declared
			const note = "line 1\nline 2, tab\tsemi;"
			if err := writer.WriteAll([][]string{
				{"Email 1", "Email 2", "Name", "Notes", "Groups"},
				{"one@example.test", "two@example.test", "Test Person", note, `Team;R\;D`},
				{"one@example.test", "", "Ignored", "ignored", "Team"},
				{"broken", "three@example.test", "Other", "ok", "Team"},
				{"four@example.test", "five@example.test"},
				{"", "", "Missing", "", "Team"},
				{"last@example.test", "", "Last", "", ""},
			}); err != nil {
				t.Fatal(err)
			}
			typ, body := "text/csv; charset=utf-8", data.String()
			switch tc.transport {
			case "json":
				typ, body = "application/json", jsonEncode(contactUpload{Format: "csv", Data: body})
			case "multipart":
				var payload bytes.Buffer
				form := multipart.NewWriter(&payload)
				file, err := form.CreateFormFile("file", "contacts.csv")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.Write(data.Bytes()); err != nil {
					t.Fatal(err)
				}
				if err := form.Close(); err != nil {
					t.Fatal(err)
				}
				typ, body = form.FormDataContentType(), payload.String()
			}
			wantErrors := []contactImportError{
				{5 + offset, "invalid email"},
				{6 + offset, "invalid CSV record"}, {6 + offset, "invalid CSV record"},
				{7 + offset, "missing email"},
			}
			out := sendContactFile(t, owner, typ, body, 200)
			if out.Total != 9 || out.Imported != 4 || out.Duplicates != 1 || out.Failed != 4 || out.GroupsCreated != 2 || out.MembershipsAdded != 5 || !slices.Equal(out.Errors, wantErrors) {
				t.Fatalf("result = %+v, want errors %v", out, wantErrors)
			}
			items := importedContacts(t, owner)
			if len(items) != 4 || items["one@example.test"].Name != "Test Person" || items["one@example.test"].Note != note || items["two@example.test"].Note != note || items["three@example.test"].Name != "Other" || items["last@example.test"].Name != "Last" {
				t.Fatalf("imported contacts = %+v", items)
			}
			groups := searchTestList[contactGroup](t, owner, contactGroupPath)
			if len(groups) != 2 {
				t.Fatalf("groups = %+v", groups)
			}
			for _, group := range groups {
				want := []string{items["one@example.test"].ID, items["two@example.test"].ID}
				switch group.Name {
				case "Team":
					want = append(want, items["three@example.test"].ID)
				case "R;D":
				default:
					t.Fatalf("unexpected group %q", group.Name)
				}
				slices.Sort(want)
				got := slices.Clone(group.ContactIDs)
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Fatalf("group %q members = %v, want %v", group.Name, group.ContactIDs, want)
				}
			}
			again := sendContactFile(t, owner, typ, body, 200)
			if again.Total != 9 || again.Imported != 0 || again.Duplicates != 5 || again.Failed != 4 || again.GroupsCreated != 0 || again.MembershipsAdded != 0 || !slices.Equal(again.Errors, wantErrors) {
				t.Fatalf("replay = %+v", again)
			}
		})
	}
}

func TestContactUploadCSVSeparatorSelection(t *testing.T) {
	for _, tc := range []struct {
		name, data, email string
		failed, errorRow  int
		rejected          bool
	}{
		{"legacy semicolon", "电子邮件;邮箱地址;标签\na@example.test;b@example.test;Team\n", "a@example.test", 0, 0, false},
		{"legacy tab", "sep=\t\n邮箱地址\t分组\na@example.test\tTeam\n", "a@example.test", 0, 0, false},
		{"declared wins", "sep=;\r\nemail,custom;email;name\r\nignored, value;a@example.test;Display Name\r\n", "a@example.test", 0, 0, false},
		{"comma wins", "email,notes;email\na@example.test,ignored;b@example.test\nignored;c@example.test\n", "a@example.test", 1, 3, false},
		{"blank lines", "\r\n\r\nemail;name\r\na@example.test;A\r\nbad\r\n", "a@example.test", 1, 5, false},
		{"unsupported declaration", "sep=|\nemail|name\na@example.test|A\n", "", 0, 0, true},
		{"declaration mismatch", "sep=;\nemail,name\na@example.test,A\n", "", 0, 0, true},
		{"ambiguous columns", "email;name;name\na@example.test;A;B\n", "", 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var batch contactImportBatch
			err := parseContactUploadCSV(tc.data, &batch)
			if tc.rejected {
				if err == nil || len(batch.entries) != 0 {
					t.Fatalf("expected rejection, err=%v batch=%+v", err, batch)
				}
				return
			}
			if err != nil || len(batch.entries) == 0 || batch.entries[0].email != tc.email || batch.result.Failed != tc.failed {
				t.Fatalf("parse err=%v batch=%+v", err, batch)
			}
			if tc.failed > 0 && (len(batch.result.Errors) != tc.failed || batch.result.Errors[0].Row != tc.errorRow) {
				t.Fatalf("errors = %v, want row %d", batch.result.Errors, tc.errorRow)
			}
		})
	}
}

func TestContactUploadCSVDelimiterWidthLimits(t *testing.T) {
	for _, delimiter := range []string{",", ";", "\t"} {
		t.Run(delimiter, func(t *testing.T) {
			header := "sep=" + delimiter + "\nemail" + delimiter + "notes\n"
			var batch contactImportBatch
			err := parseContactUploadCSV(header+"a@example.test"+delimiter+"ok\n"+strings.Repeat(delimiter, 250001), &batch)
			if !errors.Is(err, errContactImportLimit) || len(batch.entries) != 0 {
				t.Fatalf("wide row err=%v entries=%d", err, len(batch.entries))
			}
			// Separators inside quoted, multiline notes do not add columns.
			note := "first\n" + strings.Repeat(delimiter, 1600) + "\nlast"
			data := header + strings.Repeat("a@example.test"+delimiter+"\""+note+"\"\n", 160)
			batch = contactImportBatch{}
			if err := parseContactUploadCSV(data, &batch); err != nil || len(batch.entries) != 160 || batch.entries[0].note != note {
				t.Fatalf("quoted notes err=%v entries=%d", err, len(batch.entries))
			}
		})
	}
}
