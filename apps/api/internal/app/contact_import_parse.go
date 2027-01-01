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
		email, err := contactEmail(entry.email)
		entry.email = email
		entry.name = strings.TrimSpace(entry.name)
		if entry.name == "" {
			entry.name = email
		}
		nameLimit := contactNameLimit(entry.name, email)
		entry.note = strings.TrimSpace(entry.note)
		switch {
		case err != nil:
			problem = "invalid email"
		case len(entry.name) > nameLimit*utf8.UTFMax || validateDisplayText(entry.name, nameLimit, false) != nil:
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

// Reject the whole record but count each address against the same limits
// as individual field validation failures.
func (b *contactImportBatch) rejectRecord(row, addresses int, problem string) error {
	for range max(1, addresses) {
		if err := b.add(row, contactImportEntry{}, problem); err != nil {
			return err
		}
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

func contactUploadCSVColumn(col string) string {
	if key := contactCSVColumn(col); key != "" {
		return key
	}
	// File uploads also accept group columns and two legacy email aliases.
	switch strings.ToLower(strings.TrimSpace(col)) {
	case "电子邮件", "邮箱地址":
		return "email1"
	case "groups", "group", "categories", "分组", "标签":
		return "groups"
	}
	return ""
}

func parseContactUploadCSV(data string, b *contactImportBatch) error {
	reader, header, err := readContactCSVHeader(data, contactUploadCSVColumn)
	if err != nil || len(header) > maxContactCSVColumns {
		return errors.New("invalid CSV header")
	}
	// Within the original allocation budget, keep reporting mismatched rows
	// individually. Above it, check actual record widths before allocating.
	if strings.Count(data, string(reader.Comma)) > 250000 && contactCSVTooWide(data, byte(reader.Comma), false) {
		return errContactImportLimit
	}
	fields := make(map[string]int)
	var emails []int
	for i, col := range header {
		key := contactUploadCSVColumn(col)
		if key == "" {
			continue
		}
		if strings.HasPrefix(key, "email") {
			emails = append(emails, i)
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
			// Only a field count mismatch returns a complete record. Other
			// parse errors can leave a partial row with ambiguous columns.
			addresses := 0
			if parseErr.Err == csv.ErrFieldCount {
				for _, i := range emails {
					if i < len(record) && strings.TrimSpace(record[i]) != "" {
						addresses++
					}
				}
			}
			if err := b.rejectRecord(parseErr.StartLine, addresses, "invalid CSV record"); err != nil {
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
