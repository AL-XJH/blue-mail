package app

import (
	"slices"
	"testing"
)

func TestSearchQuotedFieldBoundaries(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{`label:项目\"甲\" is:unread`, []string{`label:项目\"甲\"`, "is:unread"}},
		{`label:"项目 \"甲 乙\" 组" is:unread`, []string{`label:"项目 \"甲 乙\" 组"`, "is:unread"}},
		{`label:"C:\\" is:unread`, []string{`label:"C:\\"`, "is:unread"}},
		{`label:"C:\\\"Team\"" is:unread`, []string{`label:"C:\\\"Team\""`, "is:unread"}},
		{`subject:C:\ notes`, []string{`subject:C:\`, "notes"}},
	} {
		t.Run(tc.query, func(t *testing.T) {
			if got := slices.Collect(messageSearchTokens(tc.query)); !slices.Equal(got, tc.want) {
				t.Fatalf("tokens=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestExternalIMAPStructuredSearchEscapedQuotes(t *testing.T) {
	criteria := externalIMAPTextSearch(`subject:"Review \"Team Alpha\"" -body:"C:\\drafts\\" is:unread`)
	if len(criteria.Header) != 1 || criteria.Header[0].Key != "subject" || criteria.Header[0].Value != `Review "Team Alpha"` {
		t.Fatalf("subject=%+v", criteria.Header)
	}
	if len(criteria.Not) != 1 || !slices.Equal(criteria.Not[0].Body, []string{`C:\drafts\`}) {
		t.Fatalf("excluded body=%+v", criteria.Not)
	}
	if len(criteria.NotFlag) != 1 || criteria.NotFlag[0] != "\\Seen" || len(criteria.Text) != 0 {
		t.Fatalf("flags=%q text=%q", criteria.NotFlag, criteria.Text)
	}
}
