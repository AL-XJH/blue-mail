package nativedb

import (
	"encoding/base64"
	"strings"
)

const base64StreamThreshold = 32 << 10

// Large fields encode directly into their final string storage. Each builder
// belongs to one cell, and strings.Builder always accepts complete writes.
func encodeCellBase64Bytes(value []byte) string {
	var output strings.Builder
	output.Grow(base64.StdEncoding.EncodedLen(len(value)))
	encoder := base64.NewEncoder(base64.StdEncoding, &output)
	_, _ = encoder.Write(value)
	_ = encoder.Close()
	return output.String()
}

func encodeCellBase64String(value string) string {
	var output strings.Builder
	output.Grow(base64.StdEncoding.EncodedLen(len(value)))
	encoder := base64.NewEncoder(base64.StdEncoding, &output)
	// Copy fixed chunks so converting a large string does not allocate another
	// complete input slice before the encoder writes the final output.
	var chunk [768]byte
	for len(value) > 0 {
		n := copy(chunk[:], value)
		_, _ = encoder.Write(chunk[:n])
		value = value[n:]
	}
	_ = encoder.Close()
	return output.String()
}
