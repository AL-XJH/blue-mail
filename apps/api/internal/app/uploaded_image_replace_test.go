package app

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUploadedImageRetriesPublishedVersion(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
	}{{"same-size-and-time", len(testAvatarPNG)}, {"different-size", len(testAvatarPNG) + 64}} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "image")
			if err := os.WriteFile(path, testAvatarPNG, 0600); err != nil {
				t.Fatal(err)
			}
			previous, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			data := make([]byte, tc.size)
			copy(data, testAvatarPNG)
			data[len(data)-1] ^= 1
			next := path + ".tmp"
			if err := os.WriteFile(next, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(next, previous.ModTime(), previous.ModTime()); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(next, path); err != nil {
				t.Fatal(err)
			}
			// Cache loads still require the originally observed file identity.
			if _, err := readImageFile(path, previous, maxAvatarBytes); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("strict read error = %v, want changed-version result", err)
			}
			got, err := readUploadedImageVersion(path, previous, maxAvatarBytes)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("published image read: bytes=%d, want=%d, error=%v", len(got), len(data), err)
			}
		})
	}
}

func TestUploadedImageChangedVersionStillChecksLimits(t *testing.T) {
	for _, kind := range []string{"empty", "oversized", "directory", "missing"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "image")
			if err := os.WriteFile(path, testAvatarPNG, 0600); err != nil {
				t.Fatal(err)
			}
			previous, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			next := path + ".tmp"
			switch kind {
			case "directory":
				if err := os.Mkdir(next, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			default:
				var data []byte
				if kind == "oversized" {
					data = make([]byte, maxFaviconSize+1)
				}
				if err := os.WriteFile(next, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if kind != "missing" {
				if err := os.Rename(next, path); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readUploadedImageVersion(path, previous, maxFaviconSize)
			if !errors.Is(err, os.ErrNotExist) || got != nil {
				t.Fatalf("invalid replacement: bytes=%d, error=%v", len(got), err)
			}
		})
	}
}
