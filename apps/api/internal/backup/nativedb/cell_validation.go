package nativedb

import (
	"encoding/base64"
	"io"
	"strings"
	"unicode/utf8"
)

const streamedCellValidationThreshold = 32 << 10

// Large row checks only need a validity result; Value still materializes the
// complete value. Keep enough bytes between reads for an incomplete UTF-8 unit.
func validateLargeEncodedCell(cell Cell, limit int) error {
	if len(cell.Data) > base64.StdEncoding.EncodedLen(limit) {
		return ErrInvalid
	}
	if complete, err := validateUnwrappedCell(cell, limit); complete {
		return err
	}
	// The stream decoder may finish a padded group at an internal buffer
	// boundary before seeing later data. Match DecodeString's whole-value
	// result by requiring all padding to be at the end, apart from CR/LF.
	if at := strings.IndexByte(cell.Data, '='); at >= 0 {
		padding := 0
		for _, b := range []byte(cell.Data[at:]) {
			switch b {
			case '=':
				padding++
				if padding > 2 {
					return ErrInvalid
				}
			case '\r', '\n':
			default:
				return ErrInvalid
			}
		}
	}
	decoder := base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(cell.Data))
	var data [3072 + utf8.UTFMax]byte
	total, pending := 0, 0
	for {
		n, err := decoder.Read(data[pending:3072])
		if err != nil && err != io.EOF || n > limit-total {
			return ErrInvalid
		}
		total += n
		if cell.Kind == "utf8" {
			end := pending + n
			complete := validCellUTF8Prefix(data[:end], err == io.EOF)
			if complete < 0 {
				return ErrInvalid
			}
			pending = copy(data[:], data[complete:end])
		}
		if err == io.EOF {
			return nil
		}
	}
}

// Snapshot writers emit unwrapped Base64. Decode complete blocks directly so
// ordinary records avoid the streaming reader's smaller internal copies.
func validateUnwrappedCell(cell Cell, limit int) (bool, error) {
	const encodedBlock = 16 << 10
	var data [encodedBlock/4*3 + utf8.UTFMax]byte
	total, pending := 0, 0
	for start := 0; start < len(cell.Data); start += encodedBlock {
		end := min(start+encodedBlock, len(cell.Data))
		n, err := base64.StdEncoding.Strict().Decode(data[pending:], []byte(cell.Data[start:end]))
		last := end == len(cell.Data)
		if err != nil || !last && n != encodedBlock/4*3 {
			// A raw block may end in the middle of a folded Base64 group.
			// Restart with the standard streaming decoder for that input.
			return false, nil
		}
		if n > limit-total {
			return true, ErrInvalid
		}
		total += n
		if cell.Kind == "utf8" {
			size := pending + n
			complete := validCellUTF8Prefix(data[:size], last)
			if complete < 0 {
				return true, ErrInvalid
			}
			pending = copy(data[:], data[complete:size])
		}
	}
	return true, nil
}

func validCellUTF8Prefix(data []byte, last bool) int {
	complete := len(data)
	if len(data) > 0 && !last {
		start := len(data) - 1
		for start > 0 && len(data)-start < utf8.UTFMax && !utf8.RuneStart(data[start]) {
			start--
		}
		if !utf8.FullRune(data[start:]) {
			complete = start
		}
	}
	if !utf8.Valid(data[:complete]) {
		return -1
	}
	return complete
}
