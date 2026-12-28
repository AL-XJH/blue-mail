package app

import (
	"encoding/csv"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	maxContactImportBytes  = 4 << 20
	maxContactImportRows   = 5000
	maxContactImportErrors = 50
)

var errContactImportLimit = errors.New("contact import limit exceeded")

type contactImportError struct {
	Row   int    `json:"row"`
	Error string `json:"error"`
}

type contactUploadResult struct {
	Total            int                  `json:"total"`
	Imported         int                  `json:"imported"`
	Duplicates       int                  `json:"duplicates"`
	Failed           int                  `json:"failed"`
	Errors           []contactImportError `json:"errors"`
	ErrorsTruncated  bool                 `json:"errorsTruncated"`
	GroupsCreated    int                  `json:"groupsCreated"`
	MembershipsAdded int                  `json:"membershipsAdded"`
}

type contactImportEntry struct {
	name, email, note string
	groups            []string
}

type contactImportBatch struct {
	result      contactUploadResult
	entries     []contactImportEntry
	memberships int
}

// Count each address (or one failure for a record without an address). Never
// echo file contents or parser/driver errors in the per-row diagnostics.
func (b *contactImportBatch) add(row int, entry contactImportEntry, problem string) error {
	if b.result.Total >= maxContactImportRows {
		return errContactImportLimit
	}
	b.result.Total++
	if problem == "" {
		email, err := normalizeEmailStrict(entry.email)
		entry.email = email
		entry.name = strings.TrimSpace(entry.name)
		if entry.name == "" {
			entry.name = email
		}
		entry.note = strings.TrimSpace(entry.note)
		switch {
		case err != nil || !validRecipientAddress(email):
			problem = "invalid email"
		case len(entry.name) > 120*utf8.UTFMax || validateDisplayText(entry.name, 120, false) != nil:
			problem = "invalid name"
		case len(entry.note) > 2000*utf8.UTFMax || validateDisplayText(entry.note, 2000, true) != nil:
			problem = "invalid note"
		default:
			b.memberships += len(entry.groups)
			if b.memberships > maxContactMemberships {
				return errContactImportLimit
			}
			for _, group := range entry.groups {
				if len(group) > 80*utf8.UTFMax || !validContactGroupName(group) {
					problem = "invalid group name"
					break
				}
			}
		}
	}
	if problem == "" {
		b.entries = append(b.entries, entry)
		return nil
	}
	b.result.Failed++
	if len(b.result.Errors) < maxContactImportErrors {
		b.result.Errors = append(b.result.Errors, contactImportError{row, problem})
	} else {
		b.result.ErrorsTruncated = true
	}
	return nil
}

var contactCSVUnescape = strings.NewReplacer("\\\\", "\\", "\\;", ";")

// Split before unescaping, so group names containing the delimiter survive
// a round trip. CSV uses semicolons, vCard CATEGORIES uses commas.
func splitContactValues(value string, sep byte, vcard bool) []string {
	var values []string
	decode := func(part string) string {
		if vcard {
			return strings.TrimSpace(contactCardUnescape.Replace(part))
		}
		return strings.TrimSpace(contactCSVUnescape.Replace(part))
	}
	start := 0
	for i := 0; i < len(value); i++ {
		if value[i] == '\\' {
			i++
			continue
		}
		if value[i] == sep {
			values = append(values, decode(value[start:i]))
			if len(values) > maxContactGroups {
				return values
			}
			start = i + 1
		}
	}
	return append(values, decode(value[start:]))
}

func contactCSVField(value string) string {
	if len(value) > 1 && value[0] == '\'' && strings.ContainsAny(value[1:2], "'=+-@") {
		return value[1:]
	}
	return value
}

func parseContactUploadCSV(data string, b *contactImportBatch) error {
	// Bound csv.Reader's per-column metadata even on a delimiter-only upload.
	if strings.Count(data, ",") > 250000 {
		return errContactImportLimit
	}
	reader := csv.NewReader(strings.NewReader(data))
	header, err := reader.Read()
	if err != nil || len(header) > 256 {
		return errors.New("invalid CSV header")
	}
	fields := make(map[string]int)
	var emails []int
	for i, col := range header {
		key := strings.ToLower(strings.TrimSpace(col))
		switch key {
		case "email", "e-mail", "email address", "e-mail address", "邮箱", "电子邮件", "电子邮箱", "邮箱地址", "电子邮件地址", "e-mail 1 - value", "e-mail 2 - value", "e-mail 3 - value", "email 1 - value", "email 2 - value", "email 3 - value":
			emails = append(emails, i)
			continue
		case "name", "full name", "display name", "姓名", "名称":
			key = "name"
		case "note", "notes", "备注":
			key = "note"
		case "groups", "group", "categories", "分组", "标签":
			key = "groups"
		case "first name", "given name", "名":
			key = "first"
		case "last name", "family name", "姓":
			key = "last"
		default:
			continue
		}
		if _, ok := fields[key]; ok {
			return errors.New("ambiguous CSV header")
		}
		fields[key] = i
	}
	if len(emails) == 0 {
		return errors.New("CSV email column is required")
	}
	for {
		record, err := reader.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			var parseErr *csv.ParseError
			if !errors.As(err, &parseErr) {
				return errors.New("invalid CSV")
			}
			if err := b.add(parseErr.StartLine, contactImportEntry{}, "invalid CSV record"); err != nil {
				return err
			}
			continue
		}
		row, _ := reader.FieldPos(0)
		get := func(key string) string {
			if idx, ok := fields[key]; ok {
				return contactCSVField(record[idx])
			}
			return ""
		}
		name := get("name")
		if strings.TrimSpace(name) == "" {
			name = strings.TrimSpace(get("first") + " " + get("last"))
		}
		entry := contactImportEntry{name: strings.TrimSpace(name), note: strings.TrimSpace(get("note"))}
		if groups := strings.TrimSpace(get("groups")); groups != "" {
			entry.groups = splitContactValues(groups, ';', false)
		}
		found := false
		for _, i := range emails {
			entry.email = contactCSVField(strings.TrimSpace(record[i]))
			if entry.email == "" {
				continue
			}
			found = true
			if err := b.add(row, entry, ""); err != nil {
				return err
			}
		}
		if !found {
			if err := b.add(row, entry, "missing email"); err != nil {
				return err
			}
		}
	}
}
