package app

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// Read text from Blue Mail's UTF-8 export and common vCard 2.1/3/4 address
// books. Never fetch referenced data or decode attachments.
// One card expands to one contact per EMAIL, in file order.
func (src *contactImportSource) parseContactVCards(data string) ([]contactFields, error) {
	var items []contactFields
	var fields contactFields
	var emails []string
	var structuredName string
	var inCard bool
	var version string
	number := 0
	consume := func(line string) error {
		if line == "" {
			return nil
		}
		if strings.EqualFold(line, "BEGIN:VCARD") {
			if inCard {
				return errors.New("nested card")
			}
			number++
			inCard, version = true, ""
			fields, emails = contactFields{}, nil
			structuredName = ""
			return nil
		}
		if !inCard {
			return errors.New("expected BEGIN:VCARD")
		}
		if strings.EqualFold(line, "END:VCARD") {
			if version == "" {
				return errors.New("VERSION is required")
			}
			if err := src.record(number, len(emails)); err != nil {
				return err
			}
			if fields.Name == nil && structuredName != "" {
				name := structuredName
				fields.Name = &name
			}
			for _, email := range emails {
				fields.Email = &email
				items = append(items, fields)
			}
			inCard = false
			return nil
		}
		field, err := contactVCardProperty(line, version == "2.1")
		if err != nil {
			// N was previously ignored. Unsupported N parameters must not
			// prevent otherwise valid cards from importing.
			if field.key == "N" {
				return nil
			}
			return err
		}
		if field.key == "N" {
			if fields.Name == nil && structuredName == "" {
				structuredName = contactVCardStructuredName(field)
			}
			return nil
		}
		value, err := field.decode(field.raw)
		if err != nil {
			return err
		}
		switch field.key {
		case "VERSION":
			if version != "" || (value != "2.1" && value != "3.0" && value != "4.0") {
				return errors.New("expected one VERSION of 2.1, 3.0 or 4.0")
			}
			version = value
		case "FN":
			if fields.Name != nil {
				return errors.New("multiple FN properties")
			}
			fields.Name = &value
		case "NOTE":
			if fields.Note != nil {
				return errors.New("multiple NOTE properties")
			}
			fields.Note = &value
		case "EMAIL":
			if src.skipMissing && strings.TrimSpace(value) == "" {
				break
			}
			if len(items)+len(emails) >= maxContactImportItems {
				return errors.New("too many email addresses")
			}
			emails = append(emails, value)
		}
		return nil
	}
	// Unfold before interpreting escapes. Bound logical lines independently of
	// the request limit, including input made of thousands of continuations.
	var line bytes.Buffer
	var checked, qp, photo, legacyPhoto bool
	for part := range strings.SplitSeq(strings.TrimPrefix(data, "\ufeff"), "\n") {
		part = strings.TrimSuffix(part, "\r")
		if strings.ContainsAny(part, "\r\x00") {
			return nil, errors.New("invalid vCard text")
		}
		folded := strings.HasPrefix(part, " ") || strings.HasPrefix(part, "\t")
		if photo {
			// Some 2.1 writers wrap BASE64 without the usual indentation.
			// Stop at a blank line or the next property, even without a gap.
			if folded || (legacyPhoto && isVCardBase64Line(part)) {
				continue
			}
			photo, legacyPhoto = false, false
		}
		// vCard 2.1 quoted-printable soft breaks do not require indentation.
		// Inspect the header at most once per continued property. Literal
		// trailing equals signs in unencoded fields never join the next line.
		endsEquals := line.Len() > 0 && line.Bytes()[line.Len()-1] == '='
		if version == "2.1" && endsEquals && !checked {
			field, err := contactVCardProperty(line.String(), true)
			checked, qp = true, err == nil && field.qp
		}
		if qp && endsEquals {
			line.Truncate(line.Len() - 1)
		} else if folded {
			if line.Len() == 0 {
				return nil, errors.New("unexpected vCard continuation")
			}
			part = part[1:]
		} else {
			if err := consume(line.String()); err != nil {
				return nil, fmt.Errorf("vCard %d: %w", max(1, number), err)
			}
			line.Reset()
			checked, qp = false, false
			// Discard photos before accumulating logical lines. The HTTP body
			// limit still applies and no image or reference is ever decoded.
			if inCard {
				photo, legacyPhoto = contactVCardPhoto(part, version == "2.1")
				if photo {
					continue
				}
			}
		}
		if line.Len()+len(part) > 16<<10 {
			return nil, errors.New("vCard property too long")
		}
		line.WriteString(part)
	}
	if err := consume(line.String()); err != nil {
		return nil, fmt.Errorf("vCard %d: %w", max(1, number), err)
	}
	if inCard {
		return nil, fmt.Errorf("vCard %d: missing END:VCARD", number)
	}
	return items, nil
}

