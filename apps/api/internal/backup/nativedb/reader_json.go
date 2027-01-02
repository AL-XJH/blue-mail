package nativedb

import (
	"bytes"
	"encoding/json"
)

const maxRetainedReaderJSONBytes = 1 << 20

// Reuse input buffers only for format checks that do not hand rows to callers.
type recordJSONReader struct {
	source  bytes.Reader
	decoder *json.Decoder
	read    int64
}

func (r *recordJSONReader) decode(line []byte, record *Record) error {
	if r.decoder == nil {
		r.read = 0
		r.decoder = json.NewDecoder(&r.source)
		r.decoder.DisallowUnknownFields()
	} else {
		// A decoder need not read all trailing whitespace. Its offsets count
		// only bytes actually read, including any whitespace still buffered.
		r.read += r.source.Size() - int64(r.source.Len())
	}
	r.source.Reset(line)
	if r.decoder.Decode(record) != nil {
		return ErrInvalid
	}
	end := r.decoder.InputOffset() - r.read
	if end < 0 || end > int64(len(line)) {
		return ErrInvalid
	}
	// A second Decode to EOF would leave the decoder unusable for the next
	// line. Check this complete line's remainder before any row is consumed.
	for _, b := range line[end:] {
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			return ErrInvalid
		}
	}
	if len(line) > maxRetainedReaderJSONBytes {
		r.decoder = nil
		r.source.Reset(nil)
	}
	return nil
}
