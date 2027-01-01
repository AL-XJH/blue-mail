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
	namePref          int
	noteSeen          bool
	entry             contactImportEntry
	fallback, problem string
	emails            []string
}

func (c *contactCard) finish(b *contactImportBatch) error {
	if c.problem != "" {
		return b.rejectRecord(c.start, len(c.emails), c.problem)
	}
	if len(c.emails) == 0 {
		return b.add(c.start, c.entry, "missing email")
	}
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

type contactCardProperty struct {
	header             contactVCardHeader
	complete           bool
	key                string
	pref               int
	qp, unsupported    bool
	unsupportedCharset bool
}

func (p *contactCardProperty) readHeader(line string) {
	for !p.complete {
		first := p.header.start == 0
		part, sep := p.header.next(line)
		if sep == 0 {
			return
		}
		if first {
			p.key = strings.ToUpper(part[strings.LastIndexByte(part, '.')+1:])
			p.pref = 101
		} else if name, value, ok := strings.Cut(part, "="); ok {
			switch {
			case strings.EqualFold(name, "ENCODING"):
				if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
					value = value[1 : len(value)-1]
				}
				if strings.EqualFold(value, "QUOTED-PRINTABLE") {
					p.qp = true
				} else if !strings.EqualFold(value, "8BIT") && !strings.EqualFold(value, "7BIT") {
					p.unsupported = true
				}
			case strings.EqualFold(name, "CHARSET"):
				if !strings.EqualFold(strings.Trim(value, "\""), "UTF-8") {
					p.unsupportedCharset = true
				}
			case p.key == "FN" && strings.EqualFold(name, "PREF"):
				p.pref = contactVCardNamePreference(value)
			}
		}
		p.complete = sep == ':'
	}
}

func (c *contactCard) property(line string, prop *contactCardProperty) error {
	prop.readHeader(line)
	if !prop.complete || prop.key == "" {
		c.problem = "invalid vCard property"
		return nil
	}
	switch prop.key {
	case "FN", "N", "NOTE", "EMAIL", "CATEGORIES":
	default:
		return nil
	}
	if prop.unsupported {
		c.problem = "unsupported vCard encoding"
		return nil
	}
	if prop.unsupportedCharset {
		c.problem = "unsupported vCard charset"
		return nil
	}
	value := line[prop.header.pos:]
	if prop.qp {
		decoded, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(value)))
		if err != nil || !utf8.Valid(decoded) {
			c.problem = "invalid vCard encoding"
			return nil
		}
		value = string(decoded)
	}
	switch prop.key {
	case "FN":
		c.entry.name, c.namePref = contactVCardPreferredName(c.entry.name, c.namePref, contactCardUnescape.Replace(value), prop.pref)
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
		if c.noteSeen {
			c.problem = "multiple NOTE properties"
			return nil
		}
		c.noteSeen = true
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
	var prop contactCardProperty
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
				if err := b.rejectRecord(card.start, len(card.emails), "unterminated vCard"); err != nil {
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
			return card.property(text, &prop)
		}
		return nil
	}
	// Unfold before unescaping. An ordinary fold consumes one space or tab;
	// after a 2.1 quoted-printable soft break, preserve the next line verbatim.
	row := 0
	softBreak := false
	for physical := range strings.SplitSeq(data, "\n") {
		row++
		physical = strings.TrimSuffix(physical, "\r")
		folded := strings.HasPrefix(physical, " ") || strings.HasPrefix(physical, "\t")
		if !softBreak && !folded {
			if err := flush(); err != nil {
				return err
			}
			start = row
			prop = contactCardProperty{}
		} else if !softBreak && folded {
			physical = physical[1:]
		}
		if softBreak {
			line.WriteString("\r\n")
		}
		line.WriteString(physical)
		// A fold after a parameter's '=' is not a soft break in the value.
		softBreak = false
		if strings.HasSuffix(physical, "=") {
			prop.readHeader(line.String())
			softBreak = prop.complete && prop.qp
		}
	}
	if err := flush(); err != nil {
		return err
	}
	if card != nil {
		return b.rejectRecord(card.start, len(card.emails), "unterminated vCard")
	}
	return nil
}