func contactVCardPhoto(part string, legacy bool) (photo, bareBase64 bool) {
	header, _, ok := strings.Cut(part, ":")
	if !ok {
		return false, false
	}
	key, params, _ := strings.Cut(header, ";")
	if _, name, grouped := strings.Cut(key, "."); grouped {
		key = name
	}
	if !strings.EqualFold(key, "PHOTO") {
		return false, false
	}
	if legacy {
		for param := range strings.SplitSeq(params, ";") {
			if strings.EqualFold(param, "ENCODING=BASE64") || strings.EqualFold(param, "BASE64") {
				return true, true
			}
		}
	}
	return true, false
}

func isVCardBase64Line(line string) bool {
	if line == "" {
		return false
	}
	for _, r := range line {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '+' || r == '/' || r == '=') {
			return false
		}
	}
	return true
}

type contactVCardField struct {
	key, raw string
	qp       bool
	charset  *charmap.Charmap
}

// Split only outside quoted parameters (e.g. ALTREP="cid:..."), so their
// contents cannot become part of the display name or address.
func contactVCardProperty(line string, legacy bool) (contactVCardField, error) {
	quoted := false
	var field contactVCardField
	var charset string
	start := 0
	for i, ch := range line {
		if ch == '"' {
			quoted = !quoted
		}
		if quoted || (ch != ':' && ch != ';') {
			continue
		}
		part := line[start:i]
		if start == 0 {
			if _, name, grouped := strings.Cut(part, "."); grouped {
				part = name
			}
			field.key = strings.ToUpper(part)
			switch field.key {
			case "", "BEGIN", "END":
				return field, errors.New("invalid property")
			case "VERSION", "FN", "N", "EMAIL", "NOTE":
			default:
				if !legacy {
					return contactVCardField{}, nil
				}
				// Ignored 2.1 properties such as ADR and ORG can still
				// span unindented lines. Inspect only their encoding so
				// continuation text cannot be mistaken for another EMAIL.
				field.key = ""
			}
		} else if field.key == "" {
			name, value, _ := strings.Cut(part, "=")
			if strings.EqualFold(name, "ENCODING") && strings.EqualFold(strings.Trim(value, "\""), "QUOTED-PRINTABLE") {
				field.qp = true
			}
		} else {
			name, value, ok := strings.Cut(part, "=")
			if legacy && field.key == "EMAIL" && !ok {
				// Common 2.1 exports use EMAIL;INTERNET;HOME;PREF.
				switch strings.ToUpper(name) {
				case "INTERNET", "HOME", "WORK", "PREF":
					ok = true
				}
			}
			if !ok || name == "" {
				return field, errors.New("invalid property parameter")
			}
			value = strings.Trim(value, "\"")
			switch strings.ToUpper(name) {
			case "ENCODING":
				if !legacy || field.qp || field.key == "VERSION" || !strings.EqualFold(value, "QUOTED-PRINTABLE") {
					return field, errors.New("unsupported contact encoding")
				}
				field.qp = true
			case "CHARSET":
				value = strings.ToUpper(value)
				if charset != "" && value != charset {
					return field, errors.New("conflicting contact character sets")
				}
				charset = value
				switch {
				case charset == "UTF-8":
				case legacy && field.key != "VERSION" && charset == "ISO-8859-1":
					field.charset = charmap.ISO8859_1
				case legacy && field.key != "VERSION" && charset == "WINDOWS-1252":
					field.charset = charmap.Windows1252
				default:
					return field, errors.New("unsupported contact character set")
				}
			case "VALUE":
				if !strings.EqualFold(value, "text") {
					return field, errors.New("expected a text property")
				}
			}
		}
		if ch == ':' {
			if field.key == "" {
				return field, nil
			}
			// The import API receives Unicode strings. Quoted-printable preserves
			// the original legacy bytes across that boundary.
			if field.charset != nil && !field.qp {
				return field, errors.New("legacy contact character sets require quoted-printable")
			}
			field.raw = line[i+1:]
			return field, nil
		}
		start = i + 1
	}
	if field.key == "" && start > 0 {
		return contactVCardField{}, nil
	}
	return field, errors.New("invalid property")
}

