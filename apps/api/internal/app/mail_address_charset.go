package app

import (
	"bytes"
	"io"
	"strings"

	"golang.org/x/text/encoding"
)

// Only the words in one address field share this state. Decoded results own
// their bytes; later words may reuse the input buffer without changing names.
type addressHeaderCharsetReader struct {
	charset string
	decoder *encoding.Decoder
	word    []byte
}

func (r *addressHeaderCharsetReader) read(charset string, input io.Reader) (io.Reader, error) {
	src, ok := input.(*bytes.Reader)
	if !ok || src.Len() > 1024 {
		r.decoder = nil
		return headerCharsetReader(charset, input)
	}
	if r.decoder == nil || r.charset != charset {
		name, _, _ := strings.Cut(charset, "*")
		decoder, err := mailCharsetDecoder(name)
		if err != nil || decoder == nil {
			r.decoder = nil
			return input, err
		}
		r.charset, r.decoder = charset, decoder
	}
	if cap(r.word) < src.Len() {
		r.word = make([]byte, src.Len())
	} else {
		r.word = r.word[:src.Len()]
	}
	n, err := io.ReadFull(src, r.word)
	if err != nil {
		r.decoder = nil
		return nil, err
	}
	// Bytes resets the transformer for each independent encoded word.
	decoded, err := r.decoder.Bytes(r.word[:n])
	if err != nil {
		r.decoder = nil
		return nil, err
	}
	return bytes.NewReader(decoded), nil
}
