package storage

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

const MaxRecoveryBundleBytes = 3 << 20

type recoveryIndexBundle struct {
	Version int               `json:"version"`
	Indexes []json.RawMessage `json:"indexes"`
}

// MarshalRecoveryIndexBundle re-encodes already authenticated observations
// from discovery or its encrypted job pages. Never pass client-supplied entries.
// The individual signatures bind the original location, not inventory freshness.
func MarshalRecoveryIndexBundle(selected Destination, entries []RecoveryIndexEntry, key []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, errRecoveryIndex
	}
	if len(entries) > maxRecoveryIndexes {
		return nil, errors.New("recovery index discovery limit exceeded")
	}
	bundle := recoveryIndexBundle{Version: 1, Indexes: make([]json.RawMessage, 0, len(entries))}
	seen := map[string]bool{}
	for _, entry := range entries {
		if seen[entry.ObjectKey] {
			return nil, errors.New("ambiguous duplicate recovery index")
		}
		seen[entry.ObjectKey] = true
		original := selected
		original.ID = entry.DestinationID
		document, err := SealRecoveryIndex(original, entry.ObjectKey, entry.SHA256, entry.Bytes, entry.CompletedAt, key)
		if err != nil {
			return nil, errors.New("invalid authenticated recovery index result")
		}
		verified, err := OpenRecoveryIndex(selected, document, key)
		if err != nil || verified != entry {
			return nil, errors.New("recovery index discovery returned inconsistent source binding")
		}
		bundle.Indexes = append(bundle.Indexes, json.RawMessage(document))
	}
	data, err := json.Marshal(bundle)
	if err != nil || len(data)+1 > MaxRecoveryBundleBytes {
		return nil, errors.New("recovery discovery bundle exceeds limit")
	}
	return data, nil
}

// OpenRecoveryIndexBundle authenticates every document before exposing any
// result. The empty inventory has no signatures and cannot confirm a key.
func OpenRecoveryIndexBundle(d Destination, data, key []byte) ([]RecoveryIndexEntry, error) {
	invalid := errors.New("recovery index bundle is invalid, ambiguous or does not bind the selected destination")
	if len(key) != 32 || len(data) < 1 || len(data) > MaxRecoveryBundleBytes {
		return nil, invalid
	}
	var bundle recoveryIndexBundle
	decoder := json.NewDecoder(bytes.NewReader(data))
	// Duplicate envelope keys could hide a set of receipts from inspection.
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, invalid
	}
	var versionSeen, indexesSeen bool
	for decoder.More() {
		field, err := decoder.Token()
		name, ok := field.(string)
		if err != nil || !ok {
			return nil, invalid
		}
		switch strings.ToLower(name) {
		case "version":
			if versionSeen || decoder.Decode(&bundle.Version) != nil || bundle.Version != 1 {
				return nil, invalid
			}
			versionSeen = true
		case "indexes":
			start, err := decoder.Token()
			if indexesSeen || err != nil || start != json.Delim('[') {
				return nil, invalid
			}
			for decoder.More() {
				var document json.RawMessage
				if len(bundle.Indexes) >= maxRecoveryIndexes || decoder.Decode(&document) != nil || len(document) > MaxRecoveryIndexBytes {
					return nil, invalid
				}
				bundle.Indexes = append(bundle.Indexes, document)
			}
			if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
				return nil, invalid
			}
			indexesSeen = true
		default:
			return nil, invalid
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || !versionSeen || !indexesSeen || decoder.Decode(new(any)) != io.EOF {
		return nil, invalid
	}
	seen := map[string]bool{}
	entries := make([]RecoveryIndexEntry, 0, len(bundle.Indexes))
	for _, document := range bundle.Indexes {
		entry, err := OpenRecoveryIndex(d, document, key)
		if err != nil || seen[entry.ObjectKey] {
			return nil, invalid
		}
		seen[entry.ObjectKey] = true
		entries = append(entries, entry)
	}
	return entries, nil
}
