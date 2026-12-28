package app

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	quickReplyNameLimit     = 80
	quickReplySubjectLimit  = 200
	quickReplyBodyLimit     = 10000
	quickReplyVariableLimit = 32
)

// A key is a literal, case-sensitive identifier. Templates never execute
// expressions or read account data. Only explicit caller values are used.
var quickReplyKey = regexp.MustCompile("^[a-zA-Z_][a-zA-Z0-9_]{0,31}$")

type quickReplyContent struct {
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

// On save, collect the inputs in first-use order (subject before body).
// On expansion, even an empty input map must resolve every placeholder.
func (c quickReplyContent) process(values map[string]string) (quickReplyContent, []string, error) {
	keys := []string{}
	if len(values) > quickReplyVariableLimit {
		return quickReplyContent{}, nil, errors.New("too many variables")
	}
	for key, value := range values {
		if !quickReplyKey.MatchString(key) {
			return quickReplyContent{}, nil, errors.New("invalid variable name")
		}
		if err := validateDisplayText(value, quickReplyBodyLimit, true); err != nil {
			return quickReplyContent{}, nil, fmt.Errorf("variable %s: %w", key, err)
		}
	}
	subject, err := quickReplyField(c.Subject, quickReplySubjectLimit, false, values, &keys)
	if err != nil {
		return quickReplyContent{}, nil, fmt.Errorf("subject: %w", err)
	}
	body, err := quickReplyField(c.Body, quickReplyBodyLimit, true, values, &keys)
	if err != nil {
		return quickReplyContent{}, nil, fmt.Errorf("body: %w", err)
	}
	if strings.TrimSpace(body) == "" {
		return quickReplyContent{}, nil, errors.New("body is required")
	}
	return quickReplyContent{Subject: strings.TrimSpace(subject), Body: body}, keys, nil
}

func quickReplyField(src string, limit int, multiline bool, values map[string]string, keys *[]string) (string, error) {
	if err := validateDisplayText(src, limit, multiline); err != nil {
		return "", err
	}
	var out strings.Builder
	original := src
	for {
		literal, rest, found := strings.Cut(src, "{{")
		if strings.Contains(literal, "}}") {
			return "", errors.New("unmatched closing braces")
		}
		if values != nil {
			out.WriteString(literal)
		}
		if !found {
			break
		}
		key, tail, closed := strings.Cut(rest, "}}")
		key = strings.TrimSpace(key)
		if !closed || !quickReplyKey.MatchString(key) {
			return "", errors.New("invalid placeholder")
		}
		if !slices.Contains(*keys, key) {
			if len(*keys) >= quickReplyVariableLimit {
				return "", errors.New("too many variables")
			}
			*keys = append(*keys, key)
		}
		src = tail
		if values == nil {
			continue
		}
		value, ok := values[key]
		if !ok {
			return "", fmt.Errorf("missing variable %s", key)
		}
		// Count before appending. Repeated keys cannot amplify a short
		// request into an unbounded buffer, and values are never reparsed.
		if out.Len()+len(value) > limit*utf8.UTFMax {
			return "", errDisplayTextTooLong
		}
		out.WriteString(value)
	}
	if values == nil {
		return original, nil
	}
	result := out.String()
	if err := validateDisplayText(result, limit, multiline); err != nil {
		return "", err
	}
	return result, nil
}
