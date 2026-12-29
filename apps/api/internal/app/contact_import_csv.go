package app

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Numbered email columns are independent, including sparse rows.
func contactCSVColumn(header string) string {
	label := strings.ToLower(strings.Join(strings.Fields(header), " "))
	switch label {
	case "name", "display name", "full name", "姓名", "显示名称", "名称", "顯示名稱", "名稱":
		return "name"
	case "first name", "given name", "名":
		return "first"
	case "last name", "family name", "姓":
		return "last"
	case "note", "notes", "备注", "備註":
		return "note"
	case "email", "e-mail", "email address", "e-mail address", "primary email", "邮箱", "邮箱地址", "电子邮箱", "邮件地址", "郵箱", "郵箱地址", "電子郵箱", "郵件地址":
		return "email1"
	case "secondary email":
		return "email2"
	}
	// Outlook uses an unnumbered first address and independent display
	// names. Localized headers can omit spaces around the number.
	for _, prefix := range []string{"电子邮件", "電子郵件"} {
		rest, ok := strings.CutPrefix(label, prefix)
		if !ok {
			continue
		}
		for _, suffix := range []string{"地址", "显示名称", "顯示名稱"} {
			if index, ok := strings.CutSuffix(rest, suffix); ok {
				return contactCSVNumberedColumn(strings.TrimSpace(index), suffix)
			}
		}
		return ""
	}
	// E-mail 1 - Value, Email 2 - Value, E-mail 2 Address, etc.
	label = strings.Replace(label, "e-mail ", "email ", 1)
	if label == "email display name" {
		return "display1"
	}
	if rest, ok := strings.CutPrefix(label, "email "); ok {
		index, suffix, _ := strings.Cut(rest, " ")
		return contactCSVNumberedColumn(index, suffix)
	}
	return ""
}

func contactCSVNumberedColumn(index, suffix string) string {
	if index == "" {
		index = "1"
	}
	n, err := strconv.Atoi(index)
	if err != nil || n < 1 || n > 256 || strconv.Itoa(n) != index {
		return ""
	}
	switch suffix {
	case "- value", "address", "", "地址":
		return "email" + index
	case "display name", "显示名称", "顯示名稱":
		return "display" + index
	}
	return ""
}

// Honor a spreadsheet's optional first-line separator declaration. Otherwise
// choose from the header alone, since other delimiters may be literal characters
// in custom column names. Prefer comma when multiple delimited headers match.
func readContactCSVHeader(data string) (*csv.Reader, []string, error) {
	delimiters := []rune{',', ';', '\t'}
	if line, rest, ok := strings.Cut(data, "\n"); ok {
		line = strings.TrimSuffix(line, "\r")
		if len(line) == 5 && strings.EqualFold(line[:4], "sep=") {
			switch line[4] {
			case ',', ';', '\t':
				delimiters = []rune{rune(line[4])}
				data = rest
			default:
				return nil, nil, errors.New("unsupported CSV separator declaration")
			}
		}
	}
	validHeader := false
	var singleColumnReader *csv.Reader
	var singleColumnHeader []string
	for _, delimiter := range delimiters {
		reader := csv.NewReader(strings.NewReader(data))
		reader.Comma = delimiter
		header, err := reader.Read()
		if err != nil {
			continue
		}
		validHeader = validHeader || len(header) <= 256
		for _, field := range header {
			if strings.HasPrefix(contactCSVColumn(field), "email") {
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
func (src *contactImportSource) parseContactCSV(data string) ([]contactFields, error) {
	// encoding/csv allocates per field before checking record width. Bound
	// delimiter-heavy input even within the JSON body limit.
	separatorCount := strings.Count(data, ",") + strings.Count(data, ";") + strings.Count(data, "\t")
	if separatorCount > 256*(maxContactImportItems+1) || strings.ContainsAny(data, "\u0000\ufffd") {
		return nil, errors.New("invalid or excessively wide CSV")
	}
	data = strings.TrimPrefix(data, "\ufeff")
	reader, header, err := readContactCSVHeader(data)
	if err != nil {
		return nil, err
	}
	if len(header) > 256 {
		return nil, errors.New("invalid CSV header")
	}
	columns := make(map[string]int)
	var addresses []string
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
			addresses = append(addresses, key)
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
		for _, key := range addresses {
			col := columns[key]
			if strings.TrimSpace(row[col]) == "" {
				continue
			}
			if len(items) >= maxContactImportItems {
				return nil, errors.New("too many CSV email addresses")
			}
			contact := fields
			contact.Email = &row[col]
			if contact.Name == nil {
				if display := field("display" + strings.TrimPrefix(key, "email")); display != "" {
					contact.Name = &display
				}
			}
			items = append(items, contact)
		}
		if err := src.record(record, len(items)-before); err != nil {
			return nil, fmt.Errorf("CSV record %d: %w", record, err)
		}
	}
	return items, nil
}
