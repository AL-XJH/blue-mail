package app

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	maxContactCSVColumns = 256
	// Below this many separators the text importer can use csv.Reader's
	// normal field count checks without an additional pass over the records.
	contactCSVPreflightThreshold = maxContactCSVColumns * (maxContactImportItems + 1)
)

// encoding/csv allocates per field before checking the record width. Count
// only separators outside quoted fields, carrying the count across newlines.
// Leave malformed quotes to csv.Reader, which resumes on the next line.
func contactCSVTooWide(data string, delimiter byte, headerOnly bool) bool {
	columns := 1
	quoted := false
	for line := range strings.SplitSeq(data, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		for i := 0; i < len(line); i++ {
			if quoted {
				end := strings.IndexByte(line[i:], '"')
				if end < 0 {
					break
				}
				i += end
				if i+1 < len(line) && line[i+1] == '"' {
					i++
					continue
				}
				quoted = false
				if i+1 < len(line) && line[i+1] != delimiter {
					break
				}
			} else if line[i] == '"' {
				if i != 0 && line[i-1] != delimiter {
					break
				}
				quoted = true
			} else if line[i] == delimiter {
				columns++
				if columns > maxContactCSVColumns {
					return true
				}
			}
		}
		if !quoted {
			if headerOnly {
				return false
			}
			columns = 1
		}
	}
	return false
}

// Numbered email columns are independent, including sparse rows.
func contactCSVColumn(header string) string {
	label := strings.ToLower(strings.Join(strings.Fields(header), " "))
	switch label {
	case "name", "display name", "full name", "姓名", "显示名称", "名称":
		return "name"
	case "first name", "given name", "名":
		return "first"
	case "last name", "family name", "姓":
		return "last"
	case "note", "notes", "备注":
		return "note"
	case "email", "e-mail", "email address", "e-mail address", "primary email", "邮箱", "电子邮箱", "邮件地址", "电子邮件地址":
		return "email1"
	case "secondary email":
		return "email2"
	}
	// E-mail 1 - Value, Email 2 - Value, E-mail 2 Address, etc.
	label = strings.Replace(label, "e-mail ", "email ", 1)
	if rest, ok := strings.CutPrefix(label, "email "); ok {
		index, suffix, _ := strings.Cut(rest, " ")
		n, err := strconv.Atoi(index)
		if err == nil && n > 0 && n <= maxContactCSVColumns && strconv.Itoa(n) == index && (suffix == "- value" || suffix == "address" || suffix == "") {
			return "email" + index
		}
	}
	return ""
}

// Honor a spreadsheet's optional first-line separator declaration. Otherwise
// choose from the header alone, since other delimiters may be literal characters
// in custom column names. Prefer comma when multiple delimited headers match.
func readContactCSVHeader(data string, column func(string) string) (*csv.Reader, []string, error) {
	delimiters := []rune{',', ';', '\t'}
	if lineEnd := strings.IndexByte(data, '\n'); lineEnd >= 0 {
		line := strings.TrimSuffix(data[:lineEnd], "\r")
		if len(line) == 5 && strings.EqualFold(line[:4], "sep=") {
			switch line[4] {
			case ',', ';', '\t':
				delimiters = []rune{rune(line[4])}
				// Preserve the physical line count for file-upload diagnostics.
				data = data[lineEnd:]
			default:
				return nil, nil, errors.New("unsupported CSV separator declaration")
			}
		}
	}
	validHeader := false
	var singleColumnReader *csv.Reader
	var singleColumnHeader []string
	for _, delimiter := range delimiters {
		// Probe only the header. A bad data row must not change the dialect.
		if strings.Count(data, string(delimiter)) > contactCSVPreflightThreshold && contactCSVTooWide(data, byte(delimiter), true) {
			continue
		}
		reader := csv.NewReader(strings.NewReader(data))
		reader.Comma = delimiter
		header, err := reader.Read()
		if err != nil {
			continue
		}
		validHeader = validHeader || len(header) <= maxContactCSVColumns
		for _, field := range header {
			if strings.HasPrefix(column(field), "email") {
				if len(header) > 1 {
					return reader, header, nil
				}
				if singleColumnReader == nil {
					singleColumnReader, singleColumnHeader = reader, header
				}
				break
			}
		}
	}
	if singleColumnReader != nil {
		return singleColumnReader, singleColumnHeader, nil
	}
	if validHeader {
		return nil, nil, errors.New("CSV requires an email column")
	}
	return nil, nil, errors.New("invalid CSV header")
}

// CSV is UTF-8 with a required header. An empty name or note cell is omitted,
// so importing a sparse spreadsheet cannot erase it.
func parseContactCSV(data string) ([]contactFields, error) {
	data = strings.TrimPrefix(data, "\ufeff")
	reader, header, err := readContactCSVHeader(data, contactCSVColumn)
	if err != nil {
		return nil, err
	}
	if len(header) > maxContactCSVColumns {
		return nil, errors.New("invalid CSV header")
	}
	dense := strings.Count(data, string(reader.Comma)) > contactCSVPreflightThreshold
	if (dense && contactCSVTooWide(data, byte(reader.Comma), false)) || strings.ContainsAny(data, "\u0000\ufffd") {
		return nil, errors.New("invalid or excessively wide CSV")
	}
	columns := make(map[string]int)
	var addresses []int
	for i, h := range header {
		key := contactCSVColumn(h)
		if key == "" {
			continue
		}
		if _, exists := columns[key]; exists {
			return nil, fmt.Errorf("ambiguous CSV column %d", i+1)
		}
		columns[key] = i
		if strings.HasPrefix(key, "email") {
			addresses = append(addresses, i)
		}
	}
	var items []contactFields
	for record := 2; ; record++ {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("invalid CSV record %d", record)
		}
		field := func(key string) string {
			if i, ok := columns[key]; ok {
				return strings.TrimSpace(row[i])
			}
			return ""
		}
		var fields contactFields
		name := field("name")
		if name == "" {
			name = strings.TrimSpace(field("first") + " " + field("last"))
		}
		if name != "" {
			fields.Name = &name
		}
		if note := field("note"); note != "" {
			fields.Note = &note
		}
		before := len(items)
		for _, col := range addresses {
			if strings.TrimSpace(row[col]) == "" {
				continue
			}
			if len(items) >= maxContactImportItems {
				return nil, errors.New("too many CSV email addresses")
			}
			fields.Email = &row[col]
			items = append(items, fields)
		}
		if len(items) == before {
			return nil, fmt.Errorf("CSV record %d requires an email", record)
		}
	}
	return items, nil
}
