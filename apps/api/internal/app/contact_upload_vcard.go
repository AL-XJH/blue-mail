package app

import (
	"errors"
	"io"
	"mime/quotedprintable"
	"strings"
	"unicode/utf8"
)

var contactCardUnescape = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\N`, "\n", `\,`, ",", `\;`, ";")

type contactCard struct {
	start             int
	entry             contactImportEntry
	fallback, problem string
	emails            []string
}

func (c *contactCard) finish(b *contactImportBatch) error {
	if c.problem != "" {
		return b.add(c.start, c.entry, c.problem)
	}
	if len(c.emails) == 0 {
		return b.add(c.start, c.entry, "missing email")
	}
	c.entry.name = strings.TrimSpace(c.entry.name)
	c.entry.note = strings.TrimSpace(c.entry.note)
	if c.entry.name == "" {
		c.entry.name = c.fallback
	}
	for _, email := range c.emails {
		c.entry.email = email
		if err := b.add(c.start, c.entry, ""); err != nil {
			return err
		}
	}
	return nil
}

// Parameters may include quoted URIs with a colon. Ignore unrelated
// properties (including remote PHOTO and URL) without dereferencing them.
func contactCardProperty(line string) (string, string, string) {
	quoted := false
	for i, ch := range line {
		if ch == '"' {
			quoted = !quoted
		}
		if ch == ':' && !quoted {
			key, params, _ := strings.Cut(line[:i], ";")
			key = key[strings.LastIndexByte(key, '.')+1:]
			return strings.ToUpper(key), strings.ToUpper(params), line[i+1:]
		}
	}
	return "", "", ""
}

func (c *contactCard) property(line string) error {
	key, params, value := contactCardProperty(line)
	switch key {
	case "FN", "N", "NOTE", "EMAIL", "CATEGORIES":
	case "":
		c.problem = "invalid vCard property"
		return nil
	default:
		return nil
	}
	qp := false
	for param := range strings.SplitSeq(params, ";") {
		if param == "ENCODING=QUOTED-PRINTABLE" {
			qp = true
		} else if strings.HasPrefix(param, "ENCODING=") && param != "ENCODING=8BIT" && param != "ENCODING=7BIT" {
			c.problem = "unsupported vCard encoding"
			return nil
		}
	}
	if qp {
		decoded, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(value)))
		if err != nil || !utf8.Valid(decoded) {
			c.problem = "invalid vCard encoding"
			return nil
		}
		value = string(decoded)
	}
	switch key {
	case "FN":
		c.entry.name = contactCardUnescape.Replace(value)
	case "N":
		parts := splitContactValues(value, ';', true)
		var name []string
		for _, i := range []int{3, 1, 2, 0, 4} {
			if i < len(parts) && parts[i] != "" {
				name = append(name, parts[i])
			}
		}
		c.fallback = strings.Join(name, " ")
	case "NOTE":
		c.entry.note = contactCardUnescape.Replace(value)
	case "EMAIL":
		if len(c.emails) >= maxContactImportRows {
			return errContactImportLimit
		}
		c.emails = append(c.emails, contactCardUnescape.Replace(value))
	case "CATEGORIES":
		if strings.TrimSpace(value) != "" {
			c.entry.groups = append(c.entry.groups, splitContactValues(value, ',', true)...)
		}
		if len(c.entry.groups) > maxContactGroups {
			return errContactImportLimit
		}
	}
	return nil
}

func parseContactUploadVCards(data string, b *contactImportBatch) error {
	var card *contactCard
	var line strings.Builder
	start := 0
	flush := func() error {
		text := line.String()
		line.Reset()
		if strings.TrimSpace(text) == "" {
			return nil
		}
		switch {
		case strings.EqualFold(strings.TrimSpace(text), "BEGIN:VCARD"):
			if card != nil {
				if err := b.add(card.start, card.entry, "unterminated vCard"); err != nil {
					return err
				}
			}
			card = &contactCard{start: start}
		case card == nil:
			return errors.New("expected BEGIN:VCARD")
		case strings.EqualFold(strings.TrimSpace(text), "END:VCARD"):
			if err := card.finish(b); err != nil {
				return err
			}
			card = nil
		default:
			return card.property(text)
		}
		return nil
	}
	// Unfold before unescaping. A continuation consumes exactly one space or
	// tab, and 2.1 quoted-printable soft breaks may have no indentation.
	row := 0
	softBreak, qp := false, false
	for physical := range strings.SplitSeq(data, "\n") {
		row++
		physical = strings.TrimSuffix(physical, "\r")
		folded := strings.HasPrefix(physical, " ") || strings.HasPrefix(physical, "\t")
		if !softBreak && !folded {
			if err := flush(); err != nil {
				return err
			}
			start = row
			header, _, _ := strings.Cut(physical, ":")
			qp = strings.Contains(strings.ToUpper(header), ";ENCODING=QUOTED-PRINTABLE")
		} else if folded {
			physical = physical[1:]
		}
		if softBreak {
			line.WriteString("\r\n")
		}
		line.WriteString(physical)
		softBreak = qp && strings.HasSuffix(physical, "=")
	}
	if err := flush(); err != nil {
		return err
	}
	if card != nil {
		return b.add(card.start, card.entry, "unterminated vCard")
	}
	return nil
}
