package app

import (
	"strings"
	"testing"
)

func TestParseTurnstileResponseRequiresSingleBoundedJSONDocument(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{name: "valid response", body: `{"success":true}`},
		{name: "trailing JSON value", body: `{"success":true}{"success":false}`, wantErr: true},
		{name: "trailing garbage", body: `{"success":true}garbage`, wantErr: true},
		{name: "oversized response after valid JSON", body: `{"success":true}` + strings.Repeat(" ", turnstileResponseLimit), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseTurnstileResponse(strings.NewReader(tt.body))
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseTurnstileResponse() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
