package app

import (
	"bytes"
	"io"
	"net/http"
)

// Unknown-length bodies need a one-byte probe. Preserve the byte and the
// original closer so the caller can decode the body with its existing limit.
func hasRequestBody(r *http.Request) (bool, error) {
	if r.ContentLength >= 0 {
		return r.ContentLength > 0, nil
	}
	if r.Body == nil {
		return false, nil
	}
	var first [1]byte
	if _, err := io.ReadFull(r.Body, first[:]); err != nil {
		if err == io.EOF {
			return false, nil
		}
		return false, err
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(first[:]), r.Body), r.Body}
	return true, nil
}
