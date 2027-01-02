package app

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Read the UTF-8 text fields used by Blue Mail's .vcf export and common
// vCard 3/4 address books. Never fetch referenced data or decode attachments.
// One card expands to one contact per EMAIL, in file order.
func parseContactVCards(data string) ([]contactFields, error) {
	var items []contactFields
	var fields contactFields
	var emails []string
	var structuredName string
	var namePref int
	var inCard, version bool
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
			inCard, version = true, false
			fields, emails = contactFields{}, nil
			structuredName = ""
			namePref = 0
			return nil
		}
		if !inCard {
			return errors.New("expected BEGIN:VCARD")
		}
		if strings.EqualFold(line, "END:VCARD") {
			if !version || len(emails) == 0 {
				return errors.New("VERSION and EMAIL are required")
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
		key, value, pref, err := contactVCardProperty(line)
		if err != nil {
			// N was previously ignored. Unsupported N parameters must not
			// prevent otherwise valid cards from importing.
			if key == "N" {
				return nil
			}
			return err
		}
		switch key {
		case "VERSION":
			if version || (value != "3.0" && value != "4.0") {
				return errors.New("expected one VERSION of 3.0 or 4.0")
			}
			version = true
		case "FN":
			if fields.Name == nil {
				// An explicit empty FN still suppresses the N fallback.
				fields.Name = new(string)
			}
			*fields.Name, namePref = contactVCardPreferredName(*fields.Name, namePref, value, pref)
		case "N":
			if fields.Name == nil && structuredName == "" {
				structuredName = contactVCardStructuredName(value)
			}
		case "NOTE":
			if fields.Note != nil {
				return errors.New("multiple NOTE properties")
			}
			fields.Note = &value
		case "EMAIL":
			if len(items)+len(emails) >= maxContactImportItems {
				return errors.New("too many email addresses")
			}
			emails = append(emails, value)
		}
		return nil
	}
	// Unfold before interpreting escapes. Bound logical lines independently of
	// the request limit, including input made of thousands of continuations.
	var line strings.Builder
	for part := range strings.SplitSeq(strings.TrimPrefix(data, "\ufeff"), "\n") {
		part = strings.TrimSuffix(part, "\r")
		if strings.ContainsAny(part, "\r\x00") {
			return nil, errors.New("invalid vCard text")
		}
		if strings.HasPrefix(part, " ") || strings.HasPrefix(part, "\t") {
			if line.Len() == 0 {
				return nil, errors.New("unexpected vCard continuation")
			}
			part = part[1:]
		} else {
			if err := consume(line.String()); err != nil {
				return nil, fmt.Errorf("vCard %d: %w", max(1, number), err)
			}
			line.Reset()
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

// Keep the cursor across folds. Quoted values such as ALTREP="cid:part;extra"
// may contain both delimiters, even on opposite sides of a fold.
type contactVCardHeader struct {
	start, pos int
	quoted     bool
}

func (h *contactVCardHeader) next(line string) (string, byte) {
	for h.pos < len(line) {
		ch := line[h.pos]
		h.pos++
		if ch == '"' {
			h.quoted = !h.quoted
		}
		if !h.quoted && (ch == ':' || ch == ';') {
			part := line[h.start : h.pos-1]
			h.start = h.pos
			return part, ch
		}
	}
	return "", 0
}

// RFC 6350 ranks 1 through 100 ahead of an unspecified preference.
func contactVCardNamePreference(value string) int {
	value = strings.Trim(value, "\"")
	if len(value) <= 2 || value == "100" {
		if rank, err := strconv.ParseUint(value, 10, 8); err == nil && rank >= 1 && rank <= 100 {
			return int(rank)
		}
	}
	return 101
}

// Both import paths keep the first nonempty name at the best rank.
func contactVCardPreferredName(name string, pref int, candidate string, candidatePref int) (string, int) {
	candidate = strings.TrimSpace(candidate)
	if candidate != "" && (name == "" || candidatePref < pref) {
		return candidate, candidatePref
	}
	return name, pref
}

func contactVCardProperty(line string) (string, string, int, error) {
	var key string
	var header contactVCardHeader
	pref := 101
	for {
		part, sep := header.next(line)
		if sep == 0 {
			return key, "", pref, errors.New("invalid property")
		}
		if key == "" {
			if _, name, grouped := strings.Cut(part, "."); grouped {
				part = name
			}
			key = strings.ToUpper(part)
			switch key {
			case "", "BEGIN", "END":
				return "", "", pref, errors.New("invalid property")
			case "VERSION", "FN", "N", "EMAIL", "NOTE":
			default:
				return "", "", pref, nil
			}
		} else {
			name, value, ok := strings.Cut(part, "=")
			if !ok || name == "" {
				return key, "", pref, errors.New("invalid property parameter")
			}
			value = strings.Trim(value, "\"")
			switch strings.ToUpper(name) {
			case "ENCODING":
				return key, "", pref, errors.New("encoded contact fields are unsupported")
			case "CHARSET":
				if !strings.EqualFold(value, "UTF-8") {
					return key, "", pref, errors.New("expected UTF-8")
				}
			case "VALUE":
				if !strings.EqualFold(value, "text") {
					return key, "", pref, errors.New("expected a text property")
				}
			case "PREF":
				if key == "FN" {
					pref = contactVCardNamePreference(value)
				}
			}
		}
		if sep == ':' {
			if key == "N" {
				return key, line[header.pos:], pref, nil
			}
			value, err := unescapeContactVCard(line[header.pos:])
			return key, value, pref, err
		}
	}
}

// N stores family, given, additional, prefix, and suffix components. Each
// component can contain a list. Split before decoding escaped punctuation.
func contactVCardStructuredName(raw string) string {
	name := strings.Join(contactVCardNameParts(raw), " ")
	if validateDisplayText(name, 120, false) != nil {
		return ""
	}
	return name
}

func contactVCardNameParts(raw string) []string {
	var components [5][]string
	component, start := 0, 0
	for i := 0; i <= len(raw); i++ {
		if i < len(raw) {
			switch raw[i] {
			case '\\':
				if i+1 == len(raw) {
					return nil
				}
				i++
				continue
			case ',', ';':
			default:
				continue
			}
		}
		part, err := unescapeContactVCard(raw[start:i])
		if err != nil {
			return nil
		}
		if part = strings.TrimSpace(part); part != "" {
			components[component] = append(components[component], part)
		}
		if i < len(raw) && raw[i] == ';' {
			component++
			if component == len(components) {
				return nil
			}
		}
		start = i + 1
	}
	var parts []string
	for _, i := range [...]int{3, 1, 2, 0, 4} {
		parts = append(parts, components[i]...)
	}
	return parts
}

func unescapeContactVCard(raw string) (string, error) {
	var text strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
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
	return text.String(), nil
}