// N stores family, given, additional, prefix, and suffix components. Each
// component can contain a list. Split before decoding escaped punctuation.
func contactVCardStructuredName(field contactVCardField) string {
	raw := field.raw
	var components [5][]string
	component, start := 0, 0
	for i := 0; i <= len(raw); i++ {
		if i < len(raw) {
			switch raw[i] {
			case '\\':
				if i+1 == len(raw) {
					return ""
				}
				i++
				continue
			case ',', ';':
			default:
				continue
			}
		}
		part, err := field.decode(raw[start:i])
		if err != nil {
			return ""
		}
		if part = strings.TrimSpace(part); part != "" {
			components[component] = append(components[component], part)
		}
		if i < len(raw) && raw[i] == ';' {
			component++
			if component == len(components) {
				return ""
			}
		}
		start = i + 1
	}
	var parts []string
	for _, i := range [...]int{3, 1, 2, 0, 4} {
		parts = append(parts, components[i]...)
	}
	name := strings.Join(parts, " ")
	if validateDisplayText(name, 120, false) != nil {
		return ""
	}
	return name
}

func (field contactVCardField) decode(raw string) (string, error) {
	var text strings.Builder
	for i := 0; i < len(raw); i++ {
		// Decode once, after splitting N. Encoded punctuation such as
		// =3B or =5C is data, never a component separator or escape.
		if field.qp && raw[i] == '=' {
			var b [1]byte
			if i+2 >= len(raw) {
				return "", errors.New("incomplete quoted-printable escape")
			}
			if _, err := hex.Decode(b[:], []byte(raw[i+1:i+3])); err != nil {
				return "", errors.New("invalid quoted-printable escape")
			}
			text.WriteByte(b[0])
			i += 2
			continue
		}
		if raw[i] != '\\' {
			if field.charset != nil && raw[i] >= utf8.RuneSelf {
				return "", errors.New("non-ASCII byte in quoted-printable contact text")
			}
			text.WriteByte(raw[i])
			continue
		}
		i++
		if i == len(raw) {
			return "", errors.New("unfinished escape")
		}
		switch raw[i] {
		case 'n', 'N':
			text.WriteByte('\n')
		case '\\', ',', ';':
			text.WriteByte(raw[i])
		default:
			return "", errors.New("invalid escape")
		}
	}
	value := text.String()
	if field.charset != nil {
		var err error
		value, err = field.charset.NewDecoder().String(value)
		if err != nil || strings.ContainsRune(value, utf8.RuneError) {
			return "", errors.New("invalid legacy contact text")
		}
	}
	if field.qp && (!utf8.ValidString(value) || strings.ContainsRune(value, 0)) {
		return "", errors.New("invalid quoted-printable text")
	}
	return value, nil
}
