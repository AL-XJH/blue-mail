package app

import (
	"errors"
	"io"
	"mime/quotedprintable"
	"strconv"
	"strings"
	"unicode/utf8"
)

var contactCardUnescape = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\N`, "\n", `\,`, ",", `\;`, ";")

type contactCard struct {
	start             int
	namePref          int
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
	header          contactVCardHeader
	complete        bool
	key             string
	pref            int
	qp, unsupported bool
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
			// RFC 6350 ranks 1 through 100 ahead of an unspecified preference.
			p.pref = 101
		} else if name, value, ok := strings.Cut(part, "="); ok {
			switch {
			case strings.EqualFold(name, "ENCODING"):
				if strings.EqualFold(value, "QUOTED-PRINTABLE") {
					p.qp = true
				} else if !strings.EqualFold(value, "8BIT") && !strings.EqualFold(value, "7BIT") {
					p.unsupported = true
				}
			case p.key == "FN" && strings.EqualFold(name, "PREF") && (len(value) <= 2 || value == "100"):
				if rank, err := strconv.ParseUint(value, 10, 8); err == nil && rank >= 1 && rank <= 100 {
					p.pref = int(rank)
				}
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
		// Keep the first nonempty name at the best rank, including ties.
		if c.entry.name == "" || prop.pref < c.namePref {
			if name := strings.TrimSpace(contactCardUnescape.Replace(value)); name != "" {
				c.entry.name, c.namePref = name, prop.pref
			}
		}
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
	// Unfold before unescaping. A continuation consumes exactly one space or
	// tab, and 2.1 quoted-printable soft breaks may have no indentation.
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
		} else if folded {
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
