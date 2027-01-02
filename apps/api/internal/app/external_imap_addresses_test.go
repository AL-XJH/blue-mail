package app

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/emersion/go-imap/v2"
)

func TestIMAPAddressesPreservesEnvelopeValues(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input []imap.Address
		want  []string
	}{
		{"nil", nil, []string{}},
		{"empty", []imap.Address{}, []string{}},
		{"group markers", []imap.Address{{Mailbox: "team"}, {}}, []string{}},
		{"order and duplicates", []imap.Address{
			{Mailbox: "team"}, {Mailbox: "O'Brien", Host: "EXAMPLE.test"}, {},
			{Mailbox: "To+Tag", Host: "EXAMPLE.test"}, {Mailbox: "O'Brien", Host: "EXAMPLE.test"},
		}, []string{"O'Brien@example.test", "To+Tag@example.test", "O'Brien@example.test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := imapAddresses(tc.input); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
	input := make([]imap.Address, 600)
	want := make([]string, len(input))
	for i := range input {
		input[i] = imap.Address{Mailbox: fmt.Sprintf("Member+%03d", i), Host: "EXAMPLE.test"}
		want[i] = fmt.Sprintf("Member+%03d@example.test", i)
	}
	if got := imapAddresses(input); !reflect.DeepEqual(got, want) {
		t.Fatal("large recipient list was truncated, reordered or changed")
	}
}

var imapAddressesBenchmarkResult []string

func BenchmarkIMAPAddresses(b *testing.B) {
	for _, count := range []int{0, 1, 80, 400} {
		input := make([]imap.Address, count)
		for i := range input {
			input[i] = imap.Address{Mailbox: fmt.Sprintf("Member+%03d", i), Host: "EXAMPLE.test"}
		}
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				imapAddressesBenchmarkResult = imapAddresses(input)
			}
		})
	}
	b.Run("OnlyGroupMarkers", func(b *testing.B) {
		input := make([]imap.Address, 80)
		for i := range input {
			input[i].Mailbox = "team"
		}
		b.ReportAllocs()
		for b.Loop() {
			imapAddressesBenchmarkResult = imapAddresses(input)
		}
	})
}
